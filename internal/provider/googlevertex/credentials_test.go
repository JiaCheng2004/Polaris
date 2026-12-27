package googlevertex

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/execution"
	"github.com/JiaCheng2004/Polaris/internal/execution/executiontest"
	"golang.org/x/oauth2"
)

func TestCredentialsFileIsReadOnce(t *testing.T) {
	for name, content := range map[string][]byte{
		"service account":  serviceAccount(t),
		"external account": externalAccount(t),
	} {
		t.Run(name, func(t *testing.T) {
			path := writeFile(t, content)
			client, err := NewClient(config.ProviderConfig{ProjectID: "project", Location: "us-central1", CredentialsFile: path})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(`{"type":"unsupported"}`), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := client.credentials.source(t.Context(), cloudPlatformScope); err != nil {
				t.Fatalf("replacing the file changed the credentials: %v", err)
			}
			if fingerprint, explicit := client.CredentialFingerprint(); !explicit || fingerprint != sha256.Sum256(content) {
				t.Fatalf("CredentialFingerprint() = %x, %v", fingerprint, explicit)
			}
		})
	}
}

func TestAmbientCredentialsHaveNoFingerprint(t *testing.T) {
	client, err := NewClient(config.ProviderConfig{ProjectID: "project", Location: "us-central1"})
	if err != nil {
		t.Fatal(err)
	}
	if fingerprint, explicit := client.CredentialFingerprint(); explicit {
		t.Fatalf("CredentialFingerprint() = %x", fingerprint)
	}
}

func TestInvalidCredentialsFilesAreRefused(t *testing.T) {
	const secret = "secret-marker"
	without := func(content []byte, member string, replacement any) []byte {
		var file map[string]any
		if err := json.Unmarshal(content, &file); err != nil {
			t.Fatal(err)
		}
		file[member] = replacement
		changed, _ := json.Marshal(file)
		return changed
	}
	service, external := serviceAccount(t), externalAccount(t)
	for name, content := range map[string][]byte{
		"not JSON":                    []byte(secret),
		"other type":                  []byte(`{"type":"authorized_user","refresh_token":"` + secret + `"}`),
		"unusable key":                without(service, "private_key", secret),
		"key that is not a key":       without(service, "private_key", string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte(secret)}))),
		"no account":                  without(service, "client_email", ""),
		"plaintext token URL":         without(service, "token_uri", "http://oauth2.googleapis.com/token"),
		"token URL with a user":       without(service, "token_uri", "https://"+secret+"@oauth2.googleapis.com/token"),
		"no audience":                 without(external, "audience", ""),
		"no source":                   without(external, "credential_source", nil),
		"plaintext exchange URL":      without(external, "token_url", "http://sts.googleapis.com/v1/token"),
		"source the library rejects":  without(external, "credential_source", map[string]any{"file": 5}),
		"larger than any credentials": []byte(`{"type":"` + strings.Repeat("a", maxCredentialsFileBytes) + `"}`),
	} {
		t.Run(name, func(t *testing.T) {
			path := writeFile(t, content)
			_, err := NewClient(config.ProviderConfig{CredentialsFile: path})
			if !errors.Is(err, errCredentialsFileInvalid) {
				t.Fatalf("NewClient() error = %v", err)
			}
			if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), path) {
				t.Fatalf("the error reveals the path or the content: %v", err)
			}
		})
	}
	if _, err := NewClient(config.ProviderConfig{CredentialsFile: t.TempDir()}); !errors.Is(err, errCredentialsFileInvalid) {
		t.Fatalf("directory: error = %v", err)
	}
	missing := filepath.Join(t.TempDir(), secret)
	if _, err := NewClient(config.ProviderConfig{CredentialsFile: missing}); !errors.Is(err, errCredentialsFileUnavailable) || strings.Contains(err.Error(), secret) {
		t.Fatalf("missing file: error = %v", err)
	}
}

func TestRequestsShareAToken(t *testing.T) {
	issued := 0
	shared := issuing(func() (*oauth2.Token, error) {
		issued++
		return &oauth2.Token{AccessToken: "token", Expiry: time.Now().Add(time.Hour)}, nil
	})
	var requests sync.WaitGroup
	for range 20 {
		requests.Go(func() {
			if header, err := authorize(t.Context(), shared); err != nil || header != "Bearer token" {
				t.Errorf("authorize() = %q, %v", header, err)
			}
		})
	}
	requests.Wait()
	if issued != 1 {
		t.Fatalf("%d tokens were issued", issued)
	}
}

func TestExpiringTokenIsReplaced(t *testing.T) {
	names := []string{"first", "second"}
	replaced := issuing(func() (*oauth2.Token, error) {
		token := &oauth2.Token{AccessToken: names[0], Expiry: time.Now().Add(minTokenLifetime - time.Second)}
		names = names[1:]
		return token, nil
	})
	for _, want := range []string{"Bearer first", "Bearer second"} {
		if header, err := authorize(t.Context(), replaced); err != nil || header != want {
			t.Fatalf("authorize() = %q, %v, want %q", header, err, want)
		}
	}
}

