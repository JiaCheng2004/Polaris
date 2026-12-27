package storetest

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/store"
)

var telemetryTests = []test{
	{"RepeatedBatch", testRepeatedBatch},
	{"UnfitTelemetry", testUnfitTelemetry},
	{"AuditMetadataLimit", testAuditMetadataLimit},
	{"Usage", testUsage},
	{"UsageByDay", testUsageByDay},
	{"AuditEvents", testAuditEvents},
	{"TelemetryRetention", testTelemetryRetention},
}

func (f Fixture) log(t *testing.T, logs ...store.RequestLog) {
	t.Helper()
	must(t, "log requests", f.Store.LogRequestBatch(t.Context(), logs))
}

func (f Fixture) audit(t *testing.T, events ...store.AuditEvent) {
	t.Helper()
	must(t, "log audit events", f.Store.LogAuditEventBatch(t.Context(), events))
}

func (f Fixture) summarize(t *testing.T, filter store.UsageFilter, dimension string) []store.UsageSummaryRow {
	t.Helper()
	rows, err := f.Store.SummarizeUsage(t.Context(), filter, dimension)
	must(t, "summarize usage by "+dimension, err)
	return rows
}

// A writer repeats a batch when it does not know whether the first attempt
// arrived.
func testRepeatedBatch(t *testing.T, f Fixture) {
	logs := []store.RequestLog{{RequestID: "a"}, {RequestID: "b"}}
	events := []store.AuditEvent{{ResourceID: "a"}, {ResourceID: "b"}}
	for range 2 {
		f.log(t, logs...)
		f.audit(t, events...)
	}
	if logs[0].ID == "" || logs[0].CreatedAt.IsZero() || events[0].ID == "" || events[0].CreatedAt.IsZero() {
		t.Fatalf("the caller cannot repeat the batch: %+v, %+v", logs[0], events[0])
	}
	f.log(t, append(logs, store.RequestLog{RequestID: "c"})...)
	equal(t, "request logs", f.count(t, "request_logs"), 3)
	equal(t, "audit events", f.count(t, "audit_events"), 2)

	must(t, "log no requests", f.Store.LogRequestBatch(t.Context(), nil))
	must(t, "log no events", f.Store.LogAuditEventBatch(t.Context(), nil))
	must(t, "log one event", f.Store.LogAuditEvent(t.Context(), store.AuditEvent{ResourceID: "c"}))
	equal(t, "audit events", f.count(t, "audit_events"), 3)
}

