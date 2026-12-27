package projects

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/durable/budget"
)

const monthly = "4fcd0a72-a052-4e9b-9b7e-4d7d506182a3"

func TestCreateBudget(t *testing.T) {
	g := newGateway(t)
	response := g.do("POST", "/v1/budgets", `{"name":" Monthly ","limit_nanos":"9223372036854775807","window":"monthly"}`)
	var created policy
	if err := json.Unmarshal(response.Body.Bytes(), &created); err != nil || response.Code != 201 {
		t.Fatalf("answer = %d %s", response.Code, response.Body)
	}
	g.want(response, 201, `{"id":"`+created.ID+`","organization_id":"`+organization+`","project_id":"`+project+`","name":"Monthly","limit_nanos":"9223372036854775807",
		"currency":"USD","window":"monthly","version":1,"created_at":"`+created.CreatedAt.Format(time.RFC3339Nano)+`"}`)
	if stored := g.db.policy; stored.ID != created.ID || stored.LimitNanos != 9223372036854775807 || stored.OrganizationID != organization || stored.ProjectID != project ||
		stored.WindowKind != budget.WindowMonthly || !stored.CreatedAt.Equal(created.CreatedAt) {
		t.Errorf("stored = %+v", stored)
	}
	if got := indentless(g.audited("hard_budget.created", "hard_budget", created.ID)); got != `{"limit_nanos":"9223372036854775807","name":"Monthly","version":1,"window":"monthly"}` {
		t.Errorf("metadata = %s", got)
	}
	if again := g.do("POST", "/v1/budgets", `{"name":" Monthly ","limit_nanos":"9223372036854775807","window":"monthly"}`); again.Body.String() != response.Body.String() || len(g.db.calls) != 1 {
		t.Errorf("repeated request = %d %s after %v", again.Code, again.Body, g.db.calls)
	}
}

func TestBudgetTerms(t *testing.T) {
	g := newGateway(t)
	for _, limit := range []string{"", "0", "-1", "+5", "05", "1.5", "1e9", " 5", "5 ", "９", "9223372036854775808"} {
		g.refuses(g.do("POST", "/v1/budgets", `{"name":"b","limit_nanos":"`+limit+`","window":"daily"}`), 400, "invalid_limit_nanos", "limit_nanos")
	}
	for body, want := range map[string][2]string{
		`{"limit_nanos":"5","window":"daily"}`:                               {"invalid_name", "name"},
		`{"name":"b","window":"daily"}`:                                      {"invalid_limit_nanos", "limit_nanos"},
		`{"name":"b","limit_nanos":5,"window":"daily"}`:                      {"invalid_json", "limit_nanos"},
		`{"name":"b","limit_nanos":"5"}`:                                     {"invalid_window", "window"},
		`{"name":"b","limit_nanos":"5","window":"Daily"}`:                    {"invalid_window", "window"},
		`{"name":"b","limit_nanos":"5","window":"daily","limit_usd":1}`:      {"invalid_json", "limit_usd"},
		`{"name":"b","limit_nanos":"5","window":"daily"`:                     {"invalid_json", ""},
		`{"name":"b","limit_nanos":"5","window":"daily","window":"monthly"}`: {"invalid_json", "window"},
	} {
		g.refuses(g.do("POST", "/v1/budgets", body), 400, want[0], want[1])
	}
	if len(g.db.calls) != 0 {
		t.Errorf("refused requests reached the database: %v", g.db.calls)
	}
	g.failures("POST", "/v1/budgets", `{"name":"b","limit_nanos":"5","window":"daily"}`, map[error]refusal{
		budget.ErrQuotaExceeded: {409, "project_resource_quota_exceeded", ""},
		budget.ErrNotFound:      {404, "resource_not_found", ""},
	})
}

func TestListBudgets(t *testing.T) {
	g := newGateway(t)
	g.want(g.do("GET", "/v1/budgets", ""), 200, `{"object":"list","data":[]}`)
	start := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	g.db.policies = []budget.PolicyUsage{{
		Policy:      budget.Policy{ID: monthly, OrganizationID: organization, ProjectID: project, Name: "Monthly", LimitNanos: 10, WindowKind: budget.WindowMonthly, Version: 2, CreatedAt: start},
		WindowStart: start.In(time.FixedZone("", 3600)), WindowEnd: start.AddDate(0, 1, 0), SpentNanos: 7, ReservedNanos: 1, RemainingNanos: 2,
	}}
	g.want(g.do("GET", "/v1/budgets", ""), 200, `{"object":"list","data":[{"id":"`+monthly+`","organization_id":"`+organization+`","project_id":"`+project+`","name":"Monthly",
		"limit_nanos":"10","currency":"USD","window":"monthly","version":2,"created_at":"2026-07-01T00:00:00Z",
		"usage":{"window_start":"2026-07-01T00:00:00Z","window_end":"2026-08-01T00:00:00Z","spent_nanos":"7","reserved_nanos":"1","remaining_nanos":"2"}}]}`)
	g.failures("GET", "/v1/budgets", "", map[error]refusal{})
}

