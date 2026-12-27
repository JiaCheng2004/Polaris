package blob

import (
	"encoding/pem"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNormalizeS3Endpoint(t *testing.T) {
	endpoint, secure, err := normalizeS3Endpoint("https://minio.example.com", true)
	if err != nil {
		t.Fatalf("normalizeS3Endpoint() error = %v", err)
	}
	if endpoint != "minio.example.com" || !secure {
		t.Fatalf("unexpected endpoint=%q secure=%v", endpoint, secure)
	}
	for _, test := range []struct {
		endpoint string
		secure   bool
	}{
		{endpoint: "https://minio.example.com", secure: false},
		{endpoint: "http://minio.example.com", secure: true},
		{endpoint: "https://user@minio.example.com", secure: true},
		{endpoint: "https://minio.example.com/path", secure: true},
		{endpoint: "minio.example.com/path", secure: true},
	} {
		if _, _, err := normalizeS3Endpoint(test.endpoint, test.secure); err == nil {
			t.Fatalf("normalizeS3Endpoint(%q, %t) unexpectedly succeeded", test.endpoint, test.secure)
		}
	}
	endpoint, secure, err = normalizeS3Endpoint("minio.example.com:9000", false)
	if err != nil || endpoint != "minio.example.com:9000" || secure {
		t.Fatalf("scheme-less endpoint = %q, %t, %v", endpoint, secure, err)
	}
}

func TestNormalizeS3EndpointErrorDoesNotReflectUserinfo(t *testing.T) {
	const secret = "do-not-reflect-this-secret"
	_, _, err := normalizeS3Endpoint("https://user:"+secret+"%zz@s3.example.com", true)
	if err == nil {
		t.Fatal("normalizeS3Endpoint accepted invalid userinfo")
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("normalizeS3Endpoint error reflected userinfo: %v", err)
	}
}

func TestS3ConnectionSettings(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Last-Modified", "Mon, 02 Mar 2026 05:06:07 GMT")
	}))
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	server.StartTLS()
	defer server.Close()
	authority := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(authority, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	options := func(change func(*S3Options)) S3Options {
		o := S3Options{Endpoint: server.URL, Bucket: "bucket", Region: "us-east-1", AccessKeyID: "id", SecretAccessKey: "secret", UseSSL: true, TLS: TLSOptions{CAFile: authority}}
		change(&o)
		return o
	}
	trusted, err := NewS3Store(options(func(*S3Options) {}))
	if err != nil {
		t.Fatal(err)
	}
	if body, _, err := trusted.Get(t.Context(), "key"); err != nil {
		t.Errorf("a server with the configured authority: %v", err)
	} else {
		_ = body.Close()
	}
	unknown, err := NewS3Store(options(func(o *S3Options) { o.TLS = TLSOptions{} }))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := unknown.Get(t.Context(), "key"); err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Errorf("a server with an unknown authority: %v", err)
	}

	for name, change := range map[string]func(*S3Options){
		"no bucket":            func(o *S3Options) { o.Bucket = " " },
		"no endpoint":          func(o *S3Options) { o.Endpoint = "" },
		"options without TLS":  func(o *S3Options) { o.Endpoint, o.UseSSL = "localhost:9000", false },
		"missing certificates": func(o *S3Options) { o.TLS.CAFile = "/does/not/exist" },
	} {
		if _, err := NewS3Store(options(change)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
