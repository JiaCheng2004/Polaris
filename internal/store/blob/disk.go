package blob

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// DiskStore keeps objects as files below one directory. It is meant for local development.
type DiskStore struct {
	root string
}

func NewDiskStore(root string) (*DiskStore, error) {
	if root == "" {
		return nil, errors.New("disk blob root is required")
	}
	// Later changes of the working directory must not move the store.
	absolute, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("resolve disk blob root: %w", err)
	}
	if err := os.MkdirAll(absolute, 0o700); err != nil {
		return nil, fmt.Errorf("create disk blob root: %w", err)
	}
	return &DiskStore{root: absolute}, nil
}

// Put writes a file beside the final one and renames it, so nobody reads half an object.
func (s *DiskStore) Put(ctx context.Context, key string, body io.Reader, size int64, _ string) error {
	path, err := s.path(ctx, key)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create blob directory: %w", err)
	}
	unfinished, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return fmt.Errorf("create blob: %w", err)
	}
	written, err := io.Copy(unfinished, body)
	err = errors.Join(err, unfinished.Close(), ctx.Err())
	if err == nil && written != size {
		err = fmt.Errorf("expected %d bytes, received %d", size, written)
	}
	if err == nil {
		err = os.Rename(unfinished.Name(), path)
	}
	if err != nil {
		_ = os.Remove(unfinished.Name())
		return fmt.Errorf("write blob: %w", err)
	}
	return nil
}

func (s *DiskStore) Get(ctx context.Context, key string) (io.ReadCloser, int64, error) {
	path, err := s.path(ctx, key)
	if err != nil {
		return nil, 0, err
	}
	file, err := os.Open(path) //nolint:gosec // s.path keeps it below the root
	if errors.Is(err, os.ErrNotExist) {
		return nil, 0, ErrNotFound
	}
	if err != nil {
		return nil, 0, err
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, 0, err
	}
	return file, info.Size(), nil
}

func (s *DiskStore) Delete(ctx context.Context, key string) error {
	path, err := s.path(ctx, key)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (s *DiskStore) path(ctx context.Context, key string) (string, error) {
	if err := checkKey(key); err != nil {
		return "", err
	}
	return filepath.Join(s.root, filepath.FromSlash(key)), ctx.Err()
}
