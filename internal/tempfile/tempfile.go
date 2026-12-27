// Package tempfile stores what is too large for the memory of a request, for as long
// as the request needs it.
package tempfile

import (
	"errors"
	"fmt"
	"io"
	"os"
)

// File is written once from the start and can then be read. It is gone once it is
// closed.
type File struct {
	file *os.File
	path string // while the file has one
	size int64
}

// Error is a failure of the storage itself, as opposed to one of whatever delivers
// the content.
type Error struct{ err error }

func (e *Error) Error() string { return fmt.Sprintf("temporary storage: %v", e.err) }
func (e *Error) Unwrap() error { return e.err }

// New creates an empty file that only the user of this process can open.
func New() (*File, error) {
	file, err := os.CreateTemp("", "polaris-*")
	if err != nil {
		return nil, &Error{err}
	}
	created := &File{file: file, path: file.Name()}
	// Most systems let an open file lose its name, and then not even a crash leaves
	// the content behind.
	if os.Remove(created.path) == nil {
		created.path = ""
	}
	return created, nil
}

// Write appends to the file.
func (f *File) Write(p []byte) (int, error) {
	n, err := f.file.Write(p)
	f.size += int64(n)
	return n, wrap(err)
}

// ReadAt implements io.ReaderAt.
func (f *File) ReadAt(p []byte, offset int64) (int, error) {
	n, err := f.file.ReadAt(p, offset)
	return n, wrap(err)
}

// Size returns how much has been written.
func (f *File) Size() int64 { return f.size }

// Close deletes the file.
func (f *File) Close() error {
	err := f.file.Close()
	if f.path != "" {
		err = errors.Join(err, os.Remove(f.path))
		f.path = ""
	}
	return wrap(err)
}

func wrap(err error) error {
	if err == nil || errors.Is(err, io.EOF) {
		return err
	}
	return &Error{err}
}
