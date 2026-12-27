package tempfile

import (
	"errors"
	"io"
	"os"
	"testing"
)

func TestFile(t *testing.T) {
	directory := t.TempDir()
	t.Setenv("TMPDIR", directory)
	file, err := New()
	if err != nil {
		t.Fatal(err)
	}
	if info, err := file.file.Stat(); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v, %v", info.Mode(), err)
	}
	for _, part := range []string{"some ", "content"} {
		if n, err := file.Write([]byte(part)); n != len(part) || err != nil {
			t.Fatalf("Write() = %d, %v", n, err)
		}
	}
	for range 2 {
		content, err := io.ReadAll(io.NewSectionReader(file, 0, file.Size()))
		if err != nil || string(content) != "some content" {
			t.Fatalf("content = %q, %v", content, err)
		}
	}
	if n, err := file.ReadAt(make([]byte, 100), 5); n != 7 || err != io.EOF {
		t.Fatalf("ReadAt() = %d, %v", n, err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if left, err := os.ReadDir(directory); err != nil || len(left) != 0 {
		t.Fatalf("files left: %v, %v", left, err)
	}

	var failure *Error
	if _, err := file.Write([]byte("late")); !errors.As(err, &failure) || !errors.Is(err, os.ErrClosed) {
		t.Fatalf("Write() error = %v", err)
	}
	if _, err := file.ReadAt(make([]byte, 1), 0); !errors.As(err, &failure) {
		t.Fatalf("ReadAt() error = %v", err)
	}
	if err := file.Close(); !errors.As(err, &failure) {
		t.Fatalf("Close() error = %v", err)
	}
}

func TestFileThatKeepsItsName(t *testing.T) {
	directory := t.TempDir()
	t.Setenv("TMPDIR", directory)
	named, err := os.CreateTemp("", "polaris-*")
	if err != nil {
		t.Fatal(err)
	}
	file := &File{file: named, path: named.Name()}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if left, err := os.ReadDir(directory); err != nil || len(left) != 0 {
		t.Fatalf("files left: %v, %v", left, err)
	}
}

func TestNewWithoutADirectory(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir()+"/missing")
	var failure *Error
	if _, err := New(); !errors.As(err, &failure) || failure.Error() == "" {
		t.Fatalf("New() error = %v", err)
	}
}