// Clients and providers choose many of these values.
func testUnfitTelemetry(t *testing.T, f Fixture) {
	long, broken := strings.Repeat("x", 70_000), "a\x00b\xffc"
	f.log(t,
		store.RequestLog{RequestID: "before", KeyID: "key", Model: "openai/a", StatusCode: 200, TotalTokens: 1, CostNanos: 5},
		store.RequestLog{
			ID: long, RequestID: long, KeyID: long, Model: long, Modality: modality.Modality(long), InterfaceFamily: long,
			TokenSource: long, CacheStatus: long, FallbackModel: long, TraceID: long, Toolset: long, MCPBinding: long,
			CostSource: long, ErrorType: long, StatusCode: 100_000,
			ProviderLatencyMs: math.MaxInt64, TotalLatencyMs: math.MaxInt64, InputTokens: math.MaxInt64,
			OutputTokens: math.MaxInt64, TotalTokens: math.MaxInt64, CachedInputTokens: math.MaxInt64,
			CacheWrite5mTokens: math.MaxInt64, CacheWrite1hTokens: math.MaxInt64,
		},
		store.RequestLog{
			RequestID: broken, KeyID: broken, Model: broken, Modality: modality.Modality(broken), InterfaceFamily: broken,
			TokenSource: broken, CacheStatus: broken, FallbackModel: broken, TraceID: broken, Toolset: broken,
			MCPBinding: broken, CostSource: broken, ErrorType: broken, StatusCode: -1,
			ProviderLatencyMs: -1, TotalLatencyMs: -1, InputTokens: -1, OutputTokens: -1, TotalTokens: -1,
			CachedInputTokens: -1, CacheWrite5mTokens: -1, CacheWrite1hTokens: -1, CostNanos: -1,
		},
		store.RequestLog{},
		store.RequestLog{RequestID: "after", KeyID: "key", Model: "openai/a", StatusCode: 200, TotalTokens: 1, CostNanos: 5},
	)
	total := f.summarize(t, store.UsageFilter{}, "")[0]
	equal(t, "requests", total.Requests, 5)
	equal(t, "tokens", total.TotalTokens, math.MaxInt32+2)
	equal(t, "neighbours", f.summarize(t, store.UsageFilter{Model: "openai/a"}, "")[0].Requests, 2)
	equal(t, "cleaned model", len(f.summarize(t, store.UsageFilter{Model: "ab\uFFFDc"}, "model")), 1)
	equal(t, "cut model", len(f.summarize(t, store.UsageFilter{Model: long[:512]}, "model")), 1)

	metadata, err := json.Marshal(map[string]string{"mime_type": long, "size": "3"})
	must(t, "encode metadata", err)
	many, err := json.Marshal(map[string]any{"values": make([]int, 5000)})
	must(t, "encode metadata", err)
	f.audit(t,
		store.AuditEvent{ID: "1", ResourceID: "before", CreatedAt: after(0)},
		store.AuditEvent{ID: "2", ResourceID: "long", MetadataJSON: string(metadata), CreatedAt: after(1 * time.Second)},
		store.AuditEvent{ID: "3", ResourceID: "many", MetadataJSON: string(many), CreatedAt: after(2 * time.Second)},
		store.AuditEvent{ID: "4", ResourceID: "null", MetadataJSON: `{"name":"a\u0000b"}`, CreatedAt: after(3 * time.Second)},
		store.AuditEvent{ID: "5", ResourceID: "list", MetadataJSON: `[1]`, CreatedAt: after(4 * time.Second)},
		store.AuditEvent{ID: "6", ResourceID: "text", MetadataJSON: `{"broken`, CreatedAt: after(5 * time.Second)},
		store.AuditEvent{
			ID: "7", RequestID: long, ActorKeyID: long, Kind: long, ResourceType: long, ResourceID: long, CreatedAt: after(6 * time.Second),
		},
		store.AuditEvent{
			ID: "8", RequestID: broken, ActorKeyID: broken, Kind: broken, ResourceType: broken, ResourceID: broken, CreatedAt: after(7 * time.Second),
		},
	)
	events, err := f.Store.ListAuditEvents(t.Context(), store.AuditFilter{})
	must(t, "list audit events", err)
	equal(t, "audit events", len(events), 8)
	stored := map[string]string{}
	for _, event := range events {
		var object map[string]any
		must(t, "decode metadata of "+event.ID, json.Unmarshal([]byte(event.MetadataJSON), &object))
		compact, err := json.Marshal(object)
		must(t, "encode metadata of "+event.ID, err)
		stored[event.ID] = string(compact)
	}
	equal(t, "metadata", stored, map[string]string{
		"1": `{}`,
		"2": `{"mime_type":"` + long[:1024] + `","size":"3"}`,
		"3": `{"truncated":true}`,
		"4": `{"name":"ab"}`,
		"5": `{"truncated":true}`,
		"6": `{"truncated":true}`,
		"7": `{}`,
		"8": `{}`,
	})
}

