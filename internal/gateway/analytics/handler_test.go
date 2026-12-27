package analytics

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/contracttest"
	"github.com/JiaCheng2004/Polaris/internal/gateway/endpoint"
	"github.com/JiaCheng2004/Polaris/internal/gateway/httputil"
	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/store"
	"github.com/gin-gonic/gin"
)

const project = "1c9a7e4f-7d2f-4b68-8e4b-1a4a2d3e5f60"

// reports answers with what a test sets and records what it is asked for.
type reports struct {
	err      error
	usage    store.UsageReport
	sums     map[string][]store.UsageSummaryRow // by dimension
	events   []store.AuditEvent
	calls    []string
	selected store.UsageFilter
	audited  store.AuditFilter
}

func (r *reports) GetUsage(_ context.Context, filter store.UsageFilter) (store.UsageReport, error) {
	r.calls, r.selected = append(r.calls, "by day"), filter
	return r.usage, r.err
}

func (r *reports) GetUsageByModel(_ context.Context, filter store.UsageFilter) (store.UsageReport, error) {
	r.calls, r.selected = append(r.calls, "by model"), filter
	return r.usage, r.err
}

func (r *reports) SummarizeUsage(_ context.Context, filter store.UsageFilter, dimension string) ([]store.UsageSummaryRow, error) {
	r.calls, r.selected = append(r.calls, "sum:"+dimension), filter
	if _, ok := r.sums[dimension]; !ok && r.err != nil {
		return nil, r.err
	}
	return r.sums[dimension], nil
}

func (r *reports) ListAuditEvents(_ context.Context, filter store.AuditFilter) ([]store.AuditEvent, error) {
	r.calls, r.audited = append(r.calls, "events"), filter
	return r.events, r.err
}

type gateway struct {
	t      *testing.T
	engine http.Handler
	routes http.Handler // without the check of the contract
	db     *reports
	who    middleware.AuthContext
}

// newGateway returns the reports of a gateway without projects; asProject changes that.
func newGateway(t *testing.T) *gateway {
	t.Helper()
	gin.SetMode(gin.TestMode)
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	g := &gateway{t: t, db: &reports{usage: store.UsageReport{CostSourceBreakdown: map[string]int64{}}}, who: middleware.AuthContext{Mode: "static", KeyID: "admin", IsAdmin: true}}
	h := New(g.db)
	engine := gin.New()
	engine.Use(func(c *gin.Context) { middleware.SetAuthContext(c, g.who) })
	engine.GET("/v1/usage", httputil.Handle(h.KeyUsage))
	engine.GET("/v1/admin/usage", httputil.Handle(h.Usage))
	engine.GET("/v1/admin/audit-events", httputil.Handle(h.AuditEvents))
	g.routes, g.engine = engine, contracttest.Handler(t, engine)
	return g
}

func (g *gateway) asProject() *gateway {
	g.who = middleware.AuthContext{Mode: "project", ProjectID: project, KeyID: "aaaaaaaabbbbbbbb", IsAdmin: true}
	return g
}

func (g *gateway) get(path string) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	g.engine.ServeHTTP(response, httptest.NewRequest("GET", path, nil))
	return response
}

func (g *gateway) want(path, document string) {
	g.t.Helper()
	response := g.get(path)
	var got, want any
	if err := json.Unmarshal([]byte(document), &want); err != nil {
		g.t.Fatal(err)
	}
	if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil || response.Code != 200 {
		g.t.Fatalf("GET %s = %d %s", path, response.Code, response.Body)
	}
	if left, right := indent(got), indent(want); left != right {
		g.t.Fatalf("GET %s =\n%s\nwant\n%s", path, left, right)
	}
}

func indent(value any) string {
	text, _ := json.MarshalIndent(value, "", "  ")
	return string(text)
}

