package files

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/store"
)

func TestAttachmentsThatNeedNoStore(t *testing.T) {
	for name, test := range map[string]struct{ part, want modality.FilePart }{
		"inline": {modality.FilePart{Data: " Y29udGVudA== "}, modality.FilePart{Data: "Y29udGVudA=="}},
		"url":    {modality.FilePart{URL: " https://example.com/a.pdf "}, modality.FilePart{URL: "https://example.com/a.pdf"}},
	} {
		t.Run(name, func(t *testing.T) {
			test.part.MimeType, test.part.Filename, test.part.Citations = "application/pdf", "a.pdf", new(bool)
			test.want.MimeType, test.want.Filename, test.want.Citations = "application/pdf", "a.pdf", test.part.Citations
			resolved, err := Resolver{}.Resolve(t.Context(), &test.part, testProject, testProvider, testModel)
			if err != nil || *resolved != test.want {
				t.Fatalf("Resolve() = %+v, %v; want %+v", resolved, err, test.want)
			}
		})
	}
	if got := DataURI(" ", "Yg=="); got != "data:application/octet-stream;base64,Yg==" {
		t.Errorf("DataURI() = %s", got)
	}
}

// All projects share the accounts at the providers.
func TestProviderFileIDsAreRefused(t *testing.T) {
	for _, fileID := range []string{"file-1", " file_011CNha8iCJcU1wXNR6q4V8w ", "files/abc", "https://example.com/pl_file_1"} {
		_, err := Resolver{Store: newDatabase(t), Registry: newFakeProvider()}.Resolve(t.Context(), &modality.FilePart{FileID: fileID}, testProject, testProvider, testModel)
		wantCode(t, err, http.StatusBadRequest, "invalid_file_id")
	}
}

func TestStoredFileIsOnlyForItsProjectAndLifetime(t *testing.T) {
	database := newDatabase(t)
	resolver := Resolver{Store: database, Registry: newFakeProvider()}
	past := time.Now().Add(-time.Second)
	expired := storeFile(t, database, "content", func(file *store.File) { file.ExpiresAt = &past })
	_, err := resolve(t.Context(), resolver, expired, testModel)
	wantCode(t, err, http.StatusGone, "file_expired")

	future := time.Now().Add(time.Minute)
	wantProviderFile(t, resolver, storeFile(t, database, "content", func(file *store.File) { file.ExpiresAt = &future }), "provider-file-1")

	foreign := storeFile(t, database, "content")
	foreign.ProjectID = "another project"
	_, err = resolve(t.Context(), resolver, foreign, testModel)
	wantCode(t, err, http.StatusNotFound, "file_not_found")

	_, err = resolve(t.Context(), Resolver{}, foreign, testModel)
	wantCode(t, err, http.StatusServiceUnavailable, "store_unavailable")
}

func TestStoredFileIsSentInline(t *testing.T) {
	database := newDatabase(t)
	content := "content of a file"
	image := storeFile(t, database, content, func(file *store.File) { file.MimeType = "image/png" })
	text := storeFile(t, database, content)
	provider := newFakeProvider()
	for name, test := range map[string]struct {
		provider string
		file     store.File
	}{
		"provider without files":  {provider: "groq", file: text},
		"provider without images": {provider: "openai", file: image},
	} {
		t.Run(name, func(t *testing.T) {
			resolver := Resolver{Store: database, Registry: provider}
			resolver.Config.Materialize.InlineFallbackMax = int64(len(content))
			source := &modality.FilePart{FileID: test.file.PolarisID, Citations: new(true)}
			resolved, err := resolver.Resolve(t.Context(), source, testProject, test.provider, "model")
			want := modality.FilePart{Data: base64.StdEncoding.EncodeToString([]byte(content)), MimeType: test.file.MimeType, Filename: "notes.txt", Citations: source.Citations}
			if err != nil || *resolved != want {
				t.Fatalf("Resolve() = %+v, %v; want %+v", resolved, err, want)
			}
			for _, limit := range []int64{int64(len(content)) - 1, 0, -1} {
				resolver.Config.Materialize.InlineFallbackMax = limit
				_, err = resolver.Resolve(t.Context(), source, testProject, test.provider, "model")
				wantCode(t, err, http.StatusBadRequest, "provider_lacks_files_api")
			}
		})
	}
	if provider.uploads != 0 {
		t.Fatalf("%d uploads", provider.uploads)
	}
}

