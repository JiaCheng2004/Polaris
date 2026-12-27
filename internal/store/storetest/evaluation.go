package storetest

import (
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/store"
)

var evaluationTests = []test{
	{"APIKeys", testAPIKeys},
	{"VirtualKeys", testVirtualKeys},
	{"Projects", testProjects},
	{"PoliciesAndBudgets", testPoliciesAndBudgets},
	{"Tools", testTools},
	{"IdempotencyKeys", testIdempotencyKeys},
}

func testAPIKeys(t *testing.T, f Fixture) {
	expiresAt := after(time.Hour)
	key := store.APIKey{
		ID: "one", Name: "One", KeyHash: "hash-one", KeyPrefix: "prefix", OwnerID: "owner", RateLimit: "10/min",
		AllowedModels: []string{"openai/*"}, IsAdmin: true, CreatedAt: start, ExpiresAt: &expiresAt,
	}
	must(t, "create key", f.Store.CreateAPIKey(t.Context(), key))
	must(t, "create key without limits", f.Store.CreateAPIKey(t.Context(), store.APIKey{Name: "Two", KeyHash: "hash-two", KeyPrefix: "prefix"}))
	if err := f.Store.CreateAPIKey(t.Context(), store.APIKey{Name: "Copy", KeyHash: "hash-one", KeyPrefix: "prefix"}); err == nil {
		t.Fatal("two keys have the same hash")
	}

	stored, err := f.Store.GetAPIKeyByHash(t.Context(), "hash-one")
	must(t, "get key", err)
	stored.CreatedAt, *stored.ExpiresAt = stored.CreatedAt.UTC(), stored.ExpiresAt.UTC()
	equal(t, "key", *stored, key)
	unlimited, err := f.Store.GetAPIKeyByHash(t.Context(), "hash-two")
	must(t, "get key without limits", err)
	equal(t, "models of a key without limits", unlimited.AllowedModels, []string{"*"})
	if unlimited.ID == "" || unlimited.CreatedAt.IsZero() {
		t.Fatalf("key without ID or time: %+v", unlimited)
	}
	_, err = f.Store.GetAPIKeyByHash(t.Context(), "unknown")
	wantError(t, "get unknown key", err, store.ErrNotFound)

	must(t, "touch key", f.Store.UpdateAPIKeyLastUsed(t.Context(), "one", after(time.Minute)))
	must(t, "delete key", f.Store.RevokeAPIKey(t.Context(), "one"))
	stored, err = f.Store.GetAPIKeyByHash(t.Context(), "hash-one")
	must(t, "get deleted key", err)
	if !stored.IsRevoked || stored.LastUsedAt == nil || !stored.LastUsedAt.Equal(after(time.Minute)) {
		t.Fatalf("deleted key = %+v", stored)
	}
	wantError(t, "delete unknown key", f.Store.RevokeAPIKey(t.Context(), "unknown"), store.ErrNotFound)

	for name, selection := range map[string]struct {
		owner   string
		revoked bool
		want    int
	}{
		"all":          {"", true, 2},
		"active":       {"", false, 1},
		"of the owner": {"owner", true, 1},
		"of nobody":    {"owner", false, 0},
	} {
		keys, err := f.Store.ListAPIKeys(t.Context(), selection.owner, selection.revoked)
		must(t, "list keys", err)
		equal(t, "keys "+name, len(keys), selection.want)
	}
}

func testVirtualKeys(t *testing.T, f Fixture) {
	key := store.VirtualKey{
		ID: "one", ProjectID: f.ProjectID, Name: "One", KeyHash: "hash-one", KeyPrefix: "prefix", RateLimit: "10/min",
		AllowedModels: []string{"openai/*"}, AllowedModalities: []modality.Modality{modality.ModalityChat},
		AllowedToolsets: []string{"toolset"}, AllowedMCP: []string{"binding"}, IsAdmin: true, CreatedAt: start,
	}
	must(t, "create key", f.Store.CreateVirtualKey(t.Context(), key))
	other := store.VirtualKey{ID: "two", ProjectID: f.OtherProjectID, Name: "Two", KeyHash: "hash-two", KeyPrefix: "prefix"}
	must(t, "create key without limits", f.Store.CreateVirtualKey(t.Context(), other))

	stored, err := f.Store.GetVirtualKeyByHash(t.Context(), "hash-one")
	must(t, "get key", err)
	stored.CreatedAt = stored.CreatedAt.UTC()
	equal(t, "key", *stored, key)
	unlimited, err := f.Store.GetVirtualKeyByHash(t.Context(), "hash-two")
	must(t, "get key without limits", err)
	equal(t, "models of a key without limits", unlimited.AllowedModels, []string{"*"})
	equal(t, "toolsets of a key without limits", len(unlimited.AllowedToolsets), 0)
	_, err = f.Store.GetVirtualKeyByHash(t.Context(), "unknown")
	wantError(t, "get unknown key", err, store.ErrNotFound)

	must(t, "touch key", f.Store.UpdateVirtualKeyLastUsed(t.Context(), "one", after(time.Minute)))
	project, err := f.Store.RevokeVirtualKey(t.Context(), "one")
	must(t, "revoke key", err)
	equal(t, "project of the revoked key", project, f.ProjectID)
	_, err = f.Store.RevokeVirtualKey(t.Context(), "unknown")
	wantError(t, "revoke unknown key", err, store.ErrNotFound)
	active, err := f.Store.ListVirtualKeys(t.Context(), f.ProjectID, false)
	must(t, "list active keys", err)
	equal(t, "active keys of the project", len(active), 0)
	all, err := f.Store.ListVirtualKeys(t.Context(), f.ProjectID, true)
	must(t, "list keys", err)
	if len(all) != 1 || !all[0].IsRevoked || all[0].LastUsedAt == nil || !all[0].LastUsedAt.Equal(after(time.Minute)) {
		t.Fatalf("keys of the project = %+v", all)
	}
}