func (g *gateway) refuses(path string, status int, code, param string) {
	g.t.Helper()
	response := g.get(path)
	var answer struct {
		Error struct{ Code, Param string }
	}
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil || response.Code != status || answer.Error.Code != code || answer.Error.Param != param {
		g.t.Errorf("GET %s = %d %s, want %d %q param %q", path, response.Code, response.Body, status, code, param)
	}
	if strings.Contains(response.Body.String(), "10.0.0.7") {
		g.t.Errorf("the answer tells about the database: %s", response.Body)
	}
}

const july = "from=2026-07-01T00:00:00Z&to=2026-07-08T02:00:00%2B02:00"

func TestKeyUsage(t *testing.T) {
	g := newGateway(t)
	g.db.usage = store.UsageReport{
		TotalRequests: 3, TotalTokens: 450, TotalCost: 0.25, CostSourceBreakdown: map[string]int64{"table": 2, "partial": 1},
		ByDay: []store.DailyUsage{{Date: "2026-07-02", Requests: 3, Tokens: 450, CostUSD: 0.25}},
	}
	g.want("/v1/usage?"+july, `{"from":"2026-07-01T00:00:00Z","to":"2026-07-08T00:00:00Z","total_requests":3,"total_tokens":450,"total_cost_usd":0.25,
		"cost_source_breakdown":{"partial":1,"table":2},"by_day":[{"date":"2026-07-02","requests":3,"tokens":450,"cost_usd":0.25}],"by_model":[]}`)
	if got := g.db.selected; got.KeyID != "admin" || got.ProjectID != "" || got.Model != "" || got.Modality != "" || !got.From.Equal(time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("filter = %+v", got)
	}

	g.db.usage = store.UsageReport{CostSourceBreakdown: map[string]int64{}, ByModel: []store.ModelUsage{{Model: "openai/a", Requests: 1}}}
	g.want("/v1/usage?group_by=model&model=openai/a&modality=chat&"+july, `{"from":"2026-07-01T00:00:00Z","to":"2026-07-08T00:00:00Z","total_requests":0,"total_tokens":0,
		"total_cost_usd":0,"cost_source_breakdown":{},"by_day":[],"by_model":[{"model":"openai/a","requests":1,"tokens":0,"cost_usd":0}]}`)
	if got := g.db.selected; got.KeyID != "admin" || got.Model != "openai/a" || got.Modality != modality.ModalityChat {
		t.Errorf("filter = %+v", got)
	}
	if want := []string{"by day", "by model"}; !slices.Equal(g.db.calls, want) {
		t.Errorf("calls = %v, want %v", g.db.calls, want)
	}

	// Nobody else's usage is visible, whatever the request says. (The contract has no
	// such parameters.)
	answer := httptest.NewRecorder()
	g.routes.ServeHTTP(answer, httptest.NewRequest("GET", "/v1/usage?key_id=other&project_id=other&scope=global", nil))
	if got := g.db.selected; answer.Code != 200 || got.KeyID != "admin" || got.ProjectID != "" {
		t.Errorf("status %d, filter = %+v", answer.Code, got)
	}
	g.who.KeyID = ""
	g.refuses("/v1/usage", 500, "internal_error", "")
}

func TestPeriod(t *testing.T) {
	g := newGateway(t)
	for _, path := range []string{"/v1/usage?", "/v1/admin/usage?"} {
		before := time.Now()
		g.get(path)
		from, to := *g.db.selected.From, *g.db.selected.To
		if to.Before(before) || to.After(time.Now()) || to.Sub(from) != 30*24*time.Hour || to.Location() != time.UTC {
			t.Errorf("%s reports from %v to %v", path, from, to)
		}
		// A report that ends in the past begins 30 days before its end.
		g.get(path + "to=2026-03-31T00:00:00Z")
		if from, to := *g.db.selected.From, *g.db.selected.To; !from.Equal(time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)) || !to.Equal(time.Date(2026, 3, 31, 0, 0, 0, 0, time.UTC)) {
			t.Errorf("%s reports from %v to %v", path, from, to)
		}
		if response := g.get(path + "to=0001-01-01T00:00:00Z"); response.Code != 200 || !json.Valid(response.Body.Bytes()) {
			t.Errorf("the first possible report = %d %s", response.Code, response.Body)
		}
		calls := len(g.db.calls)
		g.refuses(path+"from=2026-07-02T00:00:00Z&to=2026-07-01T00:00:00Z", 400, "invalid_range", "from")
		g.refuses(path+"from="+time.Now().Add(time.Hour).UTC().Format(time.RFC3339), 400, "invalid_range", "from")
		g.refuses(path+"from=today", 400, "invalid_from", "from")
		g.refuses(path+"to=2026-07-01", 400, "invalid_to", "to")
		g.refuses(path+"model=a%00", 400, "invalid_model", "model")
		g.refuses(path+"modality=smell", 400, "invalid_modality", "modality")
		g.refuses(path+"group_by=week", 400, "invalid_group_by", "group_by")
		if len(g.db.calls) != calls {
			t.Errorf("refused requests reached the store: %v", g.db.calls[calls:])
		}
	}
	g.refuses("/v1/usage?group_by=provider", 400, "invalid_group_by", "group_by")
}

