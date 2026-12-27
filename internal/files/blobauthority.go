package files

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/store/blob"
)

const blobNamespaceDomain = "polaris-blob-store-v2\x00"

// ErrBlobAuthorityUnavailable means no active or retained connection owns the
// requested persisted namespace.
var ErrBlobAuthorityUnavailable = errors.New("blob storage authority is unavailable")

type blobAuthorityBinding struct {
	namespace string
	authority config.FileStorageAuthorityConfig
}

// BlobStoreNamespaces returns every namespace the process can read and
// delete. When an upload authority is configured, its active-key namespace is
// first; retained authorities never become upload targets.
func BlobStoreNamespaces(cfg *config.Config) ([]string, error) {
	if cfg == nil {
		return nil, errors.New("blob namespace config is required")
	}
	bindings, err := blobAuthorityBindings(cfg.Files)
	if err != nil {
		return nil, err
	}
	namespaces := make([]string, len(bindings))
	for index := range bindings {
		namespaces[index] = bindings[index].namespace
	}
	return namespaces, nil
}

// ActiveBlobStore resolves only the configured upload authority.
func ActiveBlobStore(cfg config.FilesConfig) (blob.BlobStore, error) {
	authority := activeBlobAuthority(cfg.Storage)
	if disabledBlobAuthority(authority) {
		return nil, nil
	}
	return openBlobStore(authority)
}

// BlobStoreForNamespace resolves a persisted namespace to its exact active or
// retained authority. It deliberately has no active-store fallback: doing so
// could read or delete an object in the wrong account after credential or
// endpoint rotation.
func BlobStoreForNamespace(cfg config.FilesConfig, namespace string) (blob.BlobStore, error) {
	bindings, err := blobAuthorityBindings(cfg)
	if err != nil {
		return nil, err
	}
	for index := range bindings {
		if hmac.Equal([]byte(bindings[index].namespace), []byte(namespace)) {
			return openBlobStore(bindings[index].authority)
		}
	}
	return nil, ErrBlobAuthorityUnavailable
}

func validateBlobAuthorities(cfg config.FilesConfig) error {
	for _, authority := range fileStorageAuthorities(cfg.Storage) {
		if _, err := openBlobStore(authority); err != nil {
			return fmt.Errorf("initialize blob storage authority %q: %w", authority.DeploymentID, err)
		}
	}
	return nil
}

func blobAuthorityBindings(cfg config.FilesConfig) ([]blobAuthorityBinding, error) {
	authorities := fileStorageAuthorities(cfg.Storage)
	if len(authorities) == 0 {
		return nil, errors.New("blob storage authority is unavailable")
	}
	keyIDs, err := orderedLifecycleKeyIDs(cfg.Lifecycle)
	if err != nil {
		return nil, err
	}
	bindings := make([]blobAuthorityBinding, 0, len(authorities)*len(keyIDs))
	seen := make(map[string]struct{}, cap(bindings))
	for _, authority := range authorities {
		identity, err := blobAuthorityIdentity(authority)
		if err != nil {
			return nil, err
		}
		for _, keyID := range keyIDs {
			mac := hmac.New(sha256.New, []byte(cfg.Lifecycle.Keys[keyID]))
			_, _ = mac.Write([]byte(blobNamespaceDomain))
			_, _ = mac.Write([]byte(keyID))
			_, _ = mac.Write([]byte{0})
			_, _ = mac.Write(identity)
			namespace := "fbs_v2_" + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
			if _, duplicate := seen[namespace]; duplicate {
				clear(identity)
				return nil, fmt.Errorf("blob namespace collision for deployment %q", authority.DeploymentID)
			}
			seen[namespace] = struct{}{}
			bindings = append(bindings, blobAuthorityBinding{namespace: namespace, authority: authority})
		}
		clear(identity)
	}
	return bindings, nil
}

func fileStorageAuthorities(storage config.FileStorageConfig) []config.FileStorageAuthorityConfig {
	authorities := make([]config.FileStorageAuthorityConfig, 0, len(storage.RetainedAuthorities)+1)
	active := activeBlobAuthority(storage)
	if !disabledBlobAuthority(active) {
		authorities = append(authorities, active)
	}
	for _, authority := range storage.RetainedAuthorities {
		if !disabledBlobAuthority(authority) {
			authorities = append(authorities, authority)
		}
	}
	return authorities
}

func activeBlobAuthority(storage config.FileStorageConfig) config.FileStorageAuthorityConfig {
	return config.FileStorageAuthorityConfig{
		BlobStore: storage.BlobStore, DeploymentID: storage.DeploymentID,
		DiskPath: storage.DiskPath, S3: storage.S3,
	}
}

func storeKind(authority config.FileStorageAuthorityConfig) string {
	return strings.ToLower(strings.TrimSpace(authority.BlobStore))
}

func disabledBlobAuthority(authority config.FileStorageAuthorityConfig) bool {
	return storeKind(authority) == "" || storeKind(authority) == "none"
}

func orderedLifecycleKeyIDs(lifecycle config.FileLifecycleConfig) ([]string, error) {
	ids := make([]string, 0, len(lifecycle.Keys))
	for id, secret := range lifecycle.Keys {
		if strings.TrimSpace(id) != "" && strings.TrimSpace(secret) != "" {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	active := strings.TrimSpace(lifecycle.ActiveKeyID)
	if index := slices.Index(ids, active); index > 0 {
		ids[0], ids[index] = ids[index], ids[0]
	}
	if len(ids) == 0 || ids[0] != active {
		return nil, errors.New("blob namespace active lifecycle key is unavailable")
	}
	return ids, nil
}

func blobAuthorityIdentity(authority config.FileStorageAuthorityConfig) ([]byte, error) {
	storeType := storeKind(authority)
	values := []string{"polaris-blob-authority-identity-v2", storeType, authority.DeploymentID}
	switch storeType {
	case "disk":
		values = append(values, authority.DiskPath)
	case "s3":
		values = append(values,
			authority.S3.Endpoint, authority.S3.Bucket, authority.S3.Region,
			authority.S3.AccessKeyID, authority.S3.SecretAccessKey,
			authority.S3.SessionToken, fmt.Sprintf("%t", authority.S3.UseSSL),
			authority.S3.CAFile, authority.S3.ServerName,
			authority.S3.ClientCertFile, authority.S3.ClientKeyFile,
		)
	default:
		return nil, fmt.Errorf("invalid file blob store %q", authority.BlobStore)
	}
	identity := make([]byte, 0, 512)
	for _, value := range values {
		identity = binary.BigEndian.AppendUint64(identity, uint64(len(value)))
		identity = append(identity, value...)
	}
	return identity, nil
}
