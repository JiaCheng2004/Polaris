package provider

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/modality"
)

// fileHandles names the files that the gateway has stored with providers.
//
// A provider's file ID works only for the account that uploaded the file. The
// gateway therefore records every ID under a name derived from that account, so
// that a rotated credential neither reuses nor deletes files of another account.
// The names are stored in the database. They are keyed hashes, because the
// identity of an account includes its credentials.
type fileHandles struct {
	keys     []fileHandleKey // the active key first
	accounts map[string]*fileAccount
}

type fileHandleKey struct {
	id     string
	secret []byte
}

// fileAccount holds what is needed to reuse and delete the files of a provider.
type fileAccount struct {
	files      modality.FilesAdapter // for new files; nil when the provider takes none
	identities [][]byte              // of the active connection, one for each key
	scopes     []string              // cleanup scopes of the active connection, then of retired ones
	cleaners   map[string]modality.FilesAdapter
}

func newFileHandles(lifecycle config.FileLifecycleConfig) fileHandles {
	var keys []fileHandleKey
	for _, id := range slices.Sorted(maps.Keys(lifecycle.Keys)) {
		if secret := lifecycle.Keys[id]; strings.TrimSpace(id) != "" && strings.TrimSpace(secret) != "" {
			keys = append(keys, fileHandleKey{id: id, secret: []byte(secret)})
		}
	}
	active := strings.TrimSpace(lifecycle.ActiveKeyID)
	if index := slices.IndexFunc(keys, func(key fileHandleKey) bool { return key.id == active }); index > 0 {
		keys[0], keys[index] = keys[index], keys[0]
	}
	return fileHandles{keys: keys, accounts: map[string]*fileAccount{}}
}

// open registers the account behind the active connection of a provider. files
// is nil when that connection cannot be used or does not store files.
func (h fileHandles) open(providerName string, cfg config.ProviderConfig, files modality.FilesAdapter) *fileAccount {
	identity := accountIdentity(providerName, cfg)
	defer clear(identity)
	account := &fileAccount{files: files, cleaners: map[string]modality.FilesAdapter{}}
	for _, key := range h.keys {
		account.identities = append(account.identities, keyedHash(key.secret, identity))
	}
	account.addScopes(h.cleanupScopes(identity), files)
	h.accounts[providerName] = account
	return account
}

// retire lets the files of an earlier connection be deleted, though not reused.
func (h fileHandles) retire(account *fileAccount, providerName string, cfg config.ProviderConfig, files modality.FilesAdapter) {
	identity := accountIdentity(providerName, cfg)
	defer clear(identity)
	account.addScopes(h.cleanupScopes(identity), files)
}

func (a *fileAccount) addScopes(scopes []string, files modality.FilesAdapter) {
	a.scopes = append(a.scopes, scopes...)
	for _, scope := range scopes {
		a.cleaners[scope] = files
	}
}

func (h fileHandles) cleanupScopes(identity []byte) []string {
	const prefix = "fpc_v1"
	scopes := make([]string, 0, len(h.keys))
	for _, key := range h.keys {
		sum := keyedHash(key.secret, []byte(prefix+"\x00"+key.id+"\x00"), identity)
		scopes = append(scopes, prefix+"_"+base64.RawURLEncoding.EncodeToString(sum))
	}
	return scopes
}

// accountIdentity encodes what makes a connection an account of its own. The
// caller must clear the result, which contains credentials. Another encoding
// would orphan every file that is stored with a provider.
func accountIdentity(providerName string, cfg config.ProviderConfig) []byte {
	fields := []string{
		"polaris-provider-identity-v1", providerName, cfg.DeploymentID,
		cfg.APIKey, cfg.AccessKeyID, cfg.AccessKeySecret, cfg.SessionToken,
		cfg.AppID, cfg.SpeechAPIKey, cfg.SpeechAccessToken,
		"", // a credential that is no longer configurable
		cfg.CredentialsFile, cfg.ProjectName, cfg.ProjectID, cfg.Location, cfg.BaseURL,
	}
	filesHost := strings.TrimRight(strings.TrimSpace(cfg.FilesBaseURL), "/")
	if filesHost != "" && filesHost != strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/") {
		fields = append(fields, "files_base_url", cfg.FilesBaseURL)
	}
	// Growing the buffer would leave copies of the credentials in memory.
	return appendFields(make([]byte, 0, 4096), fields...)
}

// appendFields encodes values so that no two sequences encode alike.
func appendFields(encoded []byte, values ...string) []byte {
	for _, value := range values {
		encoded = binary.BigEndian.AppendUint64(encoded, uint64(len(value)))
		encoded = append(encoded, value...)
	}
	return encoded
}

func keyedHash(secret []byte, parts ...[]byte) []byte {
	mac := hmac.New(sha256.New, secret)
	for _, part := range parts {
		_, _ = mac.Write(part)
	}
	return mac.Sum(nil)
}

// FileHandleNamespaces returns the names under which an uploaded file may be
// reused for the given purpose, one for each lifecycle key and the current one
// first. There is always at least one.
func (r *Registry) FileHandleNamespaces(providerName, modelID, operation string, purpose modality.FilePurpose) ([]string, error) {
	account, err := r.fileAccount(providerName)
	if err != nil {
		return nil, err
	}
	if modelID == "" || operation == "" || !purpose.Valid() {
		return nil, errors.New("a file handle needs a model, an operation, and a valid purpose")
	}
	if len(r.fileHandles.keys) == 0 {
		return nil, errors.New("files.lifecycle has no keys to name file handles with")
	}
	use := "\x00" + strings.Join([]string{"polaris-file-handle-v1", providerName, modelID, operation, string(purpose)}, "\x00")
	namespaces := make([]string, 0, len(r.fileHandles.keys))
	for index, key := range r.fileHandles.keys {
		sum := keyedHash(key.secret, account.identities[index], []byte("\x00"+key.id+use))
		namespaces = append(namespaces, "fph_v1_"+base64.RawURLEncoding.EncodeToString(sum))
	}
	return namespaces, nil
}

// FileCleanupScopes returns the accounts of the provider whose files the gateway
// can delete, the current one first.
func (r *Registry) FileCleanupScopes(providerName string) ([]string, error) {
	account, err := r.fileAccount(providerName)
	if err != nil {
		return nil, err
	}
	return slices.Clone(account.scopes), nil
}

// FormerFileScopes returns the accounts of earlier connections, in which files are
// only deleted, by provider.
func (r *Registry) FormerFileScopes() map[string][]string {
	former := map[string][]string{}
	for providerName, account := range r.fileHandles.accounts {
		if scopes := account.scopes[len(account.identities):]; len(scopes) > 0 {
			former[providerName] = slices.Clone(scopes)
		}
	}
	return former
}

// GetFilesAdapter returns the adapter that stores files with the provider.
func (r *Registry) GetFilesAdapter(providerName string) (modality.FilesAdapter, error) {
	account, err := r.fileAccount(providerName)
	if err != nil {
		return nil, err
	}
	return adapterFor(providerName, account.files)
}

// GetFileCleanupAdapter returns the adapter that deletes files of one account.
func (r *Registry) GetFileCleanupAdapter(providerName, cleanupScope string) (modality.FilesAdapter, error) {
	account, err := r.fileAccount(providerName)
	if err != nil {
		return nil, err
	}
	return adapterFor(providerName+" cleanup scope", account.cleaners[cleanupScope])
}

func (r *Registry) fileAccount(providerName string) (*fileAccount, error) {
	account, ok := r.fileHandles.accounts[providerName]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrAdapterMissing, providerName)
	}
	return account, nil
}
