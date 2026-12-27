package metrics

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestMetricsExcludeHighCardinalityIdentifiers(t *testing.T) {
	t.Parallel()

	const (
		tenantID  = "tenant-secret-7e6c"
		keyID     = "key-secret-4c3d"
		projectID = "project-secret-9a2b"
		modelID   = "tenant-secret/model-secret-1f8a"
		toolName  = "tool-secret-2b7d"
		bindingID = "binding-secret-6d5e"
	)

	recorder := NewRecorder()
	recorder.ObserveRequest(tenantID, toolName, "openai", http.StatusOK, time.Second, 25, 12, 4, "provider_reported", 0.01, "table")
	recorder.IncPricingLookup(modelID, "hit")
	recorder.IncRateLimit(keyID)
	recorder.IncBudgetDenial(projectID)
	recorder.IncFailover(tenantID, "openai", "anthropic")
	recorder.IncCacheEvent("hit-semantic", modelID)
	recorder.IncRequestCacheEvent(tenantID, "openai", "hit")
	recorder.IncToolInvocation(toolName)
	recorder.IncMCPRequest(bindingID, "ok")
	recorder.AddCacheSavings(modelID, 0.25)
	release := recorder.StartStream(modelID, toolName, modelID)
	defer release()

	response := httptest.NewRecorder()
	recorder.Handler().ServeHTTP(response, httptest.NewRequest("GET", "/metrics", nil))
	body := response.Body.String()

	for _, secret := range []string{tenantID, keyID, projectID, modelID, toolName, bindingID} {
		if strings.Contains(body, secret) {
			t.Fatalf("metrics output contains high-cardinality identifier %q:\n%s", secret, body)
		}
	}

	for _, expected := range []string{
		`polaris_rate_limit_hits_total{operation="unknown"} 1`,
		`polaris_budget_denials_total{operation="unknown"} 1`,
		`polaris_tool_invocations_total{operation="local_tool_call",status="unknown"} 1`,
		`polaris_mcp_requests_total{operation="unknown",status="ok"} 1`,
		`polaris_active_streams{modality="unknown",operation="unknown",provider="unknown"} 1`,
		"\ngo_goroutines ", "\nprocess_start_time_seconds ",
	} {
		if !strings.Contains(body, expected) {
			t.Fatalf("metrics output is missing %q:\n%s", expected, body)
		}
	}

	forbiddenLabels := map[string]struct{}{
		"binding":          {},
		"endpoint":         {},
		"from_model":       {},
		"interface_family": {},
		"key_id":           {},
		"model":            {},
		"project_id":       {},
		"to_model":         {},
		"tool":             {},
	}
	families, err := recorder.registry.Gather()
	if err != nil {
		t.Fatalf("gather metrics: %v", err)
	}
	for _, family := range families {
		for _, metric := range family.GetMetric() {
			for _, label := range metric.GetLabel() {
				if _, forbidden := forbiddenLabels[label.GetName()]; forbidden {
					t.Fatalf("metric %s exports forbidden label %q", family.GetName(), label.GetName())
				}
			}
		}
	}
}

func TestMetricLabelNormalizersAreClosedSets(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		got  string
		want string
	}{
		{name: "known operation", got: normalizeOperation("chat_completions"), want: "chat_completions"},
		{name: "operation alias", got: normalizeOperation("/v1/videos"), want: "videos"},
		{name: "unknown operation", got: normalizeOperation("tenant/supplied"), want: "unknown"},
		{name: "known modality", got: normalizeModality("chat"), want: "chat"},
		{name: "unknown modality", got: normalizeModality("tenant-modal"), want: "unknown"},
		{name: "known provider", got: normalizeProvider("OpenAI"), want: "openai"},
		{name: "model is not provider", got: normalizeProvider("openai/gpt-6.2-sol"), want: "unknown"},
		{name: "invalid status", got: normalizeHTTPStatus(999), want: "unknown"},
		{name: "unknown cache status", got: normalizeCacheStatus("tenant-cache"), want: "unknown"},
		{name: "unknown execution status", got: normalizeExecutionStatus("tenant-status"), want: "unknown"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if test.got != test.want {
				t.Fatalf("got %q, want %q", test.got, test.want)
			}
		})
	}
}
