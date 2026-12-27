package middleware

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/gin-gonic/gin"
)

func TestBodyLimitOfEachRoute(t *testing.T) {
	const form, document = "multipart/form-data; boundary=b", "application/json"
	cfg := config.Default()
	cfg.Server.MaxBodyBytes = 1 << 30
	cfg.Files.Ingestion.MaxUploadBytes = 100 << 20
	small := cfg
	small.Server.MaxBodyBytes = 1000
	unset := cfg
	unset.Files.Ingestion.MaxUploadBytes = 0

	for _, test := range []struct {
		cfg                 config.Config
		method, path, media string
		limit               int64
		code                string // if the request is refused
	}{
		{cfg, "POST", "/v1/interactions", document, 8 << 20, ""},
		{cfg, "POST", "/mcp", document, 8 << 20, ""},
		{cfg, "POST", "/v1/images/edits", form, 64 << 20, ""},
		{cfg, "POST", "/v1/audio/transcriptions", form, 64 << 20, ""},
		{cfg, "POST", "/v1/files", form, 101 << 20, ""},
		{cfg, "POST", "/v1/files", "Multipart/Form-Data; Boundary=b", 101 << 20, ""},
		{unset, "POST", "/v1/files", form, 51 << 20, ""},
		{cfg, "POST", "/v1/files", document, 1 << 20, ""},
		{cfg, "POST", "/v1/files", "Application/JSON; charset=utf-8", 1 << 20, ""},
		{cfg, "POST", "/v1/files", "application/vnd.api+json", 1 << 20, ""},
		{cfg, "GET", "/v1/files", "", 8 << 20, ""},
		{cfg, "POST", "/v1/files", "multipart/form-data", 0, "invalid_multipart"},
		{cfg, "POST", "/v1/files", `multipart/form-data; boundary=" "`, 0, "invalid_multipart"},
		{cfg, "POST", "/v1/files", "", 0, "unsupported_content_type"},
		{cfg, "POST", "/v1/files", "text/plain", 0, "unsupported_content_type"},
		{cfg, "POST", "/v1/files", form + "; boundary=c", 0, "unsupported_content_type"},
		{cfg, "POST", "/v1/service-accounts", document, 64 << 10, ""},
		{cfg, "POST", "/v1/api-keys", document, 64 << 10, ""},
		{cfg, "POST", "/v1/virtual_keys", document, 64 << 10, ""},
		{cfg, "POST", "/v1/admin/cache/purge", document, 64 << 10, ""},
		{cfg, "PATCH", "/v1/budgets/01901234-5678-7abc-8def-0123456789ab", document, 64 << 10, ""},
		{cfg, "GET", "/v1/budgets", "", 8 << 20, ""},
		{small, "POST", "/v1/interactions", document, 1000, ""},
		{small, "POST", "/v1/files", form, 1000, ""},
		{small, "POST", "/v1/api-keys", document, 1000, ""},
	} {
		request := httptest.NewRequest(test.method, test.path, nil)
		request.Header.Set("Content-Type", test.media)
		limit, err := bodyLimit(request, &test.cfg)
		if test.code != "" {
			if err == nil || apierror.From(err).Code != test.code {
				t.Errorf("%s %s (%s): %v, want %s", test.method, test.path, test.media, err, test.code)
			}
		} else if err != nil || limit != test.limit {
			t.Errorf("%s %s (%s): %d, %v, want %d", test.method, test.path, test.media, limit, err, test.limit)
		}
	}
}

func TestBodyLimit(t *testing.T) {
	const limit = 16
	cfg := config.Default()
	cfg.Server.MaxBodyBytes = limit
	engine := gin.New()
	engine.POST("/*path", BodyLimit(gwruntime.NewHolder(&cfg, nil)), func(c *gin.Context) {
		if _, err := io.ReadAll(c.Request.Body); err != nil {
			c.String(apierror.From(err).Status, "while reading: "+apierror.From(err).Code)
			return
		}
		c.String(http.StatusOK, "read")
	})
	for name, test := range map[string]struct {
		path, encoding string
		bytes          int
		declared       int64
		status         int
		answer         string // a part of it
	}{
		"nothing":                    {"/", "", 0, 0, 200, "read"},
		"as much as permitted":       {"/", "", limit, limit, 200, "read"},
		"of unknown length":          {"/", "", limit, -1, 200, "read"},
		"too much":                   {"/", "", limit + 1, limit + 1, 413, `"request_body_too_large"`},
		"too much without saying so": {"/", "", limit + 1, -1, 413, "while reading: request_body_too_large"},
		"not encoded":                {"/", " Identity ", limit, limit, 200, "read"},
		"compressed":                 {"/", "gzip", limit, limit, 415, `"unsupported_content_encoding"`},
		"compressed twice":           {"/", "identity, br", limit, limit, 415, `"unsupported_content_encoding"`},
		"a file without a type":      {"/v1/files", "", limit, limit, 415, `"unsupported_content_type"`},
	} {
		request := httptest.NewRequest(http.MethodPost, test.path, strings.NewReader(strings.Repeat("a", test.bytes)))
		request.ContentLength = test.declared
		request.Header.Set("Content-Encoding", test.encoding)
		response := serve(engine, request)
		if body := response.Body.String(); response.Code != test.status || !strings.Contains(body, test.answer) || strings.Count(body, "read") > 1 {
			t.Errorf("%s: %d %s, want %d %s", name, response.Code, body, test.status, test.answer)
		}
	}
}
