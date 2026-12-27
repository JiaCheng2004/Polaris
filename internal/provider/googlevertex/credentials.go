package googlevertex

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/execution"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
)

const (
	cloudPlatformScope = "https://www.googleapis.com/auth/cloud-platform"
	credentialsName    = providerName + " credentials"

	maxCredentialsFileBytes = 1 << 20
	// A token that is about to expire might not outlast the request.
	minTokenLifetime = 30 * time.Second
)

// These errors reach logs, so they reveal neither the path nor the content.
var (
	errCredentialsFileUnavailable = errors.New("google vertex credentials file is unavailable")
	errCredentialsFileInvalid     = errors.New("google vertex credentials file is invalid")
)

type tokenSourceFunc func(ctx context.Context, scopes ...string) (oauth2.TokenSource, error)

// credentials obtains access tokens. Requests share a token until it expires.
type credentials struct {
	source      tokenSourceFunc
	fingerprint [sha256.Size]byte // zero for ambient credentials
	lock        chan struct{}     // guards token; a request can give up waiting for a channel
	token       *oauth2.Token
}

func newCredentials(source tokenSourceFunc) *credentials {
	return &credentials{source: source, lock: make(chan struct{}, 1)}
}

func loadCredentials(path string) (*credentials, error) {
	if path == "" {
		return newCredentials(google.DefaultTokenSource), nil
	}
	content, err := readCredentialsFile(path)
	if err != nil {
		return nil, err
	}
	kind, valid := credentialsKind(content)
	if !valid {
		return nil, errCredentialsFileInvalid
	}
	// The file is read only once. Replacing it must not change the account
	// behind a connection to which jobs are already bound.
	loaded := newCredentials(func(ctx context.Context, scopes ...string) (oauth2.TokenSource, error) {
		parsed, err := google.CredentialsFromJSONWithTypeAndParams(ctx, content, kind, google.CredentialsParams{Scopes: scopes})
		if err != nil {
			return nil, errCredentialsFileInvalid
		}
		return parsed.TokenSource, nil
	})
	loaded.fingerprint = sha256.Sum256(content)
	if _, err := loaded.source(context.Background(), cloudPlatformScope); err != nil {
		return nil, err
	}
	return loaded, nil
}

func readCredentialsFile(path string) ([]byte, error) {
	file, err := os.Open(path) //nolint:gosec // the operator names the file
	if err != nil {
		return nil, errCredentialsFileUnavailable
	}
	defer func() { _ = file.Close() }()
	if info, err := file.Stat(); err != nil || !info.Mode().IsRegular() {
		return nil, errCredentialsFileInvalid
	}
	content, err := io.ReadAll(io.LimitReader(file, maxCredentialsFileBytes+1))
	if err != nil || len(content) > maxCredentialsFileBytes {
		return nil, errCredentialsFileInvalid
	}
	return content, nil
}

// credentialsKind accepts service accounts and workload identity federation. It
// checks what the Google library would only find out with the first request.
func credentialsKind(content []byte) (google.CredentialsType, bool) {
	var file struct {
		Type string `json:"type"`

		ClientEmail string `json:"client_email"`
		PrivateKey  string `json:"private_key"`
		TokenURI    string `json:"token_uri"`

		Audience         string         `json:"audience"`
		SubjectTokenType string         `json:"subject_token_type"`
		TokenURL         string         `json:"token_url"`
		CredentialSource map[string]any `json:"credential_source"`
	}
	if json.Unmarshal(content, &file) != nil {
		return "", false
	}
	switch kind := google.CredentialsType(file.Type); kind {
	case google.ServiceAccount:
		return kind, file.ClientEmail != "" && isPrivateKey(file.PrivateKey) && isHTTPS(file.TokenURI)
	case google.ExternalAccount:
		return kind, file.Audience != "" && file.SubjectTokenType != "" && isHTTPS(file.TokenURL) && len(file.CredentialSource) > 0
	}
	return "", false
}

func isPrivateKey(encoded string) bool {
	block, _ := pem.Decode([]byte(encoded))
	if block == nil {
		return false
	}
	if _, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
		return true
	}
	_, err := x509.ParsePKCS1PrivateKey(block.Bytes)
	return err == nil
}

func isHTTPS(rawURL string) bool {
	parsed, err := url.Parse(rawURL)
	return err == nil && parsed.Scheme == "https" && parsed.Host != "" && parsed.User == nil && parsed.Fragment == ""
}

func (c *credentials) authorize(req *http.Request) error {
	ctx := req.Context()
	select {
	case c.lock <- struct{}{}:
		defer func() { <-c.lock }()
	case <-ctx.Done():
		return apierror.ProviderTransportError(ctx.Err(), credentialsName)
	}
	if !c.token.Valid() || !c.token.Expiry.IsZero() && time.Until(c.token.Expiry) < minTokenLifetime {
		token, err := c.exchange(ctx)
		if err != nil {
			return err
		}
		c.token = token
	}
	c.token.SetAuthHeader(req)
	return nil
}

// exchange obtains a new token. That takes a request of its own, which counts
// against the limits of the gateway request that needs the token.
func (c *credentials) exchange(ctx context.Context) (*oauth2.Token, error) {
	attempt, err := execution.Begin(execution.WithModel(ctx, ""), providerSlug)
	if err != nil {
		return nil, apierror.ProviderTransportError(err, credentialsName)
	}
	defer attempt.Finish()
	token, err := c.requestToken(ctx)
	if err != nil {
		// Without a token no model can be reached, whatever the reason.
		attempt.FailUnreachable(err)
		return nil, err
	}
	attempt.Responded(http.StatusOK)
	return token, nil
}

func (c *credentials) requestToken(ctx context.Context) (*oauth2.Token, error) {
	source, err := c.source(ctx, cloudPlatformScope)
	if err != nil {
		return nil, rejected(ctx, err, "Google Vertex credentials are not available.")
	}
	token, err := source.Token()
	if err != nil {
		return nil, rejected(ctx, err, "Google did not issue an access token for the gateway.")
	}
	if !token.Valid() || strings.TrimSpace(token.AccessToken) == "" {
		return nil, apierror.ProviderAuthError(providerName, "Google issued an invalid access token.")
	}
	return token, nil
}

// rejected tells a refusal, which the operator has to resolve, from a token
// service that could not be reached or failed.
func rejected(ctx context.Context, err error, message string) error {
	var interrupted net.Error
	if ctx.Err() != nil || errors.As(err, &interrupted) {
		return apierror.ProviderTransportError(err, credentialsName)
	}
	refusal := apierror.ProviderAuthError(providerName, message)
	var answer *oauth2.RetrieveError
	if errors.As(err, &answer) && answer.Response != nil {
		status := answer.Response.StatusCode
		if status == http.StatusTooManyRequests || status >= http.StatusInternalServerError {
			return apierror.ProviderAPIError(credentialsName, status, apierror.ProviderErrorDetails{Type: answer.ErrorCode})
		}
		refusal.Upstream = fmt.Sprintf("status=%d code=%s", status, answer.ErrorCode)
	}
	return refusal
}
