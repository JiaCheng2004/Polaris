package files

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/store/blob"
)

// rotate moves new files to another folder and retains the old one.
func rotate(t *testing.T, before *config.Config) *config.Config {
	t.Helper()
	after := *before
	old := before.Files.Storage
	after.Files.Storage = config.FileStorageConfig{
		BlobStore: "disk", DeploymentID: "rotated", DiskPath: t.TempDir(),
		RetainedAuthorities: []config.FileStorageAuthorityConfig{{BlobStore: "disk", DeploymentID: old.DeploymentID, DiskPath: old.DiskPath}},
	}
	return &after
}

func TestRetainedAuthorityReadsAndDeletesItsOwnObjects(t *testing.T) {
	before := diskConfig(t)
	after := rotate(t, before)
	oldNamespaces, err := BlobStoreNamespaces(before)
	if err != nil {
		t.Fatal(err)
	}
	namespaces, err := BlobStoreNamespaces(after)
	if err != nil || len(namespaces) != 2 || namespaces[0] == oldNamespaces[0] || namespaces[1] != oldNamespaces[0] {
		t.Fatalf("namespaces = %v, %v; before %v", namespaces, err, oldNamespaces)
	}

	database := newDatabase(t)
	file := storeBlobFile(t, database, before, "old content")
	// The new store has another object under the same key.
	putBlob(t, after, file.BlobKey, "new content")
	resolver := Resolver{Store: database, Config: after.Files}
	if _, err := resolver.resolveInline(t.Context(), &file); err != nil {
		t.Fatalf("read after the rotation: %v", err)
	}
	if err := ValidateCleanupAuthorities(t.Context(), database, after, nil); err != nil {
		t.Fatal(err)
	}
	tombstone(t, database, file)
	wantResult(t, sweep(t, database, after, newFakeProvider()), CleanupResult{Completed: 1, FilesFinalized: 1})
	for _, test := range []struct {
		cfg  *config.Config
		want error
	}{{before, blob.ErrNotFound}, {after, nil}} {
		blobs, err := ActiveBlobStore(test.cfg.Files)
		if err != nil {
			t.Fatal(err)
		}
		body, _, err := blobs.Get(t.Context(), file.BlobKey)
		if !errors.Is(err, test.want) {
			t.Errorf("object in store %q: %v, want %v", test.cfg.Files.Storage.DeploymentID, err, test.want)
		}
		if err == nil {
			_ = body.Close()
		}
	}
}

func TestMissingAuthorityIsNeverReplacedByAnother(t *testing.T) {
	before := diskConfig(t)
	after := rotate(t, before)
	after.Files.Storage.RetainedAuthorities = nil
	database := newDatabase(t)
	file := storeBlobFile(t, database, before, "content")
	putBlob(t, after, file.BlobKey, "content")
	for _, namespace := range []string{file.BlobNamespace, "", " "} {
		if _, err := BlobStoreForNamespace(after.Files, namespace); !errors.Is(err, ErrBlobAuthorityUnavailable) {
			t.Errorf("BlobStoreForNamespace(%q) error = %v", namespace, err)
		}
	}
	_, err := (Resolver{Store: database, Config: after.Files}).resolveInline(t.Context(), &file)
	wantCode(t, err, http.StatusServiceUnavailable, "file_storage_authority_unavailable")
	if err := ValidateCleanupAuthorities(t.Context(), database, after, nil); err == nil || !strings.Contains(err.Error(), "retained_authorities") {
		t.Fatalf("ValidateCleanupAuthorities() error = %v", err)
	}
}

func TestStartupRejectsAnUnusableAuthority(t *testing.T) {
	cfg := config.Default()
	cfg.Files.Storage = config.FileStorageConfig{
		BlobStore: "s3", DeploymentID: "broken",
		S3: config.FileS3Config{Endpoint: "://invalid", Bucket: "files", AccessKeyID: "key", SecretAccessKey: "secret"},
	}
	err := ValidateCleanupAuthorities(t.Context(), newDatabase(t), &cfg, nil)
	if err == nil || !strings.Contains(err.Error(), "initialize blob storage authority") {
		t.Fatalf("ValidateCleanupAuthorities() error = %v", err)
	}
}

// The namespace is stored with every file. Another encoding would orphan them.
func TestBlobNamespaceEncodingIsStable(t *testing.T) {
	cfg := config.Default()
	cfg.Files.Storage = config.FileStorageConfig{
		BlobStore: "disk", DeploymentID: "files-2026-07", DiskPath: "/var/lib/polaris/files",
	}
	namespaces, err := BlobStoreNamespaces(&cfg)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"fbs_v2_BHPkLl-P-2vjiMeXIsrQnM17-96WifwlvoL3md6jmuA"}; !slices.Equal(namespaces, want) {
		t.Fatalf("blob namespaces = %v, want %v", namespaces, want)
	}
	cfg.Files.Storage = s3Storage()
	if namespaces, err = BlobStoreNamespaces(&cfg); err != nil {
		t.Fatal(err)
	}
	if want := []string{"fbs_v2_eEiaRGmEctblTJD_Pkdxv0zmdcfyzFL8kQZEF8VCuKE"}; !slices.Equal(namespaces, want) {
		t.Fatalf("blob namespaces = %v, want %v", namespaces, want)
	}
}

