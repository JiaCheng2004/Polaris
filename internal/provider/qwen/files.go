package qwen

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/multipartstream"
	"github.com/JiaCheng2004/Polaris/internal/transport"
)

type FilesAdapter struct {
	client       *Client
	filesBaseURL string
}

const (
	maxFilesResponseBytes    = 64 << 10
	maxFileExtractBytes      = 150_000_000
	maxImageFileExtractBytes = 20_000_000
)

func NewFilesAdapter(client *Client, filesBaseURL string) *FilesAdapter {
	return &FilesAdapter{client: client, filesBaseURL: strings.TrimRight(strings.TrimSpace(filesBaseURL), "/")}
}

// Materialize uploads a stored file so that later requests can refer to it.
func (a *FilesAdapter) Materialize(ctx context.Context, req *modality.FileMaterializeRequest) (*modality.ProviderFileHandle, error) {
	providerMaxBytes := int64(maxFileExtractBytes)
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(req.MimeType)), "image/") {
		providerMaxBytes = maxImageFileExtractBytes
	}
	maxBytes := multipartstream.Limit(req.MaxBytes, providerMaxBytes)
	if req.Size > maxBytes {
		return nil, fileTooLargeError(maxBytes)
	}
	upload, err := multipartstream.New(ctx, []multipartstream.Field{{Name: "purpose", Value: "file-extract"}}, multipartstream.File{
		FieldName: "file",
		Filename:  req.Filename,
		MediaType: req.MimeType,
		Body:      req.Body,
		Size:      req.Size,
		MaxBytes:  maxBytes,
	})
	if err != nil {
		return nil, err
	}
	defer func() { _ = upload.Close() }()

	endpoint, err := a.endpoint("/files")
	if err != nil {
		return nil, err
	}
	var response qwenFileResponse
	var handle *modality.ProviderFileHandle
	if err := multipartstream.Post(ctx, a.client.Client, endpoint, upload, maxFilesResponseBytes, &response, func() error {
		var handleErr error
		handle, handleErr = response.handle(req.MimeType)
		return handleErr
	}); err != nil {
		if strings.TrimSpace(response.ID) != "" {
			a.deleteRejectedUpload(ctx, response.ID)
		}
		return nil, err
	}
	return handle, nil
}

func (a *FilesAdapter) Delete(ctx context.Context, providerFileID string) error {
	providerFileID = strings.TrimSpace(providerFileID)
	if providerFileID == "" {
		return apierror.InvalidRequest("missing_file_id", "file_id", "Provider file id is required.")
	}
	endpoint, err := a.endpoint("/files/" + url.PathEscape(providerFileID))
	if err != nil {
		return err
	}
	return a.client.JSON(ctx, http.MethodDelete, endpoint, nil, nil, transport.WithMaxResponseBytes(maxFilesResponseBytes), transport.WithMissingOK())
}

type qwenFileResponse struct {
	ID      string `json:"id"`
	Object  string `json:"object"`
	Purpose string `json:"purpose"`
	Status  string `json:"status"`
}

func (r qwenFileResponse) handle(mediaType string) (*modality.ProviderFileHandle, error) {
	providerFileID := strings.TrimSpace(r.ID)
	if providerFileID == "" || strings.TrimSpace(r.Object) != "file" {
		return nil, apierror.InvalidResponse("Qwen returned an invalid file object.")
	}
	if strings.TrimSpace(r.Purpose) != "file-extract" {
		return nil, apierror.InvalidResponse("Qwen returned a file with an unexpected purpose.")
	}
	if strings.TrimSpace(r.Status) != "processed" {
		return nil, apierror.InvalidResponse("Qwen returned a file that is not ready for use.")
	}
	return &modality.ProviderFileHandle{ProviderFileID: providerFileID, MimeType: mediaType}, nil
}

func (a *FilesAdapter) endpoint(path string) (string, error) {
	if a == nil || a.client == nil || a.filesBaseURL == "" {
		return "", apierror.NewError(http.StatusServiceUnavailable, "provider_error", "provider_files_unconfigured", "", "Qwen Files API is not configured.")
	}
	return a.filesBaseURL + path, nil
}

func (a *FilesAdapter) deleteRejectedUpload(ctx context.Context, providerFileID string) {
	if strings.TrimSpace(providerFileID) == "" {
		return
	}
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_ = a.Delete(cleanupCtx, providerFileID)
}

func fileTooLargeError(maxBytes int64) error {
	return apierror.NewError(
		http.StatusRequestEntityTooLarge,
		"invalid_request_error",
		"file_too_large",
		"file",
		fmt.Sprintf("Qwen file extraction accepts at most %d bytes for this media type.", maxBytes),
	)
}
