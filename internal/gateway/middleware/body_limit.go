package middleware

import (
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/gateway/httputil"
	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/gin-gonic/gin"
)

const (
	maxJSONRequestBytes          int64 = 8 << 20
	maxControlPlaneRequestBytes  int64 = 64 << 10
	maxBufferedMediaRequestBytes int64 = 64 << 20
)

// BodyLimit limits the size of a request body and how long the caller may pause
// while sending it. It belongs behind ExecutionScope, whose deadline ends the body,
// too.
func BodyLimit(runtime *gwruntime.Holder) gin.HandlerFunc {
	return httputil.Handle(func(c *gin.Context) error {
		if encoding := strings.TrimSpace(c.GetHeader("Content-Encoding")); encoding != "" && !strings.EqualFold(encoding, "identity") {
			return apierror.NewError(http.StatusUnsupportedMediaType, "invalid_request_error", "unsupported_content_encoding", "Content-Encoding",
				"Compressed request bodies are not supported; send an identity-encoded body.")
		}
		cfg := RuntimeSnapshot(c, runtime).Config
		limit, err := bodyLimit(c.Request, cfg)
		if err != nil {
			return err
		}
		if c.Request.ContentLength > limit {
			return apierror.RequestBodyTooLargeError(limit)
		}
		if c.Request.Body != http.NoBody {
			c.Request.Body = &requestBody{
				ReadCloser: http.MaxBytesReader(c.Writer, c.Request.Body, limit),
				ctx:        c.Request.Context(),
				control:    http.NewResponseController(c.Writer),
				pause:      cfg.Server.ReadTimeout,
			}
		}
		c.Next()
		return nil
	})
}

// requestBody is a request body that may take long to arrive as long as it does
// arrive. The read timeout of http.Server counts from the arrival of the request
// instead, so it would refuse large files that come over a slow connection. Errors
// are canonical unless the body itself is malformed.
type requestBody struct {
	io.ReadCloser
	ctx     context.Context
	control *http.ResponseController
	pause   time.Duration
	err     error // that ended the body
}

func (b *requestBody) Read(p []byte) (int, error) {
	// From the end of the body on, the server reads to notice that the caller hangs
	// up. A deadline that is set then would look like that.
	if b.err != nil {
		return 0, b.err
	}
	deadline := time.Now().Add(b.pause)
	if end, ok := b.ctx.Deadline(); ok && end.Before(deadline) {
		deadline = end
	}
	_ = b.control.SetReadDeadline(deadline)
	n, err := b.ReadCloser.Read(p)
	b.err = b.explain(err)
	return n, b.err
}

func (b *requestBody) explain(err error) error {
	var tooLarge *http.MaxBytesError
	switch {
	case err == nil || errors.Is(err, io.EOF):
		return err
	case errors.As(err, &tooLarge):
		return apierror.RequestBodyTooLargeError(tooLarge.Limit)
	case errors.Is(err, os.ErrDeadlineExceeded):
		return apierror.NewError(http.StatusRequestTimeout, "invalid_request_error", "request_body_timeout", "", "The request body did not arrive in time.")
	case errors.Is(b.ctx.Err(), context.Canceled):
		return apierror.Disconnected(err)
	default:
		return err
	}
}

// bodyLimit returns how large the body of a request may be.
func bodyLimit(request *http.Request, cfg *config.Config) (limit int64, err error) {
	path := request.URL.Path
	switch {
	case changesControlPlane(request):
		limit = maxControlPlaneRequestBytes
	case path == "/v1/files" && request.Method == http.MethodPost:
		limit, err = uploadLimit(request.Header.Get("Content-Type"), cfg)
	case path == "/v1/images/edits", path == "/v1/audio/transcriptions":
		limit = maxBufferedMediaRequestBytes
	default:
		limit = maxJSONRequestBytes
	}
	return min(limit, cfg.Server.MaxBodyBytes), err
}

// uploadLimit distinguishes a file from a request that only names the address of one.
func uploadLimit(contentType string, cfg *config.Config) (int64, error) {
	kind, parameters, err := mime.ParseMediaType(contentType)
	switch {
	case err == nil && kind == "multipart/form-data":
		if strings.TrimSpace(parameters["boundary"]) == "" {
			return 0, apierror.InvalidRequest("invalid_multipart", "Content-Type", "Multipart Content-Type requires a boundary.")
		}
		return config.EffectiveMaxFileUploadBytes(cfg.Files.Ingestion.MaxUploadBytes) + config.MultipartEnvelopeOverheadBytes, nil
	case err == nil && (kind == "application/json" || strings.HasSuffix(kind, "+json")):
		return config.MaxFileURLJSONRequestBytes, nil
	default:
		return 0, apierror.NewError(http.StatusUnsupportedMediaType, "invalid_request_error", "unsupported_content_type", "Content-Type", "Files requests require application/json or multipart/form-data.")
	}
}

func changesControlPlane(request *http.Request) bool {
	switch request.Method {
	case http.MethodPost:
		switch request.URL.Path {
		case "/v1/service-accounts", "/v1/api-keys", "/v1/budgets",
			"/v1/projects", "/v1/virtual_keys", "/v1/policies", "/v1/tools",
			"/v1/toolsets", "/v1/mcp/bindings", "/v1/admin/cache/purge":
			return true
		}
	case http.MethodPatch:
		return strings.HasPrefix(request.URL.Path, "/v1/budgets/")
	}
	return false
}