func s3Storage() config.FileStorageConfig {
	return config.FileStorageConfig{
		BlobStore: "s3", DeploymentID: "files-2026-07",
		S3: config.FileS3Config{
			Endpoint: "s3.example.com", Bucket: "files", Region: "eu-central-1", UseSSL: true, AccessKeyID: "id", SecretAccessKey: "secret",
		},
	}
}

// Objects of one account must never be looked up or deleted in another one.
func TestEveryDetailOfAnAccountCounts(t *testing.T) {
	cfg := config.Default()
	seen := map[string]string{}
	for name, change := range map[string]func(*config.FileStorageConfig){
		"unchanged":          func(*config.FileStorageConfig) {},
		"deployment":         func(s *config.FileStorageConfig) { s.DeploymentID = "files-2026-08" },
		"endpoint":           func(s *config.FileStorageConfig) { s.S3.Endpoint = "s3.example.org" },
		"bucket":             func(s *config.FileStorageConfig) { s.S3.Bucket = "other" },
		"region":             func(s *config.FileStorageConfig) { s.S3.Region = "eu-west-1" },
		"access key":         func(s *config.FileStorageConfig) { s.S3.AccessKeyID = "other" },
		"secret key":         func(s *config.FileStorageConfig) { s.S3.SecretAccessKey = "other" },
		"session token":      func(s *config.FileStorageConfig) { s.S3.SessionToken = "other" },
		"no TLS":             func(s *config.FileStorageConfig) { s.S3.UseSSL = false },
		"CA":                 func(s *config.FileStorageConfig) { s.S3.CAFile = "other" },
		"server name":        func(s *config.FileStorageConfig) { s.S3.ServerName = "other" },
		"client certificate": func(s *config.FileStorageConfig) { s.S3.ClientCertFile = "other" },
		"client key":         func(s *config.FileStorageConfig) { s.S3.ClientKeyFile = "other" },
	} {
		cfg.Files.Storage = s3Storage()
		change(&cfg.Files.Storage)
		namespaces, err := BlobStoreNamespaces(&cfg)
		if err != nil || len(namespaces) != 1 {
			t.Fatalf("%s: namespaces = %v, %v", name, namespaces, err)
		}
		if other, taken := seen[namespaces[0]]; taken {
			t.Errorf("%q and %q have the same namespace", name, other)
		}
		seen[namespaces[0]] = name
	}
}

// While a key is replaced, files that were stored with either one are found, and new
// ones get the active key.
func TestNamespacesDuringAChangeOfTheKey(t *testing.T) {
	namespaces := func(active string, keys ...string) []string {
		cfg := diskConfig(t)
		cfg.Files.Storage.DiskPath = "/var/lib/polaris/files"
		cfg.Files.Lifecycle = config.FileLifecycleConfig{ActiveKeyID: active, Keys: map[string]string{}}
		for _, key := range keys {
			cfg.Files.Lifecycle.Keys[key] = strings.Repeat(key, 8)
		}
		found, err := BlobStoreNamespaces(cfg)
		if err != nil {
			t.Fatal(err)
		}
		return found
	}
	before, after := namespaces("2026", "2026"), namespaces("2027", "2027")
	if got, want := namespaces("2026", "2026", "2027"), slices.Concat(before, after); !slices.Equal(got, want) {
		t.Errorf("before the change: %v, want %v", got, want)
	}
	if got, want := namespaces("2027", "2026", "2027"), slices.Concat(after, before); !slices.Equal(got, want) {
		t.Errorf("after the change: %v, want %v", got, want)
	}
	cfg := diskConfig(t)
	cfg.Files.Lifecycle = config.FileLifecycleConfig{ActiveKeyID: "2027", Keys: map[string]string{"2026": "secret"}}
	if _, err := BlobStoreNamespaces(cfg); err == nil {
		t.Error("files are stored without their active key")
	}
}

func TestAuthoritiesThatCannotBeToldApart(t *testing.T) {
	cfg := diskConfig(t)
	active := cfg.Files.Storage
	cfg.Files.Storage.RetainedAuthorities = []config.FileStorageAuthorityConfig{{BlobStore: "disk", DeploymentID: active.DeploymentID, DiskPath: active.DiskPath}}
	if _, err := BlobStoreNamespaces(cfg); err == nil || !strings.Contains(err.Error(), "collision") {
		t.Errorf("BlobStoreNamespaces() error = %v", err)
	}
	if blobs, err := ActiveBlobStore(config.FilesConfig{}); blobs != nil || err != nil {
		t.Errorf("without a store: %v, %v", blobs, err)
	}
}
