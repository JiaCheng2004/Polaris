// Package files turns the file references of a request into what the target
// provider accepts, and deletes what the gateway has stored outside the
// database.
package files

import (
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/store"
)

type AdapterRegistry interface {
	GetFilesAdapter(providerName string) (modality.FilesAdapter, error)
	FileHandleNamespaces(providerName, modelID, operation string, purpose modality.FilePurpose) ([]string, error)
	FileCleanupScopes(providerName string) ([]string, error)
}

// ResolverStore is what the Resolver needs from the file store. It can read the
// files of a given project and maintain their provider handles, nothing else.
type ResolverStore interface {
	GetFileForProject(ctx context.Context, polarisID, projectID string) (*store.File, error)
	GetFileMetadataForProject(ctx context.Context, polarisID, projectID string) (*store.File, error)
	ListFileProviderHandles(ctx context.Context, polarisID string) ([]store.FileProviderHandle, error)
	ClaimFileProviderMaterialization(ctx context.Context, claim store.FileProviderMaterializationClaim, now time.Time) error
	RenewFileProviderMaterialization(ctx context.Context, claimID, polarisID, namespace string, leaseExpiresAt time.Time) error
	ReleaseFileProviderMaterialization(ctx context.Context, claimID, polarisID, namespace string) error
	CommitFileProviderMaterialization(ctx context.Context, claimID string, handle store.FileProviderHandle, completedAt time.Time) (store.FileProviderMaterializationResult, error)
	AbandonFileProviderMaterialization(ctx context.Context, claimID string, handle store.FileProviderHandle, abandonedAt time.Time) error
}

// IDPrefix starts the ID of every file that was uploaded to Polaris.
const IDPrefix = "pl_file_"

const fileMaterializeOperation = "file_materialize"

type Resolver struct {
	Store    ResolverStore
	Registry AdapterRegistry
	Config   config.FilesConfig
	// BeforeMaterialize runs before a file is sent to a provider. Its error stops
	// the upload.
	BeforeMaterialize func() error
}

// Resolve returns an attachment of a request as a provider gets it. A stored file
// becomes the ID of the copy that the provider has, or inline data if it takes no
// uploads. A URL and inline data stay what they are.
func (r Resolver) Resolve(ctx context.Context, attachment *modality.FilePart, projectID, providerName, modelID string) (*modality.FilePart, error) {
	resolved := *attachment
	resolved.URL, resolved.Data = strings.TrimSpace(attachment.URL), strings.TrimSpace(attachment.Data)
	fileID := strings.TrimSpace(attachment.FileID)
	if fileID == "" {
		return &resolved, nil
	}
	// Projects share the accounts at the providers, so an ID that a provider issued
	// could belong to a file of another project.
	if !strings.HasPrefix(fileID, IDPrefix) {
		return nil, apierror.InvalidRequest("invalid_file_id", "file_id", "Field 'file_id' must name a file that was uploaded to Polaris.")
	}
	stored, err := r.resolveStored(ctx, fileID, projectID, providerName, modelID)
	if err != nil {
		return nil, err
	}
	stored.Citations = attachment.Citations
	return stored, nil
}

func (r Resolver) resolveStored(ctx context.Context, polarisID, projectID, providerName, modelID string) (*modality.FilePart, error) {
	if r.Store == nil {
		return nil, apierror.StoreUnavailable(errors.New("no file store is configured"))
	}
	file, err := r.Store.GetFileMetadataForProject(ctx, polarisID, projectID)
	if err != nil {
		return nil, fileStoreError(err)
	}
	if file.ExpiresAt != nil && !time.Now().Before(*file.ExpiresAt) {
		return nil, apierror.NewError(http.StatusGone, "invalid_request_error", "file_expired", "file_id", "File has expired.")
	}
	if r.Registry != nil && !preferVisionTransport(providerName, file.MimeType) {
		if adapter, err := r.Registry.GetFilesAdapter(providerName); err == nil && adapter != nil {
			return r.resolveAtProvider(ctx, adapter, file, providerName, modelID)
		}
	}
	return r.resolveInline(ctx, file)
}

func (r Resolver) resolveInline(ctx context.Context, file *store.File) (*modality.FilePart, error) {
	if file.Size > r.Config.Materialize.InlineFallbackMax {
		return nil, apierror.NewError(http.StatusBadRequest, "capability_not_supported", "provider_lacks_files_api", "file_id", "The selected provider accepts this file only as inline data, and the file is too large for that.")
	}
	content, err := Open(ctx, r.Store, r.Config, file)
	if err != nil {
		return nil, err
	}
	defer func() { _ = content.Close() }()
	data, err := io.ReadAll(content)
	if err != nil {
		return nil, err
	}
	return &modality.FilePart{Data: base64.StdEncoding.EncodeToString(data), MimeType: file.MimeType, Filename: file.OriginalFilename}, nil
}

// resolveAtProvider refers to the copy of the file that the provider has. The
// first request uploads it.
func (r Resolver) resolveAtProvider(ctx context.Context, adapter modality.FilesAdapter, file *store.File, providerName, modelID string) (*modality.FilePart, error) {
	namespaces, err := r.Registry.FileHandleNamespaces(providerName, modelID, fileMaterializeOperation, file.Purpose)
	if err != nil {
		return nil, fmt.Errorf("derive provider file namespace: %w", err)
	}
	cleanupScopes, err := r.Registry.FileCleanupScopes(providerName)
	if err != nil {
		return nil, fmt.Errorf("derive provider file cleanup scope: %w", err)
	}
	if len(namespaces) == 0 || len(cleanupScopes) == 0 {
		return nil, errors.New("the provider account has no namespace for files")
	}
	upload := providerUpload{
		Resolver: r, adapter: adapter, file: file, namespaces: namespaces,
		claim: store.FileProviderMaterializationClaim{
			PolarisID: file.PolarisID, Provider: providerName, Namespace: namespaces[0], CleanupScope: cleanupScopes[0],
			ModelID: modelID, Operation: fileMaterializeOperation, Purpose: file.Purpose,
		},
	}
	handle, err := upload.currentHandle(ctx)
	if err == nil && handle == nil {
		handle, err = upload.run(ctx)
	}
	if err != nil {
		return nil, err
	}
	return &modality.FilePart{FileID: handle.ProviderFileID, MimeType: cmp.Or(strings.TrimSpace(handle.MimeType), file.MimeType), Filename: file.OriginalFilename}, nil
}

// DataURI returns inline data as a URL.
func DataURI(mimeType string, b64 string) string {
	return "data:" + cmp.Or(strings.TrimSpace(mimeType), "application/octet-stream") + ";base64," + b64
}

func fileStoreError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, store.ErrNotFound):
		return apierror.NewError(http.StatusNotFound, "invalid_request_error", "file_not_found", "file_id", "File was not found.")
	default:
		return apierror.StoreUnavailable(err)
	}
}

func preferVisionTransport(providerName string, mimeType string) bool {
	if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(mimeType)), "image/") {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(providerName)) {
	case "openai", "qwen":
		return true
	default:
		return false
	}
}