func testProjects(t *testing.T, f Fixture) {
	project := store.Project{ID: "new", Name: "New", Description: "text", CreatedAt: start}
	must(t, "create project", f.Store.CreateProject(t.Context(), project))
	stored, err := f.Store.GetProject(t.Context(), "new")
	must(t, "get project", err)
	stored.CreatedAt = stored.CreatedAt.UTC()
	equal(t, "project", *stored, project)
	_, err = f.Store.GetProject(t.Context(), "unknown")
	wantError(t, "get unknown project", err, store.ErrNotFound)
	wantError(t, "create project again", f.Store.CreateProject(t.Context(), project), store.ErrConflict)
	must(t, "ensure project", store.EnsureProject(t.Context(), f.Store, "new", ""))
	must(t, "ensure new project", store.EnsureProject(t.Context(), f.Store, "ensured", "Made on demand."))
	ensured, err := f.Store.GetProject(t.Context(), "ensured")
	must(t, "get ensured project", err)
	equal(t, "ensured project", []string{ensured.Name, ensured.Description}, []string{"ensured", "Made on demand."})
	_, err = f.DB.ExecContext(t.Context(), `DELETE FROM projects WHERE id = 'ensured'`)
	must(t, "delete ensured project", err)

	_, err = f.DB.ExecContext(t.Context(), `UPDATE projects SET archived_at = created_at WHERE id = 'new'`)
	must(t, "archive project", err)
	for archived, want := range map[bool]int{false: 2, true: 3} {
		projects, err := f.Store.ListProjects(t.Context(), archived)
		must(t, "list projects", err)
		equal(t, "projects", len(projects), want)
	}
}

func testPoliciesAndBudgets(t *testing.T, f Fixture) {
	policy := store.Policy{
		ID: "policy", ProjectID: f.ProjectID, Name: "Policy", Description: "text", AllowedModels: []string{"openai/*"},
		AllowedModalities: []modality.Modality{modality.ModalityChat}, AllowedToolsets: []string{"toolset"},
		AllowedMCP: []string{"binding"}, CreatedAt: start,
	}
	must(t, "create policy", f.Store.CreatePolicy(t.Context(), policy))
	policies, err := f.Store.ListPolicies(t.Context(), f.ProjectID)
	must(t, "list policies", err)
	if len(policies) != 1 {
		t.Fatalf("policies = %+v", policies)
	}
	policies[0].CreatedAt = policies[0].CreatedAt.UTC()
	equal(t, "policy", policies[0], policy)
	policies, err = f.Store.ListPolicies(t.Context(), f.OtherProjectID)
	must(t, "list policies of another project", err)
	equal(t, "policies of another project", len(policies), 0)

	budget := store.Budget{
		ID: "budget", ProjectID: f.ProjectID, Name: "Budget", Mode: store.BudgetModeHard, LimitUSD: 1.25,
		LimitRequests: 10, LimitFileBytes: 1 << 40, LimitFileCount: 3, Window: "daily", CreatedAt: start,
	}
	must(t, "create budget", f.Store.CreateBudget(t.Context(), budget))
	budgets, err := f.Store.ListBudgets(t.Context(), f.ProjectID)
	must(t, "list budgets", err)
	if len(budgets) != 1 {
		t.Fatalf("budgets = %+v", budgets)
	}
	budgets[0].CreatedAt = budgets[0].CreatedAt.UTC()
	equal(t, "budget", budgets[0], budget)
}