func testUsage(t *testing.T, f Fixture) {
	day := after(24 * time.Hour)
	f.log(t,
		store.RequestLog{
			RequestID: "a", KeyID: "one", OrganizationID: f.OrganizationID, ProjectID: f.ProjectID, PrincipalID: f.PrincipalID,
			Model: "openai/large", Modality: modality.ModalityChat, InterfaceFamily: "interactions", TokenSource: "provider", CostSource: "catalog",
			InputTokens: 100, OutputTokens: 50, TotalTokens: 150, CachedInputTokens: 20, CacheWrite5mTokens: 10, CacheWrite1hTokens: 5,
			CostNanos: 1_500_000_000, StatusCode: 200, ProviderLatencyMs: 200, TotalLatencyMs: 250, CreatedAt: start,
		},
		store.RequestLog{
			RequestID: "b", KeyID: "one", Model: "openai/large", Modality: modality.ModalityChat, CostSource: "catalog",
			InputTokens: 10, TotalTokens: 10, CostNanos: 1, StatusCode: 500, ErrorType: "timeout",
			ProviderLatencyMs: 100, TotalLatencyMs: 120, CreatedAt: day,
		},
		store.RequestLog{
			RequestID: "c", KeyID: "two", Model: "openai-compatible/large", Modality: modality.ModalityAudio,
			InputTokens: 1, TotalTokens: 1, StatusCode: 101, CreatedAt: day,
		},
	)

	report, err := f.Store.GetUsage(t.Context(), store.UsageFilter{})
	must(t, "get usage", err)
	equal(t, "usage", report, store.UsageReport{
		TotalRequests: 3, TotalTokens: 161, TotalCost: 1.500000001,
		CostSourceBreakdown: map[string]int64{"catalog": 2, "unknown": 1},
		ByDay: []store.DailyUsage{
			{Date: "2026-03-04", Requests: 1, Tokens: 150, CostUSD: 1.5},
			{Date: "2026-03-05", Requests: 2, Tokens: 11, CostUSD: 0.000000001},
		},
	})
	report, err = f.Store.GetUsageByModel(t.Context(), store.UsageFilter{KeyID: "one"})
	must(t, "get usage by model", err)
	equal(t, "usage of one key", report, store.UsageReport{
		TotalRequests: 2, TotalTokens: 160, TotalCost: 1.500000001, CostSourceBreakdown: map[string]int64{"catalog": 2},
		ByModel: []store.ModelUsage{{Model: "openai/large", Requests: 2, Tokens: 160, CostUSD: 1.500000001}},
	})
	equal(t, "total", f.summarize(t, store.UsageFilter{}, ""), []store.UsageSummaryRow{{
		Key: "total", Requests: 3, InputTokens: 111, OutputTokens: 50, CachedInputTokens: 20, CacheWriteTokens: 15, TotalTokens: 161,
		CostUSD: 1.500000001, Errors: 1, ProviderLatencySumMs: 300, TotalLatencySumMs: 370,
	}})
	none := f.summarize(t, store.UsageFilter{KeyID: "unknown"}, "")
	equal(t, "total of no requests", none, []store.UsageSummaryRow{{Key: "total"}})

	for dimension, want := range map[string][]string{
		"day":              {"2026-03-04", "2026-03-05"},
		"model":            {"openai/large", "openai-compatible/large"},
		"modality":         {"chat", "audio"},
		"token_source":     {"unavailable", "provider"},
		"cost_source":      {"catalog", "unknown"},
		"status":           {"101", "200", "500"},
		"error_type":       {"none", "timeout"},
		"interface_family": {"unknown", "interactions"},
	} {
		var keys []string
		for _, row := range f.summarize(t, store.UsageFilter{}, dimension) {
			keys = append(keys, row.Key)
		}
		equal(t, "usage by "+dimension, keys, want)
	}
	if _, err := f.Store.SummarizeUsage(t.Context(), store.UsageFilter{}, "model; DROP TABLE request_logs"); err == nil {
		t.Fatal("an unknown dimension was accepted")
	}

	later := after(time.Hour)
	for name, selection := range map[string]struct {
		filter store.UsageFilter
		want   int64
	}{
		"project":  {store.UsageFilter{ProjectID: f.ProjectID}, 1},
		"key":      {store.UsageFilter{KeyID: "two"}, 1},
		"model":    {store.UsageFilter{Model: "openai/large"}, 2},
		"provider": {store.UsageFilter{Provider: "openai"}, 2},
		"modality": {store.UsageFilter{Modality: modality.ModalityAudio}, 1},
		"from":     {store.UsageFilter{From: &day}, 2},
		"to":       {store.UsageFilter{To: &day}, 1},
		"range":    {store.UsageFilter{From: &start, To: &later}, 1},
		"all":      {store.UsageFilter{KeyID: "one", Model: "openai/large", From: &day}, 1},
	} {
		equal(t, "requests selected by "+name, f.summarize(t, selection.filter, "")[0].Requests, selection.want)
	}
}

func testUsageByDay(t *testing.T, f Fixture) {
	west := time.FixedZone("west", -8*60*60)
	f.log(t, store.RequestLog{RequestID: "a", CreatedAt: time.Date(2026, time.January, 1, 20, 30, 0, 0, west)})
	report, err := f.Store.GetUsage(t.Context(), store.UsageFilter{})
	must(t, "get usage", err)
	if len(report.ByDay) != 1 || report.ByDay[0].Date != "2026-01-02" {
		t.Fatalf("days = %+v, want the UTC day", report.ByDay)
	}
	equal(t, "day", f.summarize(t, store.UsageFilter{}, "day")[0].Key, "2026-01-02")
}

