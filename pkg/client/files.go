package client

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// FileUploadRequest is a file in memory. The gateway finds out its type if
// neither ContentType nor MimeType says it.
type FileUploadRequest struct {
	File []byte
	// IdempotencyKey identifies this upload. If it is empty, the client creates a
	// key and reports it in the error of a failed upload.
	IdempotencyKey string
	Filename       string
	ContentType    string
	Purpose        string
	MimeType       string
	Metadata       map[string]string
	ExpiresAt      string
}

// FileReaderUploadRequest streams a file without retaining it in memory.
// Size must be the exact positive byte length of Reader.
type FileReaderUploadRequest struct {
	Reader io.Reader
	Size   int64
	// IdempotencyKey identifies this upload. If it is empty, the client creates a
	// key and reports it in the error of a failed upload.
	IdempotencyKey string
	Filename       string
	ContentType    string
	Purpose        string
	MimeType       string
	Metadata       map[string]string
	ExpiresAt      string
}

// FileURLUploadRequest is a file that the gateway downloads once. The address
// is not stored, so it may contain a credential.
type FileURLUploadRequest struct {
	URL string `json:"url"`
	// IdempotencyKey identifies this upload. If it is empty, the client creates a
	// key and reports it in the error of a failed upload.
	IdempotencyKey string            `json:"-"`
	Filename       string            `json:"filename,omitempty"`
	MimeType       string            `json:"mime_type,omitempty"`
	Purpose        string            `json:"purpose,omitempty"`
	Metadata       map[string]string `json:"metadata,omitempty"`
	ExpiresAt      string            `json:"expires_at,omitempty"`
}

// FileObject describes a stored file.
type FileObject struct {
	ID        string              `json:"id"`
	Object    string              `json:"object"`
	Bytes     int64               `json:"bytes"`
	CreatedAt int64               `json:"created_at"`
	Filename  string              `json:"filename"`
	Purpose   string              `json:"purpose"`
	Polaris   FilePolarisMetadata `json:"polaris"`
}

// FilePolarisMetadata is what the format of OpenAI has no place for.
type FilePolarisMetadata struct {
	Sha256         string            `json:"sha256"`
	MimeType       string            `json:"mime_type"`
	ProjectID      string            `json:"project_id"`
	ExpiresAt      *int64            `json:"expires_at,omitempty"` // nil if the file stays
	HasInlineBytes bool              `json:"has_inline_bytes"`
	HasBlobBacking bool              `json:"has_blob_backing"`
	Metadata       map[string]string `json:"metadata,omitempty"`
	// ContentURL offers the content for a short time. Pass it to
	// [Client.OpenFileContent].
	ContentURL string `json:"content_url,omitempty"`
}

// FileList is a page of files. HasMore says whether there is another one, which
// begins after the last file of this page.
type FileList struct {
	Object  string       `json:"object"`
	Data    []FileObject `json:"data"`
	HasMore bool         `json:"has_more"`
}

// ListFilesParams selects a page of files. After is the ID of a file, and the
// page begins behind it.
type ListFilesParams struct {
	Limit   int
	After   string
	Purpose string
}

// FileContent is an owned streaming file download. The caller must close Body.
type FileContent struct {
	Body          io.ReadCloser
	ContentType   string
	ContentLength int64
	ContentDigest string
	ETag          string
}

// UploadFile uploads a file that is already in memory to the gateway's file
// store.
func (c *Client) UploadFile(ctx context.Context, req *FileUploadRequest) (*FileObject, error) {
	if req == nil {
		return nil, fmt.Errorf("request is required")
	}
	if len(req.File) == 0 {
		return nil, fmt.Errorf("file is required")
	}
	return c.UploadFileReader(ctx, &FileReaderUploadRequest{
		Reader:         bytes.NewReader(req.File),
		Size:           int64(len(req.File)),
		IdempotencyKey: req.IdempotencyKey,
		Filename:       req.Filename,
		ContentType:    req.ContentType,
		Purpose:        req.Purpose,
		MimeType:       req.MimeType,
		Metadata:       req.Metadata,
		ExpiresAt:      req.ExpiresAt,
	})
}

