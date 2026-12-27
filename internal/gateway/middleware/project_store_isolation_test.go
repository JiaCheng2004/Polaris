package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/config"
	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/JiaCheng2004/Polaris/internal/store"
	"github.com/gin-gonic/gin"
)

type panicEvaluationBudgetStore struct{}

func (panicEvaluationBudgetStore) ListBudgets(context.Context, string) ([]store.Budget, error) {
	panic("project admission called legacy budget storage")
}

func (panicEvaluationBudgetStore) GetUsage(context.Context, store.UsageFilter) (store.UsageReport, error) {
	panic("project admission called legacy usage-based budget storage")
}

type panicEvaluationIdempotencyStore struct{}

func (panicEvaluationIdempotencyStore) CheckIdempotencyKey(context.Context, string, string, string) (*store.IdempotencyKey, bool, error) {
	panic("project idempotency called legacy storage")
}

func (panicEvaluationIdempotencyStore) PutIdempotencyKey(context.Context, store.IdempotencyKey) error {
	panic("project idempotency wrote legacy storage")
}

func TestProjectBudgetNeverCallsEvaluationStore(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := config.Default()
	cfg.Auth.Mode = config.AuthModeProject
	holder := gwruntime.NewHolder(&cfg, nil)

	engine := gin.New()
	engine.Use(
		func(c *gin.Context) {
			SetRuntimeSnapshot(c, holder.Current())
			SetAuthContext(c, AuthContext{OrganizationID: "organization", ProjectID: "project"})
			c.Next()
		},
		Budget(holder, panicEvaluationBudgetStore{}, nil, nil, discardLog(), nil),
	)
	engine.GET("/v1/models", func(c *gin.Context) { c.Status(http.StatusNoContent) })

	response := httptest.NewRecorder()
	engine.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/v1/models", nil))
	if response.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", response.Code)
	}
}

func TestProjectIdempotencyNeverCallsEvaluationStore(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := config.Default()
	cfg.Auth.Mode = config.AuthModeProject
	cfg.Reliability.Idempotency.Enabled = true
	holder := gwruntime.NewHolder(&cfg, nil)

	engine := gin.New()
	engine.Use(func(c *gin.Context) {
		SetRuntimeSnapshot(c, holder.Current())
		c.Next()
	})
	engine.POST("/v1/videos", Idempotency(holder, panicEvaluationIdempotencyStore{}, nil, "/v1/videos", nil), func(c *gin.Context) {
		c.Status(http.StatusNoContent)
	})

	request := httptest.NewRequest(http.MethodPost, "/v1/videos", nil)
	request.Header.Set("Idempotency-Key", "test")
	response := httptest.NewRecorder()
	engine.ServeHTTP(response, request)
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503 from missing durable authority", response.Code)
	}
}
