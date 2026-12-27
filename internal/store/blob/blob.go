// Package blob stores file content outside the database.
package blob

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"strings"
)

// ErrNotFound means that the store works but holds no object with the key.
var ErrNotFound = errors.New("blob not found")

type BlobStore interface {
	// Put stores size bytes under key and replaces an earlier object.
	Put(ctx context.Context, key string, body io.Reader, size int64, mime string) error
	// Get returns the content and its size, or ErrNotFound.
	Get(ctx context.Context, key string) (io.ReadCloser, int64, error)
	// Delete succeeds when there is no object with the key.
	Delete(ctx context.Context, key string) error
}

// checkKey refuses keys that could lead out of a store. The gateway makes all keys itself,
// so a refused one is a defect or a manipulated record.
func checkKey(key string) error {
	if !fs.ValidPath(key) || key == "." || strings.Contains(key, `\`) {
		return fmt.Errorf("invalid blob key %q", key)
	}
	return nil
}