// UploadFileReader uploads a file while reading it. The reader is read once and
// must return exactly Size bytes.
//
// The gateway can answer before it has received the whole file. Reading then
// stops, but a Read call that is already running may still finish after this
// method has returned.
func (c *Client) UploadFileReader(ctx context.Context, req *FileReaderUploadRequest) (*FileObject, error) {
	if req == nil {
		return nil, fmt.Errorf("request is required")
	}
	key, err := idempotencyKey(req.IdempotencyKey)
	if err != nil {
		return nil, err
	}
	body, err := newUploadBody(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = body.Close() }()
	resp, err := c.open(ctx, call{
		method: http.MethodPost, url: c.endpoint("/v1/files", nil), accept: "application/json",
		contentType: body.contentType, body: body, idempotencyKey: key,
	})
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	var file FileObject
	if err := c.decodeJSON(resp, &file); err != nil {
		return nil, err
	}
	return &file, nil
}

// UploadFileURL registers a file with the gateway by its source URL.
func (c *Client) UploadFileURL(ctx context.Context, req *FileURLUploadRequest) (*FileObject, error) {
	if req == nil {
		return nil, fmt.Errorf("request is required")
	}
	var file FileObject
	if err := c.createJSON(ctx, "/v1/files", req.IdempotencyKey, req, &file); err != nil {
		return nil, err
	}
	return &file, nil
}

// ListFiles lists files.
func (c *Client) ListFiles(ctx context.Context, params *ListFilesParams) (*FileList, error) {
	query := url.Values{}
	if params != nil {
		if params.Limit < 0 || params.Limit > 100 {
			return nil, fmt.Errorf("limit must be between 1 and 100 when provided")
		}
		if params.Limit > 0 {
			query.Set("limit", strconv.Itoa(params.Limit))
		}
		if strings.TrimSpace(params.After) != "" {
			query.Set("after", params.After)
		}
		if strings.TrimSpace(params.Purpose) != "" {
			query.Set("purpose", params.Purpose)
		}
	}
	var out FileList
	if err := c.doJSON(ctx, http.MethodGet, "/v1/files", query, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetFile retrieves the file.
func (c *Client) GetFile(ctx context.Context, fileID string) (*FileObject, error) {
	path, err := resourcePath("/v1/files/", "fileID", fileID)
	if err != nil {
		return nil, err
	}
	var out FileObject
	if err := c.doJSON(ctx, http.MethodGet, path, nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DeleteFile deletes the file.
func (c *Client) DeleteFile(ctx context.Context, fileID string) error {
	path, err := resourcePath("/v1/files/", "fileID", fileID)
	if err != nil {
		return err
	}
	return c.doJSON(ctx, http.MethodDelete, path, nil, nil, nil)
}

// resourcePath returns the path of one resource. The ID is escaped, so that it
// cannot address another resource.
func resourcePath(prefix string, name string, id string) (string, error) {
	switch id = strings.TrimSpace(id); id {
	case "":
		return "", fmt.Errorf("%s is required", name)
	case ".", "..":
		return "", fmt.Errorf("%s %q is not a valid ID", name, id)
	}
	return prefix + url.PathEscape(id), nil
}

// DownloadFileContent downloads a file into memory. The size is limited by
// [WithMaxResponseBytes].
func (c *Client) DownloadFileContent(ctx context.Context, contentURL string) ([]byte, string, error) {
	resp, err := c.openFileContent(ctx, contentURL)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := readBody(resp, c.maxResponseBytes)
	if err != nil {
		return nil, "", responseError(resp, fmt.Errorf("read file content: %w", err))
	}
	return data, resp.Header.Get("Content-Type"), nil
}

// OpenFileContent opens a file for reading. The caller must close the returned
// Body. The timeout covers only the wait for the first byte; ctx limits the
// transfer.
//
// The API key is sent only to the gateway itself, and redirects are errors.
func (c *Client) OpenFileContent(ctx context.Context, contentURL string) (*FileContent, error) {
	resp, err := c.openFileContent(ctx, contentURL)
	if err != nil {
		return nil, err
	}
	return &FileContent{
		Body:          resp.Body,
		ContentType:   resp.Header.Get("Content-Type"),
		ContentLength: resp.ContentLength,
		ContentDigest: resp.Header.Get("Content-Digest"),
		ETag:          resp.Header.Get("ETag"),
	}, nil
}

func (c *Client) openFileContent(ctx context.Context, contentURL string) (*http.Response, error) {
	if strings.TrimSpace(contentURL) == "" {
		return nil, fmt.Errorf("contentURL is required")
	}
	target, err := c.resolveURL(contentURL)
	if err != nil {
		return nil, err
	}
	if target.Scheme != "http" && target.Scheme != "https" {
		return nil, fmt.Errorf("contentURL must use http or https")
	}
	return c.open(ctx, call{method: http.MethodGet, url: target.String(), accept: "*/*"})
}
