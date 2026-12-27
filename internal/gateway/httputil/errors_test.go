package httputil

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/gin-gonic/gin"
)

func TestWriteError(t *testing.T) {
	limited := apierror.NewError(http.StatusTooManyRequests, "rate_limit_error", "provider_rate_limit", "", "Slow down.")
	limited.RetryAfter = 1500 * time.Millisecond
	limited.Upstream = "org-secret is over its limit"
	private := errors.New("dial tcp 10.0.0.7:5432: connection refused")
	for name, test := range map[string]struct {
		err        error
		status     int
		body       string
		retryAfter string
	}{
		"canonical":         {limited, 429, `{"error":{"message":"Slow down.","type":"rate_limit_error","code":"provider_rate_limit"}}`, "2"},
		"wrapped canonical": {fmt.Errorf("embed: %w", limited), 429, `{"error":{"message":"Slow down.","type":"rate_limit_error","code":"provider_rate_limit"}}`, "2"},
		"other":             {private, 500, `{"error":{"message":"An internal error occurred.","type":"internal_error","code":"internal_error"}}`, ""},
		"none":              {nil, 500, `{"error":{"message":"An internal error occurred.","type":"internal_error","code":"internal_error"}}`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			response := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(response)
			WriteError(c, test.err)
			if response.Code != test.status || response.Body.String() != test.body || response.Header().Get("Retry-After") != test.retryAfter {
				t.Fatalf("response = %d %s, Retry-After %q", response.Code, response.Body, response.Header().Get("Retry-After"))
			}
			if !c.IsAborted() || len(c.Errors) != 1 || test.err != nil && !errors.Is(c.Errors[0], test.err) {
				t.Fatalf("aborted = %v, errors = %v", c.IsAborted(), c.Errors)
			}
		})
	}
}

func TestHandle(t *testing.T) {
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.GET("/fails", Handle(func(*gin.Context) error { return apierror.NewError(http.StatusTeapot, "t", "c", "", "m") }))
	engine.GET("/answers", Handle(func(c *gin.Context) error { c.Status(http.StatusNoContent); return nil }))
	for path, want := range map[string]int{"/fails": http.StatusTeapot, "/answers": http.StatusNoContent} {
		response := httptest.NewRecorder()
		engine.ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil))
		if response.Code != want {
			t.Errorf("%s = %d, want %d", path, response.Code, want)
		}
	}
}
