package projects

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/contracttest"
	durableaudit "github.com/JiaCheng2004/Polaris/internal/durable/audit"
	"github.com/JiaCheng2004/Polaris/internal/durable/budget"
	"github.com/JiaCheng2004/Polaris/internal/durable/controlplane"
	durableidempotency "github.com/JiaCheng2004/Polaris/internal/durable/idempotency"
	"github.com/JiaCheng2004/Polaris/internal/gateway/httputil"
	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/JiaCheng2004/Polaris/internal/identity"
	"github.com/JiaCheng2004/Polaris/internal/provider"
	"github.com/gin-gonic/gin"
)

const (
	organization = "0b8f6d3e-6c1e-4a57-9d3a-0f3f1c2d4e5f"
	project      = "1c9a7e4f-7d2f-4b68-8e4b-1a4a2d3e5f60"
	admin        = "2dab8f50-8e30-4c79-9f5c-2b5b3e4f6071"
	worker       = "3ebc9061-9f41-4d8a-8a6d-3c6c4f507182"
	adminKey     = "aaaaaaaabbbbbbbb"
	workerKey    = "ccccccccdddddddd"
)

var errDatabase = errors.New("connection refused to 10.0.0.7")

// repositories is the database: it answers with what a test sets and records what it is
// asked to do.
type repositories struct {
	t   *testing.T
	err error // of the next calls

	project     controlplane.Project
	memberships map[string]controlplane.Membership
	accounts    controlplane.ServiceAccountPage
	keys        controlplane.APIKeyPage
	policies    []budget.PolicyUsage

	calls      []string
	page       controlplane.PageRequest
	account    controlplane.ServiceAccount
	credential identity.APIKeyCredential
	policy     budget.Policy
	events     []durableaudit.Event
	answers    map[string]durableidempotency.Claim // by Idempotency-Key
}

func (r *repositories) called(call string, event ...durableaudit.Event) error {
	r.calls = append(r.calls, call)
	if r.err == nil {
		r.events = append(r.events, event...)
	}
	return r.err
}

func (r *repositories) GetProject(_ context.Context, organizationID, projectID string) (controlplane.Project, error) {
	return r.project, r.called(fmt.Sprintf("project %s/%s", organizationID, projectID))
}

func (r *repositories) GetMembership(_ context.Context, projectID, principalID string) (controlplane.Membership, error) {
	if err := r.called(fmt.Sprintf("membership %s/%s", projectID, principalID)); err != nil {
		return controlplane.Membership{}, err
	}
	membership, ok := r.memberships[principalID]
	if !ok {
		return controlplane.Membership{}, controlplane.ErrNotFound
	}
	return membership, nil
}

func (r *repositories) CreateServiceAccountIdempotent(_ context.Context, account controlplane.ServiceAccount, event durableaudit.Event, completion durableidempotency.Completion) (controlplane.ServiceAccount, error) {
	r.account = account
	return account, r.complete("create account", event, completion)
}

func (r *repositories) ListServiceAccountsPage(_ context.Context, organizationID, projectID string, page controlplane.PageRequest) (controlplane.ServiceAccountPage, error) {
	r.page = page
	return r.accounts, r.called(fmt.Sprintf("accounts %s/%s", organizationID, projectID))
}

func (r *repositories) RevokeMembershipAudited(_ context.Context, projectID, principalID string, event durableaudit.Event) (controlplane.Membership, error) {
	return controlplane.Membership{}, r.called(fmt.Sprintf("revoke account %s/%s", projectID, principalID), event)
}

func (r *repositories) CreateAPIKeyIdempotent(_ context.Context, credential identity.APIKeyCredential, event durableaudit.Event, completion durableidempotency.Completion) error {
	r.credential = credential
	return r.complete("create key", event, completion)
}

func (r *repositories) ListAPIKeysPage(_ context.Context, projectID string, includeRevoked bool, page controlplane.PageRequest) (controlplane.APIKeyPage, error) {
	r.page = page
	return r.keys, r.called(fmt.Sprintf("keys %s revoked=%v", projectID, includeRevoked))
}