// The database measures the metadata after it has formatted the object.
func testAuditMetadataLimit(t *testing.T, f Fixture) {
	encode := func(size int) string {
		texts := []string{}
		// The object is {"texts": [ ]}, and each text needs two quotes. All but
		// the last need a comma and a space.
		for left := size - len(`{"texts": []}`); left > 0; {
			length := min(left-2, 1000)
			texts = append(texts, strings.Repeat("x", length))
			left -= length + 4
		}
		encoded, err := json.Marshal(map[string][]string{"texts": texts})
		must(t, "encode metadata", err)
		return string(encoded)
	}
	largest, tooLarge := encode(8192), encode(8193)
	f.audit(t, store.AuditEvent{ID: "1", MetadataJSON: largest, CreatedAt: after(0)}, store.AuditEvent{ID: "2", MetadataJSON: tooLarge, CreatedAt: after(time.Second)})
	events, err := f.Store.ListAuditEvents(t.Context(), store.AuditFilter{})
	must(t, "list audit events", err)
	equal(t, "audit events", len(events), 2)
	equal(t, "too large metadata", strings.ReplaceAll(events[0].MetadataJSON, " ", ""), `{"truncated":true}`)
	equal(t, "largest metadata", strings.ReplaceAll(events[1].MetadataJSON, " ", ""), largest)
}

func testAuditEvents(t *testing.T, f Fixture) {
	f.audit(t,
		store.AuditEvent{
			ID: "1", OrganizationID: f.OrganizationID, ProjectID: f.ProjectID, RequestID: "request", ActorKeyID: "one",
			Kind: "file.created", ResourceType: "file", ResourceID: "a", MetadataJSON: `{"size":1}`, CreatedAt: start,
		},
		store.AuditEvent{ID: "2", ActorKeyID: "two", Kind: "file.deleted", ResourceType: "file", ResourceID: "b", CreatedAt: after(time.Minute)},
		store.AuditEvent{ID: "3", Kind: "tool.created", ResourceType: "tool", ResourceID: "c", CreatedAt: after(time.Minute)},
	)
	list := func(filter store.AuditFilter) []store.AuditEvent {
		events, err := f.Store.ListAuditEvents(t.Context(), filter)
		must(t, "list audit events", err)
		return events
	}
	oldest := list(store.AuditFilter{ActorKeyID: "one"})[0]
	oldest.CreatedAt = oldest.CreatedAt.UTC()
	oldest.MetadataJSON = strings.ReplaceAll(oldest.MetadataJSON, " ", "")
	equal(t, "event", oldest, store.AuditEvent{
		ID: "1", ProjectID: f.ProjectID, RequestID: "request", ActorKeyID: "one",
		Kind: "file.created", ResourceType: "file", ResourceID: "a", MetadataJSON: `{"size":1}`, CreatedAt: start,
	})

	minute := after(time.Minute)
	for name, selection := range map[string]struct {
		filter store.AuditFilter
		want   string
	}{
		"all":        {store.AuditFilter{}, "321"},
		"project":    {store.AuditFilter{ProjectID: f.ProjectID}, "1"},
		"key":        {store.AuditFilter{ActorKeyID: "two"}, "2"},
		"kind":       {store.AuditFilter{Kind: "tool.created"}, "3"},
		"resource":   {store.AuditFilter{ResourceType: "file"}, "21"},
		"from":       {store.AuditFilter{From: &minute}, "32"},
		"to":         {store.AuditFilter{To: &minute}, "1"},
		"page":       {store.AuditFilter{Limit: 1}, "3"},
		"next page":  {store.AuditFilter{Limit: 1, Before: &minute, BeforeID: "3"}, "2"},
		"third page": {store.AuditFilter{Limit: 1, Before: &minute, BeforeID: "2"}, "1"},
	} {
		var ids strings.Builder
		for _, event := range list(selection.filter) {
			ids.WriteString(event.ID)
		}
		equal(t, "events selected by "+name, ids.String(), selection.want)
	}
}

func testTelemetryRetention(t *testing.T, f Fixture) {
	for _, age := range []time.Duration{0, time.Second, 2 * time.Second, time.Hour, 2 * time.Hour} {
		f.log(t, store.RequestLog{RequestID: "a", CreatedAt: after(age)})
		f.audit(t, store.AuditEvent{ResourceID: "a", CreatedAt: after(age)})
	}
	for _, want := range []int64{2, 1, 0} {
		purged, err := f.Store.PurgeRequestLogs(t.Context(), after(time.Hour), 2)
		must(t, "purge request logs", err)
		equal(t, "purged request logs", purged, want)
	}
	equal(t, "audit events", f.count(t, "audit_events"), 5)
	for _, want := range []int64{2, 1, 0} {
		purged, err := f.Store.PurgeAuditEvents(t.Context(), after(time.Hour), 2)
		must(t, "purge audit events", err)
		equal(t, "purged audit events", purged, want)
	}
	equal(t, "request logs", f.count(t, "request_logs"), 2)
	equal(t, "audit events", f.count(t, "audit_events"), 2)
}