func TestWaitingForATokenEndsWithTheRequest(t *testing.T) {
	busy := issuing(func() (*oauth2.Token, error) { return nil, errors.New("not reached") })
	busy.lock <- struct{}{}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := authorize(ctx, busy); !errors.Is(err, context.Canceled) && apierror.From(err).Class() != apierror.ClassTransient {
		t.Fatalf("authorize() error = %v", err)
	}
}

func TestTokenFailures(t *testing.T) {
	answered := func(status int) error {
		return &oauth2.RetrieveError{Response: &http.Response{StatusCode: status}, ErrorCode: "invalid_grant", Body: []byte("secret")}
	}
	for name, test := range map[string]struct {
		token    *oauth2.Token
		err      error
		code     string
		class    apierror.Class
		upstream string
	}{
		"refused":              {err: answered(http.StatusBadRequest), code: "provider_auth_failed", class: apierror.ClassAccount, upstream: "status=400 code=invalid_grant"},
		"unexplained":          {err: errors.New("oauth2/google: status code 400: secret"), code: "provider_auth_failed", class: apierror.ClassAccount},
		"overloaded":           {err: answered(http.StatusTooManyRequests), code: "invalid_grant", class: apierror.ClassTransient},
		"service failure":      {err: answered(http.StatusServiceUnavailable), code: "provider_server_error", class: apierror.ClassTransient},
		"unreachable":          {err: &url.Error{Op: "Post", URL: "https://secret", Err: errors.New("no such host")}, code: "provider_transport_error", class: apierror.ClassTransient},
		"token without value":  {token: &oauth2.Token{}, code: "provider_auth_failed", class: apierror.ClassAccount},
		"token of blank value": {token: &oauth2.Token{AccessToken: " "}, code: "provider_auth_failed", class: apierror.ClassAccount},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, gate := executiontest.Record(execution.WithModel(t.Context(), "google-vertex/veo"))
			_, err := authorize(ctx, issuing(func() (*oauth2.Token, error) { return test.token, test.err }))
			got := apierror.From(err)
			if got.Code != test.code || got.Class() != test.class || !strings.Contains(got.Upstream, test.upstream) {
				t.Fatalf("error = %+v, class %v", got, got.Class())
			}
			if strings.Contains(got.Message+got.Upstream, "secret") {
				t.Fatalf("the error reveals what the token service said: %+v", got)
			}
			// All models share the token.
			if outcome := gate.Only(t); outcome.Err == nil || !outcome.Unreachable || outcome.Local || gate.Events()[0] != "admit google-vertex " {
				t.Fatalf("outcome = %+v after %q", outcome, gate.Events())
			}
		})
	}
	t.Run("no credentials", func(t *testing.T) {
		none := newCredentials(func(context.Context, ...string) (oauth2.TokenSource, error) {
			return nil, errors.New("could not find default credentials")
		})
		if _, err := authorize(t.Context(), none); apierror.From(err).Code != "provider_auth_failed" {
			t.Fatalf("authorize() error = %v", err)
		}
	})
}

type tokenFunc func() (*oauth2.Token, error)

func (f tokenFunc) Token() (*oauth2.Token, error) { return f() }

func issuing(issue tokenFunc) *credentials {
	return newCredentials(func(context.Context, ...string) (oauth2.TokenSource, error) { return issue, nil })
}

func authorize(ctx context.Context, source *credentials) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://aiplatform.googleapis.com", nil)
	if err != nil {
		return "", err
	}
	err = source.authorize(req)
	return req.Header.Get("Authorization"), err
}

func writeFile(t *testing.T, content []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "credentials.json")
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func externalAccount(t *testing.T) []byte {
	t.Helper()
	content, err := json.Marshal(map[string]any{
		"type":               "external_account",
		"audience":           "//iam.googleapis.com/projects/123456789/locations/global/workloadIdentityPools/pool/providers/provider",
		"subject_token_type": "urn:ietf:params:oauth:token-type:jwt",
		"token_url":          "https://sts.googleapis.com/v1/token",
		"credential_source":  map[string]string{"file": writeFile(t, []byte("subject token"))},
	})
	if err != nil {
		t.Fatal(err)
	}
	return content
}

func serviceAccount(t *testing.T) []byte {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	content, err := json.Marshal(map[string]string{
		"type":         "service_account",
		"project_id":   "project",
		"private_key":  string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: encoded})),
		"client_email": "gateway@example.iam.gserviceaccount.com",
		"token_uri":    "https://oauth2.googleapis.com/token",
	})
	if err != nil {
		t.Fatal(err)
	}
	return content
}
