package middleware

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/execution"
	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/JiaCheng2004/Polaris/internal/reliability"
	"github.com/gin-gonic/gin"
)

func TestExecutionScopeUsesSnapshottedLimits(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := config.Default()
	cfg.Reliability.AttemptBudget = config.AttemptBudgetConfig{
		MaxAttempts:       2,
		RequestDeadline:   time.Second,
		StreamIdleTimeout: 3 * time.Second,
	}
	holder := gwruntime.NewHolder(&cfg, nil)

	engine := gin.New()
	engine.Use(Runtime(holder), ExecutionScope(nil))
	engine.GET("/", func(c *gin.Context) {
		ctx := c.Request.Context()
		if got := execution.StreamIdleTimeout(ctx); got != 3*time.Second {
			t.Fatalf("StreamIdleTimeout() = %s, want 3s", got)
		}
		if err := execution.AcquireOutboundAttempt(ctx); err != nil {
			t.Fatal(err)
		}
		if err := execution.AcquireOutboundAttempt(ctx); err != nil {
			t.Fatal(err)
		}
		if err := execution.AcquireOutboundAttempt(ctx); err == nil {
			t.Fatal("third attempt was admitted")
		}
		c.Status(http.StatusNoContent)
	})

	recorder := httptest.NewRecorder()
	request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil)
	engine.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusNoContent)
	}
}

func TestExecutionScopeAttachesTheGate(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := config.Default()
	cfg.Reliability.Shed.Enabled = true
	cfg.Reliability.Shed.PerProviderMaxInflight = 1
	holder := gwruntime.NewHolder(&cfg, nil)
	manager := reliability.NewManager(gwruntime.ReliabilityConfig(&cfg), nil)

	engine := gin.New()
	engine.Use(Runtime(holder), ExecutionScope(manager))
	engine.GET("/", func(c *gin.Context) {
		attempt, err := execution.Begin(c.Request.Context(), "openai")
		if err != nil {
			t.Fatal(err)
		}
		defer attempt.Finish()
		if _, err := execution.Begin(c.Request.Context(), "openai"); !errors.Is(err, execution.ErrProviderAdmissionRejected) {
			t.Fatalf("second attempt: error = %v, want a refusal", err)
		}
		c.Status(http.StatusNoContent)
	})

	recorder := httptest.NewRecorder()
	request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil)
	engine.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusNoContent)
	}
}