func TestUpdateBudget(t *testing.T) {
	g := newGateway(t)
	body := `{"name":"Bigger","limit_nanos":"20","window":"monthly","expected_version":1}`
	response := g.do("PATCH", "/v1/budgets/"+strings.ToUpper(monthly), body)
	var updated policy
	if err := json.Unmarshal(response.Body.Bytes(), &updated); err != nil || response.Code != 200 {
		t.Fatalf("answer = %d %s", response.Code, response.Body)
	}
	if updated.ID != monthly || updated.Name != "Bigger" || updated.LimitNanos != 20 || updated.Version != 2 || updated.Usage != nil {
		t.Errorf("updated = %+v", updated)
	}
	if want := []string{"update budget " + monthly + " version 1"}; !slices.Equal(g.db.calls, want) {
		t.Errorf("calls = %v, want %v", g.db.calls, want)
	}
	if got := indentless(g.audited("hard_budget.updated", "hard_budget", monthly)); got != `{"expected_version":1,"limit_nanos":"20","name":"Bigger","window":"monthly"}` {
		t.Errorf("metadata = %s", got)
	}

	g.db.events = nil
	g.failures("PATCH", "/v1/budgets/"+monthly, body, map[error]refusal{
		budget.ErrWindowChange: {400, "budget_window_immutable", "window"},
		budget.ErrConflict:     {409, "resource_conflict", "expected_version"},
		budget.ErrNotFound:     {404, "resource_not_found", ""},
	})
	calls := len(g.db.calls)
	g.refuses(g.do("PATCH", "/v1/budgets/monthly", body), 400, "invalid_budget_id", "id")
	for body, want := range map[string][2]string{
		`{"name":"b","limit_nanos":"5","window":"daily"}`:                                       {"invalid_version", "expected_version"},
		`{"name":"b","limit_nanos":"5","window":"daily","expected_version":0}`:                  {"invalid_version", "expected_version"},
		`{"name":"b","limit_nanos":"5","window":"daily","expected_version":"1"}`:                {"invalid_json", "expected_version"},
		`{"name":"b","limit_nanos":"5","expected_version":1}`:                                   {"invalid_window", "window"},
		`{"name":"b","limit_nanos":"5","window":"daily","expected_version":1,"replaces_id":""}`: {"invalid_json", "replaces_id"},
	} {
		g.refuses(g.do("PATCH", "/v1/budgets/"+monthly, body), 400, want[0], want[1])
	}
	if len(g.db.calls) != calls {
		t.Errorf("refused requests reached the database: %v", g.db.calls[calls:])
	}
}

func TestArchiveBudget(t *testing.T) {
	g := newGateway(t)
	if response := g.do("DELETE", "/v1/budgets/"+monthly+"?expected_version=1", ""); response.Code != 204 {
		t.Fatalf("answer = %d %s", response.Code, response.Body)
	}
	if want := []string{"archive budget " + organization + "/" + project + "/" + monthly + " version 1"}; !slices.Equal(g.db.calls, want) {
		t.Errorf("calls = %v, want %v", g.db.calls, want)
	}
	if got := indentless(g.audited("hard_budget.archived", "hard_budget", monthly)); got != `{"expected_version":1}` {
		t.Errorf("metadata = %s", got)
	}
	for _, query := range []string{"", "?expected_version=0", "?expected_version=new", "?expected_version=-1"} {
		g.refuses(g.do("DELETE", "/v1/budgets/"+monthly+query, ""), 400, "invalid_version", "expected_version")
	}
	g.refuses(g.do("DELETE", "/v1/budgets/%00?expected_version=1", ""), 400, "invalid_budget_id", "id")
	g.db.events = nil
	g.failures("DELETE", "/v1/budgets/"+monthly+"?expected_version=1", "", map[error]refusal{
		budget.ErrConflict: {409, "resource_conflict", "expected_version"},
		budget.ErrNotFound: {404, "resource_not_found", ""},
	})
}
