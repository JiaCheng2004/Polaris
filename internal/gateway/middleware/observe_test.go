package middleware

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/gateway/httputil"
	"github.com/JiaCheng2004/Polaris/internal/gateway/metrics"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/gin-gonic/gin"
)

// observed serves one request as the gateway does and returns its access log. The entry
// also says whether a panic was reported.
func observed(t *testing.T, recorder *metrics.Recorder, handler gin.HandlerFunc) (response *httptest.ResponseRecorder, entry map[string]any, aborted bool) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	var log, panics bytes.Buffer
	engine := gin.New()
	engine.Use(Logger(slog.New(slog.NewJSONHandler(&log, nil))), Metrics(recorder), Recovery(slog.New(slog.NewTextHandler(&panics, nil))))
	engine.GET("/v1/models", handler)
	response = httptest.NewRecorder()
	func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				if recovered != http.ErrAbortHandler {
					t.Fatalf("panic = %v, want http.ErrAbortHandler", recovered)
				}
				aborted = true
			}
		}()
		engine.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/v1/models", nil))
	}()
	if err := json.Unmarshal(log.Bytes(), &entry); err != nil {
		t.Fatalf("access log is not one entry: %v: %s", err, log.Bytes())
	}
	entry["panic reported"] = strings.Contains(panics.String(), "boom")
	return response, entry, aborted
}

