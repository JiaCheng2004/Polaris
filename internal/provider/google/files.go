package google

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/execution"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/multipartstream"
	"github.com/JiaCheng2004/Polaris/internal/provider/core"
	"github.com/JiaCheng2004/Polaris/internal/transport"
)

const (
	maxFileResponseBytes = 1 << 20
	maxFilePollInterval  = 5 * time.Second
)

// FilesAdapter stores files with Google, which deletes them after two days.
type FilesAdapter struct {
	client       *Client
	pollInterval time.Duration // before the first look at a file in processing
}

func NewFilesAdapter(client *Client) *FilesAdapter {
	return &FilesAdapter{client: client, pollInterval: 500 * time.Millisecond}
}

type file struct {
	Name           string    `json:"name"`
	URI            string    `json:"uri"`
	MediaType      string    `json:"mimeType"`
	ExpirationTime time.Time `json:"expirationTime"`
	State          string    `json:"state"`
}

// Materialize uploads a stored file and returns once Google can use it.
func (a *FilesAdapter) Materialize(ctx context.Context, req *modality.FileMaterializeRequest) (*modality.ProviderFileHandle, error) {
	if req.Size < 0 {
		return nil, apierror.InvalidRequest("invalid_file_size", "file", "File size must not be negative.")
	}
	maxBytes := multipartstream.Limit(req.MaxBytes)
	if req.Size > maxBytes {
		return nil, apierror.NewError(http.StatusRequestEntityTooLarge, "invalid_request_error", "file_too_large", "file", fmt.Sprintf("File exceeds the maximum size of %d bytes.", maxBytes))
	}
	mediaType, err := multipartstream.MediaType(req.MimeType)
	if err != nil {
		return nil, err
	}

	uploadCtx, release, err := execution.ReserveOutboundAttempts(ctx, 2)
	if err != nil {
		return nil, apierror.ProviderTransportError(err, providerName)
	}
	defer release()
	uploadURL, err := a.startUpload(uploadCtx, multipartstream.Filename(req.Filename), mediaType, req.Size)
	if err != nil {
		return nil, err
	}
	body := multipartstream.NewBoundedReader(uploadCtx, req.Body, req.Size, maxBytes)
	uploaded, err := a.finishUpload(uploadCtx, uploadURL, body, req.Size, mediaType)
	if err != nil {
		return nil, err
	}
	handle := &modality.ProviderFileHandle{
		ProviderFileID: core.FirstNonEmpty(uploaded.URI, uploaded.Name),
		MimeType:       core.FirstNonEmpty(uploaded.MediaType, mediaType),
	}
	if !uploaded.ExpirationTime.IsZero() {
		handle.ExpiresAt = new(uploaded.ExpirationTime.UTC())
	}
	return handle, a.awaitProcessing(ctx, uploaded)
}

func (a *FilesAdapter) Delete(ctx context.Context, providerFileID string) error {
	name := resourceName(providerFileID)
	if name == "" {
		return apierror.InvalidRequest("missing_file_id", "file_id", "Provider file id is required.")
	}
	return a.client.JSON(ctx, http.MethodDelete, "/v1beta/"+name, nil, nil, transport.WithMissingOK())
}

// startUpload returns the URL that takes the content.
func (a *FilesAdapter) startUpload(ctx context.Context, filename, mediaType string, size int64) (string, error) {
	headers := map[string]string{
		"X-Goog-Upload-Protocol":            "resumable",
		"X-Goog-Upload-Command":             "start",
		"X-Goog-Upload-Header-Content-Type": mediaType,
	}
	if size > 0 {
		headers["X-Goog-Upload-Header-Content-Length"] = strconv.FormatInt(size, 10)
	}
	metadata := map[string]any{"file": map[string]string{"displayName": filename}}
	resp, err := a.client.Send(ctx, http.MethodPost, "/upload/v1beta/files", metadata,
		transport.WithQuery(url.Values{"uploadType": {"resumable"}}), transport.WithHeaders(headers))
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= http.StatusBadRequest {
		return "", a.client.ResponseError(resp)
	}
	uploadURL := strings.TrimSpace(resp.Header.Get("X-Goog-Upload-URL"))
	if uploadURL == "" {
		missing := apierror.InvalidResponse(providerName + " did not return an upload URL.")
		transport.MarkProviderResponseFailure(resp.Body, missing)
		return "", missing
	}
	return uploadURL, nil
}

func (a *FilesAdapter) finishUpload(ctx context.Context, uploadURL string, body *multipartstream.BoundedReader, size int64, mediaType string) (*file, error) {
	// The upload URL is a capability of its own, so the request carries no API key.
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, uploadURL, body)
	if err != nil {
		return nil, apierror.InvalidResponse(providerName + " returned an invalid upload URL.")
	}
	if size > 0 {
		req.ContentLength = size
	}
	req.Header.Set("Content-Type", mediaType)
	req.Header.Set("X-Goog-Upload-Offset", "0")
	req.Header.Set("X-Goog-Upload-Command", "upload, finalize")

	resp, requestErr := transport.DoLongBody(a.client.HTTPClient(), req)
	if sourceErr := body.TerminalError(); sourceErr != nil {
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		return nil, sourceErr
	}
	if requestErr != nil {
		return nil, apierror.ProviderTransportError(requestErr, providerName)
	}
	if resp.StatusCode < http.StatusBadRequest {
		if err := body.Finalize(); err != nil {
			_ = resp.Body.Close()
			return nil, err
		}
	}
	var response struct {
		File file `json:"file"`
	}
	if err := a.client.ReadJSON(resp, maxFileResponseBytes, &response, func() error {
		if resourceName(core.FirstNonEmpty(response.File.Name, response.File.URI)) == "" {
			return apierror.InvalidResponse(providerName + " returned a file without an identifier.")
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return &response.File, nil
}

// awaitProcessing returns once the file is ready. Google extracts frames and
// sound from recordings first, and refuses requests that refer to them earlier.
func (a *FilesAdapter) awaitProcessing(ctx context.Context, uploaded *file) error {
	name := resourceName(core.FirstNonEmpty(uploaded.Name, uploaded.URI))
	for interval := a.pollInterval; uploaded.State == "PROCESSING"; interval = min(2*interval, maxFilePollInterval) {
		select {
		case <-ctx.Done():
			return apierror.ProviderTransportError(ctx.Err(), providerName)
		case <-time.After(interval):
		}
		if err := a.refresh(ctx, name, uploaded); err != nil {
			return err
		}
	}
	if uploaded.State == "FAILED" {
		return apierror.InvalidRequest("file_processing_failed", "file_id", "Google could not process the file.")
	}
	return nil
}

// refresh does not count as an attempt at the client's request, whose deadline
// limits the number of calls.
func (a *FilesAdapter) refresh(ctx context.Context, name string, uploaded *file) error {
	ctx, cancel := execution.WithChildScope(ctx)
	defer cancel()
	var current file
	if err := a.client.JSON(ctx, http.MethodGet, "/v1beta/"+name, nil, &current, transport.WithMaxResponseBytes(maxFileResponseBytes)); err != nil {
		return err
	}
	uploaded.State = current.State
	return nil
}

// resourceName returns the files/{id} part of a file's name or URI.
func resourceName(fileID string) string {
	fileID = strings.TrimSpace(fileID)
	if index := strings.LastIndex(fileID, "files/"); index > 0 && fileID[index-1] == '/' {
		return fileID[index:]
	}
	return fileID
}