func (r *repositories) RevokeAPIKeyAudited(_ context.Context, projectID, credentialID string, event durableaudit.Event) error {
	return r.called(fmt.Sprintf("revoke key %s/%s", projectID, credentialID), event)
}

func (r *repositories) CreatePolicyIdempotent(_ context.Context, policy budget.Policy, event durableaudit.Event, completion durableidempotency.Completion) error {
	r.policy = policy
	return r.complete("create budget", event, completion)
}

func (r *repositories) ListPolicyUsage(_ context.Context, organizationID, projectID string, _ time.Time) ([]budget.PolicyUsage, error) {
	return r.policies, r.called(fmt.Sprintf("budgets %s/%s", organizationID, projectID))
}

func (r *repositories) UpdatePolicyAudited(_ context.Context, policy budget.Policy, expectedVersion int64, event durableaudit.Event) (budget.Policy, error) {
	r.policy = policy
	policy.Version = expectedVersion + 1
	return policy, r.called(fmt.Sprintf("update budget %s version %d", policy.ID, expectedVersion), event)
}

func (r *repositories) ArchivePolicyAudited(_ context.Context, organizationID, projectID, policyID string, expectedVersion int64, event durableaudit.Event) error {
	return r.called(fmt.Sprintf("archive budget %s/%s/%s version %d", organizationID, projectID, policyID, expectedVersion), event)
}

// complete stores an answer like the transaction that creates a resource.
func (r *repositories) complete(call string, event durableaudit.Event, completion durableidempotency.Completion) error {
	if err := r.called(call, event); err != nil {
		return err
	}
	claim := completion.Claim
	claim.Outcome = durableidempotency.OutcomeReplay
	claim.Record.Result = &completion.Result
	r.answers[claim.Record.ClaimToken] = claim
	return nil
}

func (r *repositories) Claim(_ context.Context, command durableidempotency.ClaimCommand) (durableidempotency.Claim, error) {
	if claim, ok := r.answers[command.Key]; ok {
		if claim.InputHash != command.InputHash {
			return durableidempotency.Claim{}, durableidempotency.ErrInputConflict
		}
		return claim, nil
	}
	return durableidempotency.Claim{
		Outcome:   durableidempotency.OutcomeAcquired,
		Record:    durableidempotency.Record{ID: command.RecordID, ProjectID: command.ProjectID, Operation: command.Operation, ClaimToken: command.Key},
		InputHash: command.InputHash,
	}, nil
}

func (r *repositories) MarkDispatched(context.Context, durableidempotency.Claim) error { return nil }
func (r *repositories) Complete(context.Context, durableidempotency.Claim, durableidempotency.Result) error {
	r.t.Error("a key was completed outside of the transaction that creates the resource")
	return nil
}

func (r *repositories) MarkIndeterminate(context.Context, durableidempotency.Claim, string) error {
	r.t.Error("a key was left indeterminate")
	return nil
}
func (r *repositories) Release(context.Context, durableidempotency.Claim) error { return nil }

type gateway struct {
	t      *testing.T
	engine http.Handler
	routes *gin.Engine // the engine, not held against the contract
	db     *repositories
	who    middleware.AuthContext
	config *config.Config
}

