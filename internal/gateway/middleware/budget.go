package middleware

import (
	"log/slog"
	"net/http"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/gateway/httputil"
	"github.com/JiaCheng2004/Polaris/internal/gateway/metrics"
	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/JiaCheng2004/Polaris/internal/store"
	"github.com/gin-gonic/gin"
)

// Budget refuses requests of projects that have no money left. The project mode
// reserves an upper bound for every billable request (see AdmitHardBudget). The
// evaluation modes compare what was spent so far with the limit, so concurrent
// requests can exceed it.
func Budget(runtime *gwruntime.Holder, evaluation EvaluationBudgetStore, recorder *metrics.Recorder, audit *store.AsyncAuditLogger, logger *slog.Logger, hard HardBudgetRepository) gin.HandlerFunc {
	if logger == nil {
		logger = slog.Default()
	}
	approximate := &evaluationBudgets{
		store:    evaluation,
		limits:   store.NewTTLCache[[]store.Budget](controlPlaneCacheTTL),
		recorder: recorder,
		audit:    audit,
		logger:   logger,
	}

	return httputil.Handle(func(c *gin.Context) error {
		snapshot := RuntimeSnapshot(c, runtime)
		if snapshot == nil {
			return runtimeUnavailable()
		}
		if isControlPlaneRequest(c) {
			c.Next()
			return nil
		}
		switch snapshot.Config.Auth.Mode {
		case config.AuthModeProject:
			operation, billable := admissionOperation(c)
			if !billable {
				break
			}
			admission, err := newHardBudgetAdmission(c, snapshot, hard, operation)
			if err != nil {
				return err
			}
			admission.recorder, admission.audit, admission.logger = recorder, audit, logger
			c.Set(hardBudgetAdmissionContextKey, admission)
			// A handler that panics must not keep its hold until the hold expires.
			defer admission.finish(c)
		case config.AuthModeVirtualKeys, config.AuthModeExternal:
			if err := approximate.check(c); err != nil {
				return err
			}
		}
		c.Next()
		return nil
	})
}

func budgetUnavailableError() error {
	return apierror.NewError(http.StatusServiceUnavailable, "internal_error", "budget_authority_unavailable", "", "Hard-budget admission is unavailable.")
}

// admissionOperation returns the key of the request in operation_reservations,
// and false for requests that cost nothing. Among those are uploads, which are
// stored by the gateway itself.
func admissionOperation(c *gin.Context) (string, bool) {
	if c.Request.Method != http.MethodPost {
		return "", false
	}
	path := c.FullPath()
	switch {
	case path == "/v1/interactions":
		return "interactions", true
	case path == "/v1/chat/completions":
		return "chat_completions", true
	case path == "/v1/responses":
		return "responses", true
	case path == "/v1/messages":
		return "messages", true
	case path == "/v1/embeddings":
		return "embeddings", true
	case strings.HasPrefix(path, "/v1/images/"):
		return "images", true
	case path == "/v1/videos":
		return "videos", true
	case path == "/v1/audio/speech" || path == "/v1/audio/transcriptions":
		return "voice", true
	case path == "/v1/realtime/sessions" || path == "/v1/audio/transcriptions/stream":
		return "realtime", true
	default:
		return "", false
	}
}
