package modality

import (
	"context"
	"io"
	"time"
)

type FilePurpose string

const (
	FilePurposeUserData   FilePurpose = "user_data"
	FilePurposeVision     FilePurpose = "vision"
	FilePurposeAssistants FilePurpose = "assistants"
)

func (p FilePurpose) Valid() bool {
	switch p {
	case FilePurposeUserData, FilePurposeVision, FilePurposeAssistants:
		return true
	default:
		return false
	}
}

// ProviderFileHandle is a file that a provider has stored.
type ProviderFileHandle struct {
	ProviderFileID string
	MimeType       string     // empty if the provider does not name one
	ExpiresAt      *time.Time // when the provider deletes the file by itself
}

type FileMaterializeRequest struct {
	MimeType string
	Filename string
	Purpose  FilePurpose
	// Body streams immutable Polaris-owned content. The caller owns its
	// lifecycle and keeps it open until Materialize returns.
	Body io.Reader
	// Size is exact when positive and unknown when zero. Negative sizes are
	// invalid.
	Size int64
	// MaxBytes is the deployment-specific upload ceiling. Adapters additionally
	// enforce Polaris's absolute ceiling and any lower provider limit.
	MaxBytes int64
}

// FilesAdapter keeps copies of stored files at a provider.
type FilesAdapter interface {
	// Materialize uploads a file. A handle beside an error names a file that the
	// provider has stored although the upload failed. The caller has to get it
	// deleted.
	Materialize(ctx context.Context, req *FileMaterializeRequest) (*ProviderFileHandle, error)
	// Delete succeeds when the file no longer exists.
	Delete(ctx context.Context, providerFileID string) error
}