func newGateway(t *testing.T) *gateway {
	t.Helper()
	gin.SetMode(gin.TestMode)
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	cfg := config.Default()
	cfg.Auth.Mode = config.AuthModeProject
	cfg.Auth.APIKeys.ActivePepperID = "2026"
	cfg.Auth.APIKeys.Peppers = map[string]string{"2026": strings.Repeat("pepper", 6)}
	cfg.Reliability.Idempotency.Enabled = true
	registry, _, err := provider.New(&cfg)
	if err != nil {
		t.Fatal(err)
	}
	g := &gateway{
		t: t, config: &cfg,
		db: &repositories{t: t, answers: map[string]durableidempotency.Claim{}},
		who: middleware.AuthContext{
			OrganizationID: organization, ProjectID: project, PrincipalID: admin, PrincipalKind: identity.PrincipalServiceAccount,
			KeyID: adminKey, KeyPrefix: "plr_local_" + adminKey, Roles: []string{"administrator"}, Actions: []identity.Action{identity.ActionProjectAdmin},
			Mode: string(config.AuthModeProject), TokenSource: "api_key", IsAdmin: true,
		},
	}
	holder := gwruntime.NewHolder(&cfg, registry)
	h := New(Deps{Runtime: holder, Directory: g.db, Budgets: g.db})
	once := func(path string) gin.HandlerFunc { return middleware.Idempotency(holder, nil, nil, path, g.db) }
	engine := gin.New()
	engine.Use(func(c *gin.Context) { middleware.SetAuthContext(c, g.who); middleware.SetRequestID(c, "req-1") })
	engine.GET("/v1/project", httputil.Handle(h.Project))
	engine.GET("/v1/auth/me", httputil.Handle(h.Principal))
	engine.POST("/v1/service-accounts", once("/v1/service-accounts"), httputil.Handle(h.CreateServiceAccount))
	engine.GET("/v1/service-accounts", httputil.Handle(h.ListServiceAccounts))
	engine.DELETE("/v1/service-accounts/:id", httputil.Handle(h.RevokeServiceAccount))
	engine.POST("/v1/api-keys", once("/v1/api-keys"), httputil.Handle(h.CreateAPIKey))
	engine.GET("/v1/api-keys", httputil.Handle(h.ListAPIKeys))
	engine.DELETE("/v1/api-keys/:id", httputil.Handle(h.RevokeAPIKey))
	engine.POST("/v1/budgets", once("/v1/budgets"), httputil.Handle(h.CreateBudget))
	engine.GET("/v1/budgets", httputil.Handle(h.ListBudgets))
	engine.PATCH("/v1/budgets/:id", httputil.Handle(h.UpdateBudget))
	engine.DELETE("/v1/budgets/:id", httputil.Handle(h.ArchiveBudget))
	g.engine, g.routes = contracttest.Handler(t, engine), engine
	return g
}

func (g *gateway) do(method, path, body string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.Header.Set("Idempotency-Key", "key-1")
	response := httptest.NewRecorder()
	g.engine.ServeHTTP(response, request)
	return response
}

// want checks a successful answer against the members of its document.
func (g *gateway) want(response *httptest.ResponseRecorder, status int, document string) {
	g.t.Helper()
	var got, want any
	if err := json.Unmarshal([]byte(document), &want); err != nil {
		g.t.Fatal(err)
	}
	if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil || response.Code != status {
		g.t.Fatalf("answer = %d %s", response.Code, response.Body)
	}
	if left, right := indent(got), indent(want); left != right {
		g.t.Fatalf("document =\n%s\nwant\n%s", left, right)
	}
}

func indent(value any) string {
	text, _ := json.MarshalIndent(value, "", "  ")
	return string(text)
}

func (g *gateway) refuses(response *httptest.ResponseRecorder, status int, code, param string) {
	g.t.Helper()
	var answer struct {
		Error struct{ Code, Param, Message string }
	}
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil || response.Code != status || answer.Error.Code != code || answer.Error.Param != param {
		g.t.Fatalf("answer = %d %s, want %d %q param %q", response.Code, response.Body, status, code, param)
	}
	if strings.Contains(response.Body.String(), "10.0.0.7") {
		g.t.Fatalf("the answer tells about the database: %s", response.Body)
	}
}

// audited checks the only event so far and returns what it tells.
func (g *gateway) audited(kind, resourceType, resourceID string) map[string]any {
	g.t.Helper()
	if len(g.db.events) != 1 {
		g.t.Fatalf("%d audit events", len(g.db.events))
	}
	event := g.db.events[0]
	if event.Kind != kind || event.ResourceType != resourceType || event.ResourceID != resourceID ||
		event.OrganizationID != organization || event.ProjectID != project || event.ActorKeyID != adminKey || event.RequestID != "req-1" {
		g.t.Fatalf("audit event = %+v", event)
	}
	if len(event.Metadata) > durableaudit.MaxMetadataBytes {
		g.t.Fatalf("the audit trail refuses %d bytes of metadata", len(event.Metadata))
	}
	metadata := map[string]any{}
	if event.Metadata != nil {
		if err := json.Unmarshal(event.Metadata, &metadata); err != nil {
			g.t.Fatal(err)
		}
	}
	return metadata
}

