package anthropic

import (
	"context"
	"net/http"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/multipartstream"
	"github.com/JiaCheng2004/Polaris/internal/transport"
)

const (
	filesBeta            = "files-api-2025-04-14"
	maxFileResponseBytes = 1 << 20
)

// FilesAdapter stores files with Anthropic.
type FilesAdapter struct {
	client *Client
}

func NewFilesAdapter(client *Client) *FilesAdapter {
	return &FilesAdapter{client: client}
}

// Materialize uploads a stored file so that later requests can refer to it.
func (a *FilesAdapter) Materialize(ctx context.Context, req *modality.FileMaterializeRequest) (*modality.ProviderFileHandle, error) {
	upload, err := multipartstream.New(ctx, nil, multipartstream.File{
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
		ID       string `json:"id"`
		MimeType string `json:"mime_type"`
	}
	err = multipartstream.Post(ctx, a.client.Client, "/v1/files", upload, maxFileResponseBytes, &stored, func() error {
		if stored.ID == "" {
			return apierror.InvalidResponse("Anthropic returned a file without an ID.")
		}
		return nil
	}, withBetas(filesBeta))
	if stored.ID == "" {
		return nil, err
	}
	return &modality.ProviderFileHandle{ProviderFileID: stored.ID, MimeType: stored.MimeType}, err
}

func (a *FilesAdapter) Delete(ctx context.Context, providerFileID string) error {
	providerFileID = strings.TrimSpace(providerFileID)
	if providerFileID == "" {
		return apierror.InvalidRequest("missing_file_id", "file_id", "Provider file id is required.")
	}
	return a.client.JSON(ctx, http.MethodDelete, "/v1/files/"+providerFileID, nil, nil, withBetas(filesBeta), transport.WithMissingOK())
}