func TestStoredContentMustMatchItsMetadata(t *testing.T) {
	cfg := diskConfig(t)
	database := newDatabase(t)
	resolver := Resolver{Store: database, Config: cfg.Files}
	inline := storeFile(t, database, "content")
	large := storeBlobFile(t, database, cfg, "large content")
	for _, file := range []store.File{inline, large} {
		if _, err := resolver.resolveInline(t.Context(), &file); err != nil {
			t.Fatalf("resolve intact content: %v", err)
		}
	}
	for name, change := range map[string]func(file *store.File){
		"other digest":     func(file *store.File) { file.Sha256 = strings.Repeat("0", 64) },
		"malformed digest": func(file *store.File) { file.Sha256 = "digest" },
		"short digest":     func(file *store.File) { file.Sha256 = file.Sha256[:62] },
		"size too small":   func(file *store.File) { file.Size-- },
		"size too large":   func(file *store.File) { file.Size++ },
		"no size":          func(file *store.File) { file.Size = 0 },
	} {
		for _, file := range []store.File{inline, large} {
			change(&file)
			_, err := resolver.resolveInline(t.Context(), &file)
			t.Log(name)
			wantCode(t, err, http.StatusBadGateway, "file_integrity_failed")
		}
	}
	putBlob(t, cfg, large.BlobKey, "wrong content")
	_, err := resolver.resolveInline(t.Context(), &large)
	wantCode(t, err, http.StatusBadGateway, "file_integrity_failed")
}

// A client that is told "not found" may forget its file.
func TestStorageOutageIsNotAMissingFile(t *testing.T) {
	cfg := diskConfig(t)
	database := newDatabase(t)
	file := storeBlobFile(t, database, cfg, "content")
	resolver := Resolver{Store: database, Config: cfg.Files}

	blobs, err := ActiveBlobStore(cfg.Files)
	if err != nil {
		t.Fatal(err)
	}
	if err := blobs.Delete(t.Context(), file.BlobKey); err != nil {
		t.Fatal(err)
	}
	_, err = resolver.resolveInline(t.Context(), &file)
	wantCode(t, err, http.StatusNotFound, "file_not_found")

	root := cfg.Files.Storage.DiskPath
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(root, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = resolver.resolveInline(t.Context(), &file)
	wantCode(t, err, http.StatusServiceUnavailable, "file_storage_unavailable")

	resolver.Config.Storage.DeploymentID = "another"
	_, err = resolver.resolveInline(t.Context(), &file)
	wantCode(t, err, http.StatusServiceUnavailable, "file_storage_authority_unavailable")
}

func TestVerifiedContent(t *testing.T) {
	content := []byte(strings.Repeat("content", 1000))
	intact := newFile(string(content))
	open := func(stored io.Reader) *Content {
		opened, err := openWith(t, stored, intact)
		if err != nil {
			t.Fatal(err)
		}
		return opened
	}
	for name, reader := range map[string]func(io.Reader) io.Reader{
		"as stored": func(r io.Reader) io.Reader { return r }, "byte by byte": iotest.OneByteReader, "halves": iotest.HalfReader,
		"end with the last bytes": iotest.DataErrReader,
	} {
		verified := open(reader(bytes.NewReader(content)))
		got, err := io.ReadAll(verified)
		if err != nil || !bytes.Equal(got, content) || !verified.verified {
			t.Errorf("%s: read %d bytes, %v, verified %t", name, len(got), err, verified.verified)
		}
	}

	// The end of a damaged file is held back, so that nobody takes the rest for a
	// complete one.
	damaged := bytes.Clone(content)
	damaged[0] = 'C'
	for name, reader := range map[string]func(io.Reader) io.Reader{
		"at once": func(r io.Reader) io.Reader { return r }, "byte by byte": iotest.OneByteReader, "end with the last bytes": iotest.DataErrReader,
	} {
		got, err := io.ReadAll(open(reader(bytes.NewReader(damaged))))
		wantCode(t, err, http.StatusBadGateway, "file_integrity_failed")
		if len(got) >= len(content) {
			t.Errorf("%s: read all %d bytes of a damaged file", name, len(got))
		}
	}
	_, err := io.ReadAll(open(bytes.NewReader(content[1:])))
	wantCode(t, err, http.StatusBadGateway, "file_integrity_failed")

	broken := open(io.MultiReader(bytes.NewReader(content[:10]), iotest.ErrReader(errors.New("connection lost"))))
	for range 2 {
		_, err = io.ReadAll(broken)
		wantCode(t, err, http.StatusServiceUnavailable, "file_storage_unavailable")
	}

	half := open(bytes.NewReader(content))
	if _, err := io.ReadFull(half, make([]byte, len(content)/2)); err != nil || half.verified || half.err != nil {
		t.Errorf("after half of the content: %v, verified %t, %v", err, half.verified, half.err)
	}
}

// openWith opens the file with other stored bytes than it had.
func openWith(t *testing.T, stored io.Reader, file store.File) (*Content, error) {
	t.Helper()
	database := contentStore{file: file}
	database.file.InlineBytes = make([]byte, file.Size)
	content, err := Open(t.Context(), database, config.FilesConfig{}, &file)
	if err == nil {
		content.stored = io.NopCloser(stored)
	}
	return content, err
}

type contentStore struct {
	ResolverStore
	file store.File
}

func (s contentStore) GetFileForProject(context.Context, string, string) (*store.File, error) {
	return &s.file, nil
}