func TestUsage(t *testing.T) {
	g := newGateway(t)
	g.db.sums = map[string][]store.UsageSummaryRow{
		"": {{
			Key: "total", Requests: 4, InputTokens: 40, OutputTokens: 30, CachedInputTokens: 20, CacheWriteTokens: 10, TotalTokens: 70,
			CostUSD: 0.5, Errors: 1, ProviderLatencySumMs: 800, TotalLatencySumMs: 1000,
		}},
		"status": {{Key: "200", Requests: 3}, {Key: "502", Requests: 1, Errors: 1}},
	}
	empty := `"input_tokens":0,"output_tokens":0,"cached_input_tokens":0,"cache_write_tokens":0,"total_tokens":0,"cost_usd":0,"avg_provider_latency_ms":0,"avg_total_latency_ms":0`
	g.want("/v1/admin/usage?group_by=status&"+july, `{"from":"2026-07-01T00:00:00Z","to":"2026-07-08T00:00:00Z","scope":"global","group_by":"status",
		"totals":{"key":"total","requests":4,"input_tokens":40,"output_tokens":30,"cached_input_tokens":20,"cache_write_tokens":10,"total_tokens":70,
			"cost_usd":0.5,"errors":1,"avg_provider_latency_ms":200,"avg_total_latency_ms":250},
		"rows":[{"key":"200","requests":3,"errors":0,`+empty+`},{"key":"502","requests":1,"errors":1,`+empty+`}]}`)

	g.db.sums = nil
	g.want("/v1/admin/usage?"+july, `{"from":"2026-07-01T00:00:00Z","to":"2026-07-08T00:00:00Z","scope":"global","group_by":"day",
		"totals":{"key":"total","requests":0,"errors":0,`+empty+`},"rows":[]}`)
	if want := []string{"sum:", "sum:status", "sum:", "sum:day"}; !slices.Equal(g.db.calls, want) {
		t.Errorf("calls = %v, want %v", g.db.calls, want)
	}
}

