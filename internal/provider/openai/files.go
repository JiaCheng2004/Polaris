package openai

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/multipartstream"
	"github.com/JiaCheng2004/Polaris/internal/transport"
)

const maxFileResponseBytes = 1 << 20

// FilesAdapter stores files with OpenAI.
type FilesAdapter struct {
	client *Client
}

func NewFilesAdapter(client *Client) *FilesAdapter {
	return &FilesAdapter{client: client}
}

// Materialize uploads a stored file so that later requests can refer to it.
func (a *FilesAdapter) Materialize(ctx context.Context, req *modality.FileMaterializeRequest) (*modality.ProviderFileHandle, error) {
	if !req.Purpose.Valid() {
		return nil, apierror.InvalidRequest("invalid_purpose", "purpose", "File purpose must be user_data, vision, or assistants.")
	}
	upload, err := multipartstream.New(ctx, []multipartstream.Field{{Name: "purpose", Value: string(req.Purpose)}}, multipartstream.File{
		FieldName: "file",
		Filename:  req.Filename,
		MediaType: req.MimeType,
		Body:      req.Body,
		Size:      req.Size,
		MaxBytes:  req.MaxBytes,
	})
	if err != nil {
		return nil, err
	}
	defer func() { _ = upload.Close() }()

	var stored struct {
		ID        string `json:"id"`
		ExpiresAt int64  `json:"expires_at"`
	}
	err = multipartstream.Post(ctx, a.client.Client, "/files", upload, maxFileResponseBytes, &stored, func() error {
		if stored.ID == "" {
			return apierror.InvalidResponse("OpenAI returned a file without an ID.")
		}
		return nil
	})
	if stored.ID == "" {
		return nil, err
	}
	handle := &modality.ProviderFileHandle{ProviderFileID: stored.ID}
	if stored.ExpiresAt > 0 {
		handle.ExpiresAt = new(time.Unix(stored.ExpiresAt, 0).UTC())
	}
	return handle, err
}

func (a *FilesAdapter) Delete(ctx context.Context, providerFileID string) error {
	providerFileID = strings.TrimSpace(providerFileID)
	if providerFileID == "" {
		return apierror.InvalidRequest("missing_file_id", "file_id", "Provider file id is required.")
	}
	var response struct {
		Deleted bool `json:"deleted"`
	}
	return a.client.JSONValidate(ctx, http.MethodDelete, "/files/"+providerFileID, nil, &response, func() error {
		if !response.Deleted {
			return apierror.InvalidResponse("OpenAI did not confirm the deletion of a file.")
		}
		return nil
	}, transport.WithMaxResponseBytes(maxFileResponseBytes), transport.WithMissingOK())
}
