package files

import (
	"crypto/sha256"
	"sync"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/store/blob"
)

// blobClients keeps one client for each storage connection. Connections change
// only with a restart, so the map stays small.
var blobClients = struct {
	sync.Mutex
	byConnection map[[sha256.Size]byte]blob.BlobStore
}{byConnection: map[[sha256.Size]byte]blob.BlobStore{}}

func openBlobStore(authority config.FileStorageAuthorityConfig) (blob.BlobStore, error) {
	identity, err := blobAuthorityIdentity(authority)
	if err != nil {
		return nil, err
	}
	// The identity contains credentials, so only its digest is kept.
	connection := sha256.Sum256(identity)
	clear(identity)

	blobClients.Lock()
	defer blobClients.Unlock()
	if client := blobClients.byConnection[connection]; client != nil {
		return client, nil
	}
	client, err := newBlobStore(authority)
	if err != nil {
		return nil, err
	}
	blobClients.byConnection[connection] = client
	return client, nil
}

func newBlobStore(authority config.FileStorageAuthorityConfig) (blob.BlobStore, error) {
	if storeKind(authority) == "disk" {
		return blob.NewDiskStore(authority.DiskPath)
	}
	return blob.NewS3Store(blob.S3Options{
		Endpoint:        authority.S3.Endpoint,
		Bucket:          authority.S3.Bucket,
		Region:          authority.S3.Region,
		AccessKeyID:     authority.S3.AccessKeyID,
		SecretAccessKey: authority.S3.SecretAccessKey,
		SessionToken:    authority.S3.SessionToken,
		UseSSL:          authority.S3.UseSSL,
		TLS: blob.TLSOptions{
			CAFile:     authority.S3.CAFile,
			ServerName: authority.S3.ServerName,
			CertFile:   authority.S3.ClientCertFile,
			KeyFile:    authority.S3.ClientKeyFile,
		},
	})
}
