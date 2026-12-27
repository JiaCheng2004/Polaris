package files

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"hash"
	"io"
	"net/http"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/store"
	"github.com/JiaCheng2004/Polaris/internal/store/blob"
)

const maxVerifiedFileBytes int64 = 1 << 30

// ContentStore keeps the content of files that are small enough for the database.
type ContentStore interface {
	GetFileForProject(ctx context.Context, polarisID, projectID string) (*store.File, error)
}

// Open returns the content of a file as a stream, so that a large file never has to
// fit into memory. The caller closes it.
func Open(ctx context.Context, files ContentStore, cfg config.FilesConfig, file *store.File) (*Content, error) {
	digest, err := hex.DecodeString(strings.TrimSpace(file.Sha256))
	if err != nil || len(digest) != sha256.Size || file.Size <= 0 || file.Size > maxVerifiedFileBytes {
		return nil, fileIntegrityError()
	}
	stored, size, err := openStored(ctx, files, cfg, file)
	if err != nil {
		return nil, err
	}
	if size != file.Size {
		_ = stored.Close()
		return nil, fileIntegrityError()
	}
	return &Content{stored: stored, remaining: size, digest: digest, hash: sha256.New()}, nil
}

// openStored reads from the object store, or from the database if the file is
// small.
func openStored(ctx context.Context, files ContentStore, cfg config.FilesConfig, file *store.File) (io.ReadCloser, int64, error) {
	if file.BlobKey == "" {
		stored, err := files.GetFileForProject(ctx, file.PolarisID, file.ProjectID)
		if err != nil {
			return nil, 0, fileStoreError(err)
		}
		return io.NopCloser(bytes.NewReader(stored.InlineBytes)), int64(len(stored.InlineBytes)), nil
	}
	blobStore, err := BlobStoreForNamespace(cfg, file.BlobNamespace)
	if err != nil {
		return nil, 0, storageError("file_storage_authority_unavailable", "The storage authority for this file is not configured.", err)
	}
	body, size, err := blobStore.Get(ctx, file.BlobKey)
	if errors.Is(err, blob.ErrNotFound) {
		return nil, 0, apierror.NewError(http.StatusNotFound, "invalid_request_error", "file_not_found", "file_id", "File content was not found.")
	}
	if err != nil {
		return nil, 0, StorageOutage(err)
	}
	return body, size, nil
}

// Content compares size and digest with the metadata of the file while it is read.
type Content struct {
	stored    io.ReadCloser
	remaining int64
	digest    []byte
	hash      hash.Hash
	verified  bool
	err       error
}

// Read implements io.Reader. It gives out the last bytes only if all of them are right,
// so that whoever passes them on never completes a damaged file.
func (c *Content) Read(p []byte) (int, error) {
	if c.verified {
		return 0, io.EOF
	}
	if c.err != nil {
		return 0, c.err
	}
	n, err := c.stored.Read(p[:min(int64(len(p)), c.remaining)])
	c.remaining -= int64(n)
	_, _ = c.hash.Write(p[:n])
	switch {
	case c.remaining == 0:
		if c.verified = bytes.Equal(c.hash.Sum(nil), c.digest); c.verified {
			return n, nil
		}
		c.err = fileIntegrityError()
	case errors.Is(err, io.EOF):
		c.err = fileIntegrityError()
	case err != nil:
		c.err = StorageOutage(err)
	default:
		return n, nil
	}
	return 0, c.err
}

// Close implements io.Closer.
func (c *Content) Close() error { return c.stored.Close() }

func fileIntegrityError() error {
	return apierror.NewError(http.StatusBadGateway, "provider_error", "file_integrity_failed", "", "Stored file content does not match its immutable metadata.")
}

// StorageOutage is the error for a failure of the object store.
func StorageOutage(cause error) error {
	return storageError("file_storage_unavailable", "File storage is temporarily unavailable.", cause)
}

func storageError(code, message string, cause error) error {
	unavailable := apierror.NewError(http.StatusServiceUnavailable, "internal_error", code, "", message)
	unavailable.Upstream = failureReason(cause)
	return unavailable
}
