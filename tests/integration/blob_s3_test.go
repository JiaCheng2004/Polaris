package integration

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"strings"
	"testing"
	"uuid"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"

	"github.com/JiaCheng2004/Polaris/internal/servicetest"
	"github.com/JiaCheng2004/Polaris/internal/store/blob"
)

func TestS3BlobStore(t *testing.T) {
	options := blob.S3Options{
		Endpoint: servicetest.Address(t, servicetest.S3), Bucket: "polaris", Region: "us-east-1",
		AccessKeyID: servicetest.S3AccessKeyID, SecretAccessKey: servicetest.S3SecretAccessKey,
	}
	store, err := blob.NewS3Store(options)
	if err != nil {
		t.Fatal(err)
	}
	key := "projects/" + uuid.New().String() + "/files/file/sha256/digest"
	t.Cleanup(func() { _ = store.Delete(context.Background(), key) })

	if err := store.Delete(t.Context(), key); err != nil {
		t.Fatalf("Delete() of a missing object: error = %v", err)
	}
	if _, _, err := store.Get(t.Context(), key); !errors.Is(err, blob.ErrNotFound) {
		t.Fatalf("Get() of a missing object: error = %v", err)
	}
	// The client sends an object of more than 16 MiB in several parts.
	for _, size := range []int{1, 1 << 20, 17 << 20} {
		content := bytes.Repeat([]byte{byte(size), 0, 255, '\n', 7}, size/5+1)[:size]
		if err := store.Put(t.Context(), key, bytes.NewReader(content), int64(size), "application/octet-stream"); err != nil {
			t.Fatalf("Put() of %d bytes: error = %v", size, err)
		}
		body, reported, err := store.Get(t.Context(), key)
		if err != nil {
			t.Fatalf("Get() of %d bytes: error = %v", size, err)
		}
		digest := sha256.New()
		if _, err := io.Copy(digest, body); err != nil {
			t.Fatalf("read %d bytes: error = %v", size, err)
		}
		_ = body.Close()
		if want := sha256.Sum256(content); reported != int64(size) || !bytes.Equal(digest.Sum(nil), want[:]) {
			t.Fatalf("object of %d bytes came back with size %d or other content", size, reported)
		}
	}
	if err := store.Delete(t.Context(), key); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.Get(t.Context(), key); !errors.Is(err, blob.ErrNotFound) {
		t.Fatalf("Get() after Delete(): error = %v", err)
	}

	// What a gateway that crashed during the upload of a large file leaves behind.
	endpoint := strings.TrimPrefix(options.Endpoint, "http://")
	core, err := minio.NewCore(endpoint, &minio.Options{Creds: credentials.NewStaticV4(options.AccessKeyID, options.SecretAccessKey, ""), Region: options.Region})
	if err != nil {
		t.Fatal(err)
	}
	upload, err := core.NewMultipartUpload(t.Context(), options.Bucket, key, minio.PutObjectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	part := bytes.Repeat([]byte("part"), 5<<18)
	if _, err := core.PutObjectPart(t.Context(), options.Bucket, key, upload, 1, bytes.NewReader(part), int64(len(part)), minio.PutObjectPartOptions{}); err != nil {
		t.Fatal(err)
	}
	unfinished := func() int {
		t.Helper()
		uploads, err := core.ListMultipartUploads(t.Context(), options.Bucket, key, "", "", "", 10)
		if err != nil {
			t.Fatal(err)
		}
		return len(uploads.Uploads)
	}
	if count := unfinished(); count != 1 {
		t.Fatalf("%d unfinished uploads, want 1", count)
	}
	if err := store.Delete(t.Context(), key); err != nil || unfinished() != 0 {
		t.Fatalf("Delete() error = %v, %d unfinished uploads are left", err, unfinished())
	}

	for name, change := range map[string]func(*blob.S3Options){
		"missing bucket": func(options *blob.S3Options) { options.Bucket = "polaris-no-such-bucket" },
		"wrong secret":   func(options *blob.S3Options) { options.SecretAccessKey = "wrong" },
	} {
		broken := options
		change(&broken)
		store, err := blob.NewS3Store(broken)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := store.Get(t.Context(), key); err == nil || errors.Is(err, blob.ErrNotFound) {
			t.Errorf("Get() with %s: error = %v, must not look like a missing object", name, err)
		}
	}
}
