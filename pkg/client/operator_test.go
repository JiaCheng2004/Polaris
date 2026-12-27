package client

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestOperatorClient(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case http.MethodGet + " /v1/admin/usage":
			if r.URL.RawQuery != "from=2026-07-01T00%3A00%3A00Z&group_by=model&scope=project&to=2026-07-31T22%3A59%3A59.5Z" {
				t.Errorf("unexpected usage query %q", r.URL.RawQuery)
			}
			_, _ = w.Write([]byte(`{"from":"2026-07-01T00:00:00Z","to":"2026-08-01T00:00:00Z","scope":"project","group_by":"model","totals":{"key":"total","requests":1,"input_tokens":2,"output_tokens":3,"cached_input_tokens":0,"cache_write_tokens":0,"total_tokens":5,"cost_usd":0.01,"errors":0,"avg_provider_latency_ms":10,"avg_total_latency_ms":11},"rows":[]}`))
		case http.MethodGet + " /v1/admin/audit-events":
			if r.URL.RawQuery != "from=2026-07-01T00%3A00%3A00Z&kind=api_key.revoked&limit=10&to=2026-07-31T22%3A59%3A59.5Z" {
				t.Errorf("unexpected audit query %q", r.URL.RawQuery)
			}
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"audit_1","project_id":"project_1","actor_key_id":"key_1","kind":"api_key.revoked","resource_type":"api_key","resource_id":"key_2","metadata_json":"{}","created_at":"2026-07-11T12:00:00Z"}],"next_cursor":"next"}`))
		case http.MethodPost + " /v1/admin/cache/purge":
			_, _ = w.Write([]byte(`{"object":"cache.purge","purged":3}`))
		default:
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.String())
		}
	}))
	defer server.Close()

	client := newTestClient(t, server.URL)
	from := time.Date(2026, time.July, 1, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, time.July, 31, 23, 59, 59, 500e6, time.FixedZone("CET", 3600)) // half a second before midnight
	usage, err := client.GetAdminUsage(context.Background(), &AdminUsageParams{Scope: "project", GroupBy: "model", From: &from, To: &to})
	if err != nil || usage.Totals.TotalTokens != 5 {
		t.Fatalf("GetAdminUsage() = %#v, %v", usage, err)
	}
	events, err := client.ListAuditEvents(context.Background(), &ListAuditEventsParams{Kind: "api_key.revoked", Limit: 10, From: &from, To: &to})
	if err != nil || len(events.Data) != 1 || events.NextCursor != "next" {
		t.Fatalf("ListAuditEvents() = %#v, %v", events, err)
	}
	purged, err := client.PurgeSemanticCache(context.Background(), &CachePurgeRequest{Model: "openai/gpt-6.2-sol"})
	if err != nil || purged.Purged != 3 {
		t.Fatalf("PurgeSemanticCache() = %#v, %v", purged, err)
	}
}
