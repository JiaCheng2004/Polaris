package gateway

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/contracttest"
	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
	"github.com/JiaCheng2004/Polaris/internal/store"
)

// What the contract describes for a request must also be understood.
func TestEveryDescribedMemberIsUnderstood(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"error":{"message":"No.","type":"invalid_request_error"}}`, http.StatusBadRequest)
	}))
	defer upstream.Close()
	cfg := goldenConfig(upstream.URL+"/v1", upstream.URL)
	cfg.Auth.Mode = config.AuthModeMultiUser // An administrator may do everything.
	cfg.ControlPlane.Enabled, cfg.Tools.Enabled, cfg.MCP.Enabled = true, true, true
	cfg.Cache.RateLimit.Enabled = false
	database := testSQLiteStore(t)
	if err := database.CreateAPIKey(t.Context(), store.APIKey{ID: "key_admin", Name: "admin", KeyHash: middleware.HashAPIKey("secret"), IsAdmin: true, CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	gateway := bareGateway(t, Dependencies{Config: cfg, Persistence: NewEvaluationPersistence(database)})

	// The example for budgets is one for projects.
	missing := contracttest.SendAll(t, gateway, http.Header{"Authorization": {"Bearer secret"}}, "POST /v1/budgets")
	// Only projects have these. Their package sends the requests.
	if want := []string{"POST /v1/api-keys", "PATCH /v1/budgets/{id}", "POST /v1/service-accounts"}; !slices.Equal(missing, want) {
		t.Errorf("not in the gateway: %v, want %v", missing, want)
	}
}