// failures sends a request while the repositories fail.
func (g *gateway) failures(method, path, body string, more map[error]refusal) {
	g.t.Helper()
	more[errDatabase] = refusal{http.StatusServiceUnavailable, "store_unavailable", ""}
	for err, want := range more {
		g.db.err = fmt.Errorf("do it: %w", err)
		g.refuses(g.do(method, path, body), want.status, want.code, want.param)
	}
	g.db.err = nil
	if len(g.db.events) != 0 {
		g.t.Fatalf("failed changes were audited: %+v", g.db.events)
	}
}

type refusal struct {
	status      int
	code, param string
}

func TestProject(t *testing.T) {
	g := newGateway(t)
	g.db.project = controlplane.Project{
		ID: project, OrganizationID: organization, Slug: "checkout", Name: "Checkout", Version: 3,
		CreatedAt: time.Date(2026, 7, 11, 14, 0, 0, 0, time.FixedZone("", 7200)),
	}
	g.want(g.do("GET", "/v1/project", ""), 200, `{"id":"`+project+`","organization_id":"`+organization+`","slug":"checkout","name":"Checkout",
		"version":3,"created_at":"2026-07-11T12:00:00Z","archived_at":null}`)
	if want := []string{"project " + organization + "/" + project}; !slices.Equal(g.db.calls, want) {
		t.Fatalf("calls = %v", g.db.calls)
	}
	g.failures("GET", "/v1/project", "", map[error]refusal{controlplane.ErrNotFound: {404, "resource_not_found", ""}})
}

func TestPrincipal(t *testing.T) {
	g := newGateway(t)
	g.want(g.do("GET", "/v1/auth/me", ""), 200, `{"object":"principal","authenticated":true,"organization_id":"`+organization+`","project_id":"`+project+`",
		"principal_id":"`+admin+`","principal_kind":"service_account","credential_id":"`+adminKey+`","key_prefix":"plr_local_`+adminKey+`",
		"roles":["administrator"],"actions":["project:admin"],"auth_mode":"project","token_source":"api_key"}`)

	// Without authentication there is nothing to tell, but no member is missing or null.
	g.who = middleware.AuthContext{KeyID: "anonymous", Mode: "none", TokenSource: "anonymous"}
	g.want(g.do("GET", "/v1/auth/me", ""), 200, `{"object":"principal","authenticated":false,"organization_id":"","project_id":"",
		"principal_id":"","principal_kind":"","credential_id":"anonymous","key_prefix":"",
		"roles":[],"actions":[],"auth_mode":"none","token_source":"anonymous"}`)
}

func TestCallerGoneDuringALookup(t *testing.T) {
	g := newGateway(t)
	g.db.err = context.Canceled
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	response := httptest.NewRecorder()
	g.engine.ServeHTTP(response, httptest.NewRequest("GET", "/v1/project", nil).WithContext(ctx))
	g.refuses(response, 499, "client_disconnected", "")
}

func TestEveryDescribedMemberIsUnderstood(t *testing.T) {
	g, count := newGateway(t), 0
	g.db.memberships = map[string]controlplane.Membership{}
	missing := contracttest.SendAll(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count++
		r.Header.Set("Idempotency-Key", fmt.Sprint(count))
		g.routes.ServeHTTP(w, r)
	}), http.Header{}, "POST /v1/budgets") // Its description also has the budgets of evaluation.
	for _, operation := range []string{"POST /v1/api-keys", "PATCH /v1/budgets/{id}", "POST /v1/service-accounts"} {
		if slices.Contains(missing, operation) {
			t.Errorf("%s is not there", operation)
		}
	}
}