func requestCount(t *testing.T, recorder *metrics.Recorder, status string) float64 {
	t.Helper()
	scrape := httptest.NewRecorder()
	recorder.Handler().ServeHTTP(scrape, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	for line := range strings.Lines(scrape.Body.String()) {
		if strings.HasPrefix(line, "polaris_requests_total{") && strings.Contains(line, `status="`+status+`"`) {
			var count float64
			if _, err := fmt.Sscan(line[strings.LastIndex(line, " "):], &count); err != nil {
				t.Fatalf("metric %q: %v", line, err)
			}
			return count
		}
	}
	return 0
}

func TestAccessLogExplainsErrors(t *testing.T) {
	for name, test := range map[string]struct {
		handler httputil.Handler
		want    map[string]any
	}{
		"success": {func(c *gin.Context) error {
			SetRequestOutcome(c, RequestOutcome{Model: "openai/gpt-6.2-sol", Provider: "openai"})
			c.Status(http.StatusNoContent)
			return nil
		}, map[string]any{"level": "INFO", "status": 204.0, "model": "openai/gpt-6.2-sol", "error_code": nil, "aborted": nil}},
		"caller's fault": {func(*gin.Context) error {
			return apierror.InvalidRequest("missing_model", "model", "Field 'model' is required.")
		}, map[string]any{"level": "INFO", "status": 400.0, "error_code": "missing_model", "error_type": "invalid_request_error"}},
		"provider's fault": {func(*gin.Context) error {
			return apierror.ProviderAPIError("OpenAI", http.StatusInternalServerError, apierror.ProviderErrorDetails{Message: "shard 7 is down"})
		}, map[string]any{"level": "WARN", "status": 502.0, "error_code": "provider_server_error", "error_type": "provider_error"}},
		"our fault": {func(*gin.Context) error {
			return errors.New("dial tcp 10.0.0.1: refused")
		}, map[string]any{"level": "ERROR", "status": 500.0, "error": "dial tcp 10.0.0.1: refused", "error_type": "internal_error"}},
	} {
		t.Run(name, func(t *testing.T) {
			response, entry, aborted := observed(t, metrics.NewRecorder(), httputil.Handle(test.handler))
			for key, want := range test.want {
				if entry[key] != want {
					t.Errorf("%s = %v, want %v", key, entry[key], want)
				}
			}
			if name == "provider's fault" && entry["upstream"] == nil {
				t.Error("the log does not say what the provider reported")
			}
			if aborted || bytes.Contains(response.Body.Bytes(), []byte("shard 7")) || bytes.Contains(response.Body.Bytes(), []byte("10.0.0.1")) {
				t.Errorf("response reveals internals or was aborted: %s", response.Body)
			}
		})
	}
}

func TestPanicBeforeTheResponseIsAnInternalError(t *testing.T) {
	recorder := metrics.NewRecorder()
	response, entry, aborted := observed(t, recorder, func(*gin.Context) { panic("boom") })
	assertErrorCode(t, response, http.StatusInternalServerError, "internal_error")
	if aborted || entry["status"] != 500.0 || entry["panic reported"] != true || requestCount(t, recorder, "500") != 1 {
		t.Fatalf("aborted = %t, log = %v", aborted, entry)
	}
}

func TestPanicDuringTheResponseAbortsTheConnection(t *testing.T) {
	recorder := metrics.NewRecorder()
	response, entry, aborted := observed(t, recorder, func(c *gin.Context) {
		c.String(http.StatusOK, "half a respon")
		panic("boom")
	})
	if !aborted || response.Body.String() != "half a respon" {
		t.Fatalf("aborted = %t, body = %q", aborted, response.Body)
	}
	if entry["aborted"] != true || entry["panic reported"] != true || requestCount(t, recorder, "200") != 1 {
		t.Fatalf("an aborted response was not reported: %v", entry)
	}
}

func TestDeliberateAbortIsNotReportedAsAPanic(t *testing.T) {
	var log bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	defer slog.SetDefault(previous)
	engine := gin.New()
	engine.Use(Recovery(nil))
	engine.GET("/v1/models", func(*gin.Context) { httputil.AbortCommittedResponse() })
	func() {
		defer func() {
			if recovered := recover(); recovered != http.ErrAbortHandler {
				t.Errorf("panic = %v, want http.ErrAbortHandler", recovered)
			}
		}()
		serve(engine, httptest.NewRequest(http.MethodGet, "/v1/models", nil))
	}()
	if log.Len() != 0 {
		t.Errorf("the log says %s", &log)
	}

	_, entry, aborted := observed(t, metrics.NewRecorder(), func(c *gin.Context) {
		c.Status(http.StatusOK)
		c.Writer.WriteHeaderNow()
		httputil.AbortCommittedResponse()
	})
	if !aborted || entry["aborted"] != true {
		t.Fatalf("aborted = %t, log = %v", aborted, entry)
	}
}

func TestOutcomeUsage(t *testing.T) {
	reported := modality.Usage{PromptTokens: 7, CompletionTokens: 5, CachedInputTokens: 3, CacheWrite5mTokens: 2, CacheWrite1hTokens: 1, ReasoningTokens: 4}
	for name, test := range map[string]struct {
		usage    modality.Usage
		complete bool
		want     RequestOutcome
	}{
		"complete": {reported, true, RequestOutcome{
			TokenSource: modality.TokenCountSourceProviderReported, UsageComplete: true, PromptTokens: 7, CompletionTokens: 5, TotalTokens: 12,
			CachedInputTokens: 3, CacheWrite5mTokens: 2, CacheWrite1hTokens: 1, ReasoningTokens: 4,
		}},
		"interrupted": {modality.Usage{PromptTokens: 7}, false, RequestOutcome{
			TokenSource: modality.TokenCountSourceProviderReported, PromptTokens: 7, TotalTokens: 7,
		}},
		"no counts": {modality.Usage{}, true, RequestOutcome{TokenSource: modality.TokenCountSourceUnavailable}},
		"estimated": {modality.Usage{PromptTokens: 7, TotalTokens: 7, Source: modality.TokenCountSourceEstimated}, true, RequestOutcome{
			TokenSource: modality.TokenCountSourceEstimated, PromptTokens: 7, TotalTokens: 7,
		}},
	} {
		var got RequestOutcome
		got.SetUsage(test.usage, test.complete)
		if got.TokenSource != test.want.TokenSource || got.UsageComplete != test.want.UsageComplete ||
			got.PromptTokens != test.want.PromptTokens || got.CompletionTokens != test.want.CompletionTokens || got.TotalTokens != test.want.TotalTokens ||
			got.CachedInputTokens != test.want.CachedInputTokens || got.CacheWrite5mTokens != test.want.CacheWrite5mTokens ||
			got.CacheWrite1hTokens != test.want.CacheWrite1hTokens || got.ReasoningTokens != test.want.ReasoningTokens {
			t.Errorf("%s: outcome = %+v, want %+v", name, got, test.want)
		}
	}
}