func testTools(t *testing.T, f Fixture) {
	tool := store.ToolDefinition{
		ID: "tool", Name: "Tool", Description: "text", Implementation: "echo", InputSchema: `{"type":"object"}`, Enabled: true, CreatedAt: start,
	}
	must(t, "create tool", f.Store.CreateToolDefinition(t.Context(), tool))
	storedTool, err := f.Store.GetToolDefinition(t.Context(), tool.ID)
	must(t, "get tool", err)
	storedTool.CreatedAt = storedTool.CreatedAt.UTC()
	equal(t, "tool", *storedTool, tool)
	tools, err := f.Store.ListToolDefinitions(t.Context())
	must(t, "list tools", err)
	equal(t, "tools", len(tools), 1)
	sameName := tool
	sameName.ID = "other"
	wantError(t, "create tool with the same name", f.Store.CreateToolDefinition(t.Context(), sameName), store.ErrConflict)
	_, err = f.Store.GetToolDefinition(t.Context(), "unknown")
	wantError(t, "get unknown tool", err, store.ErrNotFound)

	toolset := store.Toolset{ID: "toolset", Name: "Toolset", Description: "text", ToolIDs: []string{tool.ID}, CreatedAt: start}
	must(t, "create toolset", f.Store.CreateToolset(t.Context(), toolset))
	storedToolset, err := f.Store.GetToolset(t.Context(), toolset.ID)
	must(t, "get toolset", err)
	storedToolset.CreatedAt = storedToolset.CreatedAt.UTC()
	equal(t, "toolset", *storedToolset, toolset)
	toolsets, err := f.Store.ListToolsets(t.Context())
	must(t, "list toolsets", err)
	equal(t, "toolsets", len(toolsets), 1)
	_, err = f.Store.GetToolset(t.Context(), "unknown")
	wantError(t, "get unknown toolset", err, store.ErrNotFound)

	local := store.MCPBinding{
		ID: "local", Name: "Local", Kind: store.MCPBindingKindLocalToolset, ToolsetID: toolset.ID, HeadersJSON: `{}`, Enabled: true, CreatedAt: start,
	}
	upstream := store.MCPBinding{
		ID: "upstream", Name: "Upstream", Kind: store.MCPBindingKindUpstreamProxy, UpstreamURL: "https://example.test",
		HeadersJSON: `{"X-Key":"1"}`, CreatedAt: after(time.Second),
	}
	for _, binding := range []store.MCPBinding{local, upstream} {
		must(t, "create binding", f.Store.CreateMCPBinding(t.Context(), binding))
		stored, err := f.Store.GetMCPBinding(t.Context(), binding.ID)
		must(t, "get binding", err)
		stored.CreatedAt = stored.CreatedAt.UTC()
		equal(t, "binding", *stored, binding)
	}
	bindings, err := f.Store.ListMCPBindings(t.Context())
	must(t, "list bindings", err)
	equal(t, "bindings", len(bindings), 2)
	_, err = f.Store.GetMCPBinding(t.Context(), "unknown")
	wantError(t, "get unknown binding", err, store.ErrNotFound)
}

// The store looks at its own clock for these keys.
func testIdempotencyKeys(t *testing.T, f Fixture) {
	now := time.Now().UTC().Truncate(time.Second)
	record := store.IdempotencyKey{
		Key: "key", Owner: "owner", Endpoint: "/v1/a", RequestHash: "hash", ResponseStatus: 201,
		ResponseBody: []byte("\x00\xff"), CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}
	put := func(record store.IdempotencyKey) {
		t.Helper()
		must(t, "store response", f.Store.PutIdempotencyKey(t.Context(), record))
	}
	check := func(key, owner, endpoint string) *store.IdempotencyKey {
		t.Helper()
		stored, found, err := f.Store.CheckIdempotencyKey(t.Context(), key, owner, endpoint)
		must(t, "look up key", err)
		if found != (stored != nil) {
			t.Fatalf("found = %v, record = %+v", found, stored)
		}
		return stored
	}
	put(record)
	second := record
	second.RequestHash = "other"
	put(second)
	stored := check("key", "owner", "/v1/a")
	if stored == nil {
		t.Fatal("the response is missing")
	}
	stored.CreatedAt, stored.ExpiresAt = stored.CreatedAt.UTC(), stored.ExpiresAt.UTC()
	equal(t, "response", *stored, record)
	if check("other", "owner", "/v1/a") != nil || check("key", "other", "/v1/a") != nil || check("key", "owner", "/v1/b") != nil {
		t.Fatal("a response was found under another key, owner, or endpoint")
	}

	expired := record
	expired.Key, expired.ExpiresAt = "expired", now.Add(-time.Second)
	put(expired)
	if check("expired", "owner", "/v1/a") != nil {
		t.Fatal("an expired response was found")
	}
	fresh := expired
	fresh.RequestHash, fresh.ExpiresAt = "fresh", now.Add(time.Hour)
	put(fresh)
	if stored := check("expired", "owner", "/v1/a"); stored == nil || stored.RequestHash != "fresh" {
		t.Fatalf("response for a key that had expired = %+v", stored)
	}
	equal(t, "stored keys", f.count(t, "idempotency_keys"), 2)
}
