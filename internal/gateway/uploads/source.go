package uploads

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/gateway/endpoint"
	"github.com/JiaCheng2004/Polaris/internal/jsonstrict"
	"github.com/JiaCheng2004/Polaris/internal/transport"
	"github.com/gin-gonic/gin"
)

const maxMetadataBytes = 64 << 10

// downloader fetches the URLs that callers name.
type downloader interface {
	Get(ctx context.Context, url string) (*http.Response, error)
	CloseIdleConnections()
}

func safeDownloads(cfg *config.Config) downloader {
	return transport.NewSSRFClient(cfg.Files.SSRF, cfg.Server.ReadTimeout, nil)
}

// source is a file that a caller sends or names, and what the caller says about it.
type source struct {
	url       string   // of a file that has to be fetched
	content   *content // nil until a file is fetched
	name      string
	mediaType string
	served    string // media type that the server of a URL names, which can be wrong
	purpose   string
	expiresAt string
	metadata  map[string]string
}

// receive reads the request for an upload. The caller of receive closes the content.
func receive(c *gin.Context, cfg *config.Config, limits limits) (*source, error) {
	var received *source
	var err error
	// What is meant to be a form but is not one must not be taken for JSON.
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(c.GetHeader("Content-Type"))), "multipart/") {
		received, err = readForm(c, limits)
	} else {
		received, err = readReference(c, cfg)
	}
	if err != nil {
		return nil, err
	}
	if err := checkMetadata(received.metadata); err != nil {
		received.content.Close()
		return nil, err
	}
	return received, nil
}

func readForm(c *gin.Context, limits limits) (*source, error) {
	received := &source{}
	values, err := endpoint.ReadForm(c, []string{"filename", "mime_type", "purpose", "metadata", "expires_at"}, map[string]func(*multipart.Part) error{
		"file": func(part *multipart.Part) (err error) {
			received.name, received.mediaType = part.FileName(), part.Header.Get("Content-Type")
			received.content, err = stage(part, "file", limits)
			return err
		},
	})
	if err == nil && received.content == nil {
		err = apierror.InvalidRequest("missing_file", "file", "Multipart upload must include a file field named 'file'.")
	}
	if raw := strings.TrimSpace(values["metadata"]); err == nil && raw != "" && jsonstrict.Unmarshal([]byte(raw), &received.metadata) != nil {
		err = invalidMetadata()
	}
	if err != nil {
		received.content.Close()
		return nil, err
	}
	received.name = cmp.Or(strings.TrimSpace(values["filename"]), received.name)
	received.mediaType = cmp.Or(strings.TrimSpace(values["mime_type"]), received.mediaType)
	received.purpose, received.expiresAt = values["purpose"], values["expires_at"]
	return received, nil
}

func readReference(c *gin.Context, cfg *config.Config) (*source, error) {
	if !cfg.Files.Ingestion.AllowURL {
		return nil, apierror.NewError(http.StatusForbidden, "permission_error", "url_ingestion_disabled", "url", "URL file ingestion is disabled by the operator.")
	}
	var request struct {
		URL       string            `json:"url"`
		Filename  string            `json:"filename"`
		MimeType  string            `json:"mime_type"`
		Purpose   string            `json:"purpose"`
		Metadata  map[string]string `json:"metadata"`
		ExpiresAt string            `json:"expires_at"`
	}
	if err := endpoint.DecodeJSON(c, &request); err != nil {
		return nil, err
	}
	if strings.TrimSpace(request.URL) == "" {
		return nil, apierror.InvalidRequest("invalid_url", "url", "Field 'url' is required.")
	}
	return &source{
		url: request.URL, name: request.Filename, mediaType: request.MimeType,
		purpose: request.Purpose, metadata: request.Metadata, expiresAt: request.ExpiresAt,
	}, nil
}

// fetch downloads the content of a file. Its URL can contain a credential, so it is
// neither stored nor logged nor shown again.
func (h *Handler) fetch(ctx context.Context, cfg *config.Config, from *source, limits limits) error {
	client := h.downloads(cfg)
	defer client.CloseIdleConnections()
	response, err := client.Get(ctx, from.url)
	if err != nil {
		return fetchError(ctx, err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode/100 != 2 {
		return apierror.InvalidRequest("invalid_url", "url", "URL did not return a successful response.")
	}
	from.served = response.Header.Get("Content-Type")
	if from.content, err = stage(response.Body, "url", limits); err != nil {
		return fetchError(ctx, err)
	}
	return nil
}

// hash identifies an upload. It covers everything that the caller sends. What a URL
// leads to can change, and the URL may be good for a short time only, so the content
// of such a file does not count.
func (from *source) hash() string {
	input := struct {
		URL       string            `json:"url"`
		SHA256    string            `json:"sha256"`
		Name      string            `json:"name"`
		MediaType string            `json:"media_type"`
		Purpose   string            `json:"purpose"`
		ExpiresAt string            `json:"expires_at"`
		Metadata  map[string]string `json:"metadata"`
	}{URL: from.url, Name: from.name, MediaType: from.mediaType, Purpose: from.purpose, ExpiresAt: from.expiresAt, Metadata: from.metadata}
	if from.content != nil {
		input.SHA256 = from.content.sha256
	}
	document, _ := json.Marshal(input)
	digest := sha256.Sum256(document)
	return hex.EncodeToString(digest[:])
}

func fetchError(ctx context.Context, err error) error {
	if errors.Is(ctx.Err(), context.Canceled) {
		return apierror.Disconnected(ctx.Err())
	}
	if transport.IsUnsafeURL(err) {
		return apierror.NewError(http.StatusUnprocessableEntity, "invalid_request_error", "ssrf_blocked", "url", "URL failed SSRF validation.")
	}
	failed := apierror.InvalidRequest("invalid_url", "url", "URL could not be downloaded.")
	if request, ok := errors.AsType[*url.Error](err); ok {
		err = request.Err // without the URL
	}
	failed.Upstream = err.Error()
	return endpoint.Canonical(err, failed)
}

func checkMetadata(metadata map[string]string) error {
	size := 0
	for key, value := range metadata {
		size += len(key) + len(value)
		if strings.ContainsRune(key+value, 0) { // which PostgreSQL cannot store
			return invalidMetadata()
		}
	}
	if size > maxMetadataBytes {
		return apierror.InvalidRequest("invalid_metadata", "metadata", "Metadata must not exceed 64 KiB.")
	}
	return nil
}

func invalidMetadata() error {
	return apierror.InvalidRequest("invalid_metadata", "metadata", "Metadata must be a JSON object with string values.")
}
