package gateway

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/config"
	fileorchestrator "github.com/JiaCheng2004/Polaris/internal/files"
	"github.com/JiaCheng2004/Polaris/internal/gateway/uploads"
	"github.com/JiaCheng2004/Polaris/internal/identity"
	"github.com/JiaCheng2004/Polaris/internal/store"
	"github.com/JiaCheng2004/Polaris/internal/store/cache"
)

// productionOnlyStore intentionally has no legacy key, project, policy, tool,
// MCP, or idempotency methods. Embedding the two file roles keeps the fixture
// focused on proving the composition boundary rather than reimplementing file
// behavior irrelevant to these tests.
type productionFileRoles interface {
	uploads.Store
	fileorchestrator.ResolverStore
}

type productionOnlyStore struct{ productionFileRoles }

func (*productionOnlyStore) Ping(context.Context) error { return nil }

func (*productionOnlyStore) GetUsage(context.Context, store.UsageFilter) (store.UsageReport, error) {
	return store.UsageReport{}, nil
}

func (*productionOnlyStore) GetUsageByModel(context.Context, store.UsageFilter) (store.UsageReport, error) {
	return store.UsageReport{}, nil
}

func (*productionOnlyStore) SummarizeUsage(context.Context, store.UsageFilter, string) ([]store.UsageSummaryRow, error) {
	return nil, nil
}

func (*productionOnlyStore) ListAuditEvents(context.Context, store.AuditFilter) ([]store.AuditEvent, error) {
	return nil, nil
}

var _ ProductionStore = (*productionOnlyStore)(nil)

var testPrincipal = identity.Principal{
	ID:             "principal",
	OrganizationID: "organization",
	ProjectID:      "project",
	CredentialID:   "credential",
	Kind:           identity.PrincipalServiceAccount,
	TokenSource:    "api_key",
	Actions:        []identity.Action{identity.ActionProjectRead, identity.ActionRealtimeCreate},
}

type staticProjectAuthenticator struct{}

func (staticProjectAuthenticator) Authenticate(context.Context, string) (identity.Principal, error) {
	return testPrincipal, nil
}

func (staticProjectAuthenticator) RecordCredentialUsed(context.Context, identity.Principal) error {
	return nil
}

type panicEvaluationStore struct{ EvaluationStore }

func TestProductionStoreExcludesLegacyTableRoles(t *testing.T) {
	typeOfStore := reflect.TypeFor[*productionOnlyStore]()
	for _, method := range []string{
		"GetAPIKeyByHash", "GetVirtualKeyByHash", "GetProject", "ListPolicies",
		"ListBudgets", "GetToolDefinition", "GetMCPBinding", "CheckIdempotencyKey",
	} {
		if _, exists := typeOfStore.MethodByName(method); exists {
			t.Fatalf("production-only store unexpectedly exposes legacy method %s", method)
		}
	}
}

func TestEvaluationRouteGraphRequiresEvaluationPersistence(t *testing.T) {
	cfg := testConfig(t)
	_, err := NewEngine(Dependencies{
		Config:      cfg,
		Persistence: NewProductionPersistence(&productionOnlyStore{}),
		Cache:       cache.NewMemory(),
	})
	if err == nil {
		t.Fatal("NewEngine() accepted a production-only store for the evaluation route graph")
	}
}

func TestProductionEngineRejectsIncompleteDurableComposition(t *testing.T) {
	cfg := testConfig(t)
	cfg.Deployment.Profile = config.DeploymentProduction
	cfg.Auth.Mode = config.AuthModeProject
	_, err := NewEngine(Dependencies{
		Config:      cfg,
		Persistence: NewProductionPersistence(&productionOnlyStore{}),
		Cache:       cache.NewMemory(),
		Durable:     Durable{Authenticator: staticProjectAuthenticator{}},
	})
	if err == nil || !strings.Contains(err.Error(), "production dependency graph is incomplete") {
		t.Fatalf("expected incomplete production composition error, got %v", err)
	}
}

func TestProjectRouteGraphStripsEvaluationPersistence(t *testing.T) {
	cfg := testConfig(t)
	cfg.Auth.Mode = config.AuthModeProject
	production := &productionOnlyStore{}
	persistence := Persistence{
		production: production,
		// Any attempted legacy method dispatch through this nil embedded
		// interface panics, turning accidental coupling into a test failure.
		evaluation: panicEvaluationStore{},
	}
	engine := newGateway(t, Dependencies{
		Config:      cfg,
		Persistence: persistence,
		Durable:     Durable{Authenticator: staticProjectAuthenticator{}},
	})

	request := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	request.Header.Set("Authorization", "Bearer project-key")
	response := httptest.NewRecorder()
	engine.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("GET /v1/models status = %d, want 200; body=%s", response.Code, response.Body.String())
	}

	for _, path := range []string{"/v1/keys", "/v1/projects", "/mcp"} {
		response = httptest.NewRecorder()
		engine.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != http.StatusNotFound {
			t.Fatalf("GET %s status = %d, want 404", path, response.Code)
		}
	}
}