func TestUsageByProvider(t *testing.T) {
	g := newGateway(t)
	one := store.UsageSummaryRow{
		Requests: 2, InputTokens: 1, OutputTokens: 2, CachedInputTokens: 3, CacheWriteTokens: 4, TotalTokens: 5,
		CostUSD: 0.25, Errors: 1, ProviderLatencySumMs: 100, TotalLatencySumMs: 200,
	}
	with := func(key string, requests int64) store.UsageSummaryRow {
		one.Key, one.Requests = key, requests
		return one
	}
	g.db.sums = map[string][]store.UsageSummaryRow{"model": {
		with("openai/a", 2), with("xai/grok", 3), with("openai/b/c", 2), with("anthropic/a", 1), with("unknown", 1),
	}}
	var report struct{ Rows []row }
	if err := json.Unmarshal(g.get("/v1/admin/usage?group_by=provider").Body.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, row := range report.Rows {
		keys = append(keys, fmt.Sprint(row.Key, row.Requests))
	}
	if want := []string{"openai4", "xai3", "anthropic1", "unknown1"}; !slices.Equal(keys, want) {
		t.Fatalf("providers = %v, want %v", keys, want)
	}
	want := row{
		Key: "openai", Requests: 4, InputTokens: 2, OutputTokens: 4, CachedInputTokens: 6, CacheWriteTokens: 8, TotalTokens: 10,
		CostUSD: 0.5, Errors: 2, AvgProviderLatencyMs: 50, AvgTotalLatencyMs: 100,
	}
	if report.Rows[0] != want {
		t.Errorf("openai = %+v, want %+v", report.Rows[0], want)
	}
}

func TestUsageScopes(t *testing.T) {
	for _, test := range []struct {
		name    string
		project bool
		query   string
		scope   string
		want    store.UsageFilter
	}{
		{"everything", false, "", "global", store.UsageFilter{}},
		{"filters", false, "provider=openai&model=openai/a&key_id=k&project_id=p", "global", store.UsageFilter{Provider: "openai", Model: "openai/a", KeyID: "k", ProjectID: "p"}},
		{"a project", false, "scope=project&project_id=p", "project", store.UsageFilter{ProjectID: "p"}},
		{"a key", false, "scope=key&key_id=k", "key", store.UsageFilter{KeyID: "k"}},
		{"the own project", true, "", "project", store.UsageFilter{ProjectID: project}},
		{"the own project by name", true, "scope=project&project_id=" + project, "project", store.UsageFilter{ProjectID: project}},
		{"a key of the own project", true, "scope=key&key_id=k", "key", store.UsageFilter{KeyID: "k", ProjectID: project}},
	} {
		t.Run(test.name, func(t *testing.T) {
			g := newGateway(t)
			if test.project {
				g.asProject()
			}
			var report struct{ Scope string }
			response := g.get("/v1/admin/usage?" + test.query)
			if err := json.Unmarshal(response.Body.Bytes(), &report); err != nil || response.Code != 200 || report.Scope != test.scope {
				t.Fatalf("answer = %d %s, want the scope %q", response.Code, response.Body, test.scope)
			}
			g.db.selected.From, g.db.selected.To = nil, nil
			if g.db.selected != test.want {
				t.Errorf("filter = %+v, want %+v", g.db.selected, test.want)
			}
		})
	}

	g := newGateway(t)
	g.refuses("/v1/admin/usage?scope=project", 400, "missing_project_id", "project_id")
	g.refuses("/v1/admin/usage?scope=key", 400, "missing_key_id", "key_id")
	g.refuses("/v1/admin/usage?scope=team", 400, "invalid_scope", "scope")
	g.refuses("/v1/admin/usage?project_id=a%0Ab", 400, "invalid_project_id", "project_id")
	g.refuses("/v1/admin/usage?key_id=%FF", 400, "invalid_key_id", "key_id")
	g.refuses("/v1/admin/usage?provider=%00", 400, "invalid_provider", "provider")
	g.asProject()
	g.refuses("/v1/admin/usage?scope=global", 403, "cross_project_scope_forbidden", "scope")
	g.refuses("/v1/admin/usage?project_id=other", 403, "cross_project_scope_forbidden", "project_id")
	g.refuses("/v1/admin/usage?scope=key&key_id=k&project_id=other", 403, "cross_project_scope_forbidden", "project_id")
	if len(g.db.calls) != 0 {
		t.Errorf("refused requests reached the store: %v", g.db.calls)
	}
}

func TestAuditEvents(t *testing.T) {
	g := newGateway(t)
	g.want("/v1/admin/audit-events", `{"object":"list","data":[],"has_more":false}`)
	if g.db.audited != (store.AuditFilter{Limit: 26}) {
		t.Errorf("filter = %+v", g.db.audited)
	}

	at := time.Date(2026, 7, 11, 14, 0, 0, 123456000, time.FixedZone("", 7200))
	g.db.events = []store.AuditEvent{
		{ID: "event-3", ProjectID: "p", RequestID: "req", ActorKeyID: "k", Kind: "file.upload", ResourceType: "file", ResourceID: "f", MetadataJSON: "{}", CreatedAt: at},
		{ID: "event-2", Kind: "tool.created", ResourceType: "tool", ResourceID: "t", MetadataJSON: "{}", CreatedAt: at},
		{ID: "event-1", Kind: "tool.created", ResourceType: "tool", ResourceID: "s", MetadataJSON: "{}", CreatedAt: at},
	}
	cursor := endpoint.Cursor{CreatedAt: at, ID: "event-2"}.String()
	path := "/v1/admin/audit-events?limit=2&project_id=p&actor_key_id=k&kind=file.upload&resource_type=file&" + july
	g.want(path, `{"object":"list","has_more":true,"next_cursor":"`+cursor+`","data":[
		{"id":"event-3","project_id":"p","request_id":"req","actor_key_id":"k","kind":"file.upload","resource_type":"file","resource_id":"f","metadata_json":"{}","created_at":"2026-07-11T12:00:00.123456Z"},
		{"id":"event-2","project_id":"","request_id":"","actor_key_id":"","kind":"tool.created","resource_type":"tool","resource_id":"t","metadata_json":"{}","created_at":"2026-07-11T12:00:00.123456Z"}]}`)
	if got := g.db.audited; got.ProjectID != "p" || got.ActorKeyID != "k" || got.Kind != "file.upload" || got.ResourceType != "file" || got.Limit != 3 ||
		got.From == nil || got.To == nil || got.Before != nil {
		t.Errorf("filter = %+v", got)
	}

	// Two events of the same moment are told apart by their IDs.
	g.db.events = g.db.events[2:]
	response := g.get("/v1/admin/audit-events?limit=1&cursor=" + url.QueryEscape(cursor))
	if got := g.db.audited; response.Code != 200 || got.Before == nil || !got.Before.Equal(at) || got.BeforeID != "event-2" || got.Limit != 2 {
		t.Errorf("second page = %d %+v", response.Code, got)
	}
	if strings.Contains(response.Body.String(), "next_cursor") {
		t.Errorf("the last page names another one: %s", response.Body)
	}
}

func TestAuditEventsRefused(t *testing.T) {
	g := newGateway(t)
	for query, want := range map[string]string{
		"limit=0": "limit", "limit=101": "limit", "limit=all": "limit", "cursor=e30": "cursor", "from=x": "from", "to=x": "to",
		"kind=a%00b": "kind", "resource_type=%FF": "resource_type", "actor_key_id=1%0A1": "actor_key_id", "project_id=%7F": "project_id",
		"cursor=" + (endpoint.Cursor{CreatedAt: time.Now(), ID: "a\x00b"}).String(): "cursor",
	} {
		g.refuses("/v1/admin/audit-events?"+query, 400, "invalid_"+want, want)
	}
	g.refuses("/v1/admin/audit-events?"+strings.ReplaceAll(july, "to=2026", "to=2025"), 400, "invalid_range", "from")
	g.asProject().refuses("/v1/admin/audit-events?project_id=other", 403, "cross_project_scope_forbidden", "project_id")
	if len(g.db.calls) != 0 {
		t.Errorf("refused requests reached the store: %v", g.db.calls)
	}
	g.get("/v1/admin/audit-events")
	if g.db.audited.ProjectID != project {
		t.Errorf("administrators of a project see %+v", g.db.audited)
	}
}

func TestStoreOutage(t *testing.T) {
	g := newGateway(t)
	g.db.err = errors.New("connection refused to 10.0.0.7")
	for _, path := range []string{"/v1/usage", "/v1/usage?group_by=model", "/v1/admin/usage", "/v1/admin/audit-events"} {
		g.refuses(path, 503, "store_unavailable", "")
	}
	g.db.sums = map[string][]store.UsageSummaryRow{"": {{Key: "total"}}} // only the first query works
	g.refuses("/v1/admin/usage", 503, "store_unavailable", "")
	g.refuses("/v1/admin/usage?group_by=provider", 503, "store_unavailable", "")
}
