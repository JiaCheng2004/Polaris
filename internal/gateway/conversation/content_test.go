package conversation

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/config"
	durablebudget "github.com/JiaCheng2004/Polaris/internal/durable/budget"
	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/gin-gonic/gin"
)

// Files that were uploaded to Polaris go to a provider in the form that it accepts.
func TestUploadedFiles(t *testing.T) {
	const pixel = "\x89PNG\r\n\x1a\nimage"
	const uploaded = `{"id":"file_up","type":"file","filename":"name","mime_type":"text/plain","size_bytes":5,"created_at":"2026-05-06T00:00:00Z"}`
	attach := func(path, model, id string) string {
		switch path {
		case chatPath:
			return `{"model":"` + model + `","messages":[{"role":"user","content":[{"type":"text","text":"What is this?"},{"type":"file","file":{"file_id":"` + id + `"}}]}]}`
		case responsesPath:
			return `{"model":"` + model + `","input":[{"role":"user","content":[{"type":"input_file","file_id":"` + id + `"}]}]}`
		case messagesPath:
			return `{"model":"` + model + `","max_tokens":9,"messages":[{"role":"user","content":[{"type":"document","source":{"type":"file","file_id":"` + id + `"}}]}]}`
		default:
			return `{"protocol_version":"v1","model":"` + model + `","input":[{"id":"i1","type":"message","message":{"role":"user","content":[{"type":"input_file","blob":{"source":"file","file_id":"` + id + `"}}]}}],"output":{"modalities":["text"]}}`
		}
	}
	setUp := func(t *testing.T) *gateway {
		g := newGateway(t, fallback(anthropicModel, xaiModel))
		g.files.add("pl_file_image", "project", "image/png", pixel)
		g.files.add("pl_file_text", "project", "text/plain", "Hello")
		g.files.add("pl_file_other", "another project", "text/plain", "secret")
		g.xai.answers(completion("pong"))
		return g
	}

	for _, path := range []string{chatPath, responsesPath, messagesPath, interactionsPath} {
		t.Run(path, func(t *testing.T) {
			g := setUp(t)
			document(t, g.post(path, attach(path, grok, "pl_file_text")), http.StatusOK)
			if sent := g.xai.last(t).raw; !strings.Contains(sent, "data:text/plain;base64,"+base64.StdEncoding.EncodeToString([]byte("Hello"))) || strings.Contains(sent, "pl_file") {
				t.Errorf("xAI got %s", sent)
			}
			wantRefusal(t, g.post(path, attach(path, grok, "pl_file_other")), http.StatusNotFound, "file_not_found")
			refusal := wantRefusal(t, g.post(path, attach(path, grok, "file-abc123")), http.StatusBadRequest, "invalid_file_id")
			if !strings.Contains(fmt.Sprint(refusal["message"]), "Polaris") {
				t.Errorf("error = %v", refusal)
			}
			g.wantCalls(0, 0, 1)
		})
	}

	// Projects share the accounts at the providers, so the file could be another project's.
	t.Run("nested IDs of a provider", func(t *testing.T) {
		image := `{"type":"image","source":{"type":"file","file_id":"file_1"}}`
		result := func(blocks string) string {
			return `{"model":"claude","max_tokens":9,"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"a","content":[` + blocks + `]}]}]}`
		}
		output := func(parts string) string {
			return `{"model":"` + assistant + `","input":[{"type":"function_call_output","call_id":"a","output":[` + parts + `]}]}`
		}
		for name, test := range map[string]struct{ path, body string }{
			"image in a result":       {messagesPath, result(image)},
			"document in a result":    {messagesPath, result(`{"type":"text","text":"a"},{"type":"document","source":{"type":"file","file_id":"file_1"}}`)},
			"document in a document":  {messagesPath, result(`{"type":"document","source":{"type":"content","content":[` + image + `]}}`)},
			"document of a message":   {messagesPath, `{"model":"claude","max_tokens":9,"messages":[{"role":"user","content":[{"type":"document","source":{"type":"content","content":[` + image + `]}}]}]}`},
			"image in a found result": {messagesPath, result(`{"type":"search_result","source":"s","title":"t","content":[` + image + `]}`)},
			"file in an output":       {responsesPath, output(`{"type":"input_file","file_id":"file_1"}`)},
			"image in an output":      {responsesPath, output(`{"type":"input_text","text":"a"},{"type":"input_image","file_id":"file_1"}`)},
		} {
			g := setUp(t)
			if refusal := wantRefusal(t, g.post(test.path, test.body), http.StatusBadRequest, "invalid_file_id"); refusal["param"] != "messages.content.file.file_id" {
				t.Errorf("%s: %v", name, refusal)
			}
			g.wantCalls(0, 0, 0)
		}
	})

	t.Run("addresses in the storage of the operator", func(t *testing.T) {
		const address = "gs://bucket/private.png"
		for name, test := range map[string]struct{ path, body, param string }{
			"image, chat": {chatPath, `{"model":"grok","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"` + address + `"}}]}]}`, "image_url"},
			"file, chat":  {chatPath, `{"model":"grok","messages":[{"role":"user","content":[{"type":"file","file":{"url":"` + address + `"}}]}]}`, "file.url"},
			"image, responses": {responsesPath, `{"model":"` + assistant + `","input":[{"role":"user","content":[{"type":"input_image","image_url":"` + address + `"}]}]}`,
				"image_url"},
			"file, responses": {responsesPath, `{"model":"` + assistant + `","input":[{"role":"user","content":[{"type":"input_file","file_url":"` + address + `"}]}]}`, "file.url"},
			"image, messages": {messagesPath, `{"model":"claude","max_tokens":9,"messages":[{"role":"user","content":[{"type":"image","source":{"type":"url","url":"` + address + `"}}]}]}`,
				"image_url"},
			"image in a result, messages": {messagesPath, `{"model":"claude","max_tokens":9,"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"a","content":[
				{"type":"image","source":{"type":"url","url":"` + address + `"}}]}]}]}`, "image_url"},
		} {
			g := setUp(t)
			if refusal := wantRefusal(t, g.post(test.path, test.body), http.StatusBadRequest, "media_url_not_allowed"); refusal["param"] != "messages.content."+test.param {
				t.Errorf("%s: %v", name, refusal)
			}
			g.wantCalls(0, 0, 0)
		}
	})

	t.Run("as an image", func(t *testing.T) {
		g := setUp(t)
		document(t, g.post(chatPath, attach(chatPath, grok, "pl_file_image")), http.StatusOK)
		part := at(g.xai.last(t).body, "messages", 0, "content", 1)
		if at(part, "type") != "image_url" || at(part, "image_url", "url") != "data:image/png;base64,"+base64.StdEncoding.EncodeToString([]byte(pixel)) {
			t.Errorf("xAI got %s", pretty(part))
		}
	})

	t.Run("at the provider", func(t *testing.T) {
		g := setUp(t)
		g.anthropic.answers(sends(uploaded), anthropicMessageOf("pong"))
		for range 2 {
			if model := document(t, g.post(chatPath, attach(chatPath, claude, "pl_file_text")), http.StatusOK)["model"]; model != anthropicModel {
				t.Fatalf("%v answered", model)
			}
		}
		var paths []string
		for _, call := range g.anthropic.calls() {
			paths = append(paths, call.path)
		}
		if !slices.Equal(paths, []string{"/v1/files", "/v1/messages", "/v1/messages"}) {
			t.Errorf("Anthropic got %q; the file has to be uploaded once", paths)
		}
		if source := at(g.anthropic.last(t).body, "messages", 0, "content", 1, "source"); at(source, "file_id") != "file_up" {
			t.Errorf("Anthropic got %s", g.anthropic.last(t).raw)
		}
	})

	t.Run("an image at the provider", func(t *testing.T) {
		g := setUp(t)
		g.anthropic.answers(sends(strings.Replace(uploaded, "text/plain", "image/png", 1)), anthropicMessageOf("pong"))
		document(t, g.post(chatPath, attach(chatPath, claude, "pl_file_image")), http.StatusOK)
		if block := at(g.anthropic.last(t).body, "messages", 0, "content", 1); at(block, "type") != "image" || at(block, "source", "file_id") != "file_up" {
			t.Errorf("Anthropic got %s", g.anthropic.last(t).raw)
		}
	})

	t.Run("only once the budget allows it", func(t *testing.T) {
		g := newGateway(t, func(cfg *config.Config) {
			cfg.Auth.Mode = config.AuthModeProject
			cfg.ControlPlane.Admission.DefaultReservationNanos = 777
		})
		g.files.add("pl_file_text", "project", "text/plain", "Hello")
		g.anthropic.answers(fails(500, "down"))
		wantRefusal(t, g.post(chatPath, attach(chatPath, claude, "pl_file_text")), http.StatusBadGateway, "materialization_failed")
		if b := g.budget; b.dispatched != 0 || b.released != 1 || len(b.settled) != 0 {
			t.Errorf("an upload used the budget: %+v", b)
		}

		g.anthropic.answers()
		g.budget.refusal = durablebudget.ErrBudgetExceeded
		wantRefusal(t, g.post(chatPath, attach(chatPath, claude, "pl_file_text")), http.StatusTooManyRequests, "budget_exceeded")
		g.wantCalls(0, 0, 0)
	})

	t.Run("a fallback gets it in its own form", func(t *testing.T) {
		g := setUp(t)
		g.anthropic.answers(sends(uploaded), fails(529, "down"))
		document(t, g.post(chatPath, attach(chatPath, claude, "pl_file_text")), http.StatusOK)
		if sent := g.xai.last(t).raw; !strings.Contains(sent, "data:text/plain;base64,") || strings.Contains(sent, "file_up") {
			t.Errorf("xAI got %s", sent)
		}
	})
}

func withSemanticCache(cfg *config.Config) {
	cfg.Cache.ResponseCache = config.ResponseCache{
		Enabled: true, TTL: time.Minute, SimilarityThreshold: 0.95, MaxEntriesPerModel: 10,
		Semantic: config.SemanticCacheConfig{Enabled: true, EmbeddingModel: "openai/embed-test", MaxTurns: 2, MaxTemperature: 0.2},
	}
}

func embedding(x, y string) http.HandlerFunc {
	return sends(`{"object":"list","model":"embed-test","data":[{"object":"embedding","index":0,"embedding":[` + x + `,` + y + `]}],"usage":{"prompt_tokens":1,"total_tokens":1}}`)
}

func TestSemanticCache(t *testing.T) {
	question := func(text, members string) string {
		return `{"model":"grok","temperature":0,"messages":[{"role":"user","content":"` + text + `"}]` + members + `}`
	}
	g := newGateway(t, both(withSemanticCache, guarded(policy("request", "redact", ""))))
	g.prices(perToken(0.001))
	wantCache := func(response interface{ Header() http.Header }, want string) {
		t.Helper()
		if got := response.Header().Get("X-Polaris-Cache"); got != want {
			t.Errorf("X-Polaris-Cache = %q, want %q", got, want)
		}
	}
	g.openai.answers(embedding("1", "0"))
	g.xai.answers(completion("Paris"))
	first := g.post(chatPath, question("Capital of France?", ""))
	document(t, first, http.StatusOK)
	wantCache(first, "miss")

	g.openai.answers(embedding("0.999", "0.01"))
	second := g.post(chatPath, question("France's capital?", ""))
	wantCache(second, "hit-semantic")
	if second.Body.String() != first.Body.String() || second.Header().Get("X-Polaris-Resolved-Model") != xaiModel {
		t.Errorf("answer = %s", second.Body)
	}
	g.wantCalls(1, 0, 1)
	if !g.metric(`polaris_semcache_savings_usd_total{provider="xai"} 0.012`) {
		t.Error("the savings are not counted")
	}
	if outcome := g.reported(); outcome.CacheStatus != "hit-semantic" || outcome.PromptTokens != 9 || outcome.UsageComplete || outcome.StatusCode != 200 || outcome.Model != xaiModel {
		t.Errorf("outcome = %+v", outcome)
	}

	g.openai.answers(embedding("0", "1"))
	third := g.post(chatPath, question("Capital of Spain?", ""))
	document(t, third, http.StatusOK)
	wantCache(third, "miss")

	g.openai.answers(embedding("-1", "0"))
	document(t, g.post(chatPath, question("Who is ann@example.com?", "")), http.StatusOK)
	if sent := g.openai.last(t).raw; strings.Contains(sent, "ann@") {
		t.Errorf("the embedding model got %s, which the guardrail redacts", sent)
	}

	for name, body := range map[string]string{
		"stream":         question("Capital of France?", `,"stream":true`),
		"no temperature": ask(chatPath, grok, ""),
		"tools":          question("Capital of France?", `,"tools":[{"type":"function","function":{"name":"f"}}]`),
	} {
		g.xai.answers(completion("Paris"))
		if name == "stream" {
			g.xai.answers(completionStream("Paris"))
		}
		response := g.post(chatPath, body)
		if response.Code != http.StatusOK {
			t.Fatalf("%s: %s", name, response.Body)
		}
		wantCache(response, "bypass")
	}
	g.xai.answers(completion("Paris"))
	wantCache(g.post(responsesPath, ask(responsesPath, grok, `"temperature":0`)), "bypass")

	g.openai.answers(fails(500, "down")) // the cache is no reason not to answer
	response := g.post(chatPath, question("Capital of Italy?", ""))
	document(t, response, http.StatusOK)

	g.auth.ProjectID = "another"
	g.openai.answers(embedding("1", "0"))
	other := g.post(chatPath, question("Capital of France?", ""))
	wantCache(other, "miss")
	g.auth.ProjectID = "project"

	purge := g.post("/v1/admin/cache/purge", `{"project":"project"}`)
	if body := document(t, purge, http.StatusOK); body["object"] != "cache.purge" || body["purged"] != 3.0 {
		t.Errorf("purge = %s", purge.Body)
	}
	g.openai.answers(embedding("1", "0"))
	wantCache(g.post(chatPath, question("Capital of France?", "")), "miss")
	wantRefusal(t, g.post("/v1/admin/cache/purge", `{"projekt":"a"}`), http.StatusBadRequest, "invalid_json")
	document(t, g.post("/v1/admin/cache/purge", ""), http.StatusOK)

	g.auth.Mode = string(config.AuthModeProject)
	wantRefusal(t, g.post("/v1/admin/cache/purge", `{"project":"another"}`), http.StatusForbidden, "cross_project_scope_forbidden")
	document(t, g.post(chatPath, question("Capital of France?", "")), http.StatusOK)
	g.auth.ProjectID = "another"
	document(t, g.post(chatPath, question("Capital of France?", "")), http.StatusOK)
	if body := document(t, g.post("/v1/admin/cache/purge", `{"project":"another"}`), http.StatusOK); body["purged"] != 1.0 {
		t.Errorf("an administrator of one project purged %v entries", body["purged"])
	}
}

// An answer that a fallback gave is not the answer of the model that was asked.
func TestSemanticCacheKeepsOnlyTheAnswersOfTheFirstModel(t *testing.T) {
	g := newGateway(t, both(fallback(xaiModel, anthropicModel), withSemanticCache))
	g.openai.answers(embedding("1", "0"))
	g.xai.answers(fails(500, "down"))
	g.anthropic.answers(anthropicMessageOf("pong"))
	for range 2 {
		response := g.post(chatPath, ask(chatPath, grok, `"temperature":0`))
		document(t, response, http.StatusOK)
		if got := response.Header().Get("X-Polaris-Cache"); got != "miss" {
			t.Errorf("X-Polaris-Cache = %q", got)
		}
	}
	g.wantCalls(2, 2, 2)
}

func TestSemanticCacheKeepsOnlyWholeAnswers(t *testing.T) {
	const good = `{"index":0,"message":{"role":"assistant","content":"The capital is Paris."},"finish_reason":"stop"}`
	for name, choices := range map[string]string{
		"cut off":       `{"index":0,"message":{"role":"assistant","content":"The capital is"},"finish_reason":"length"}`,
		"filtered":      `{"index":0,"message":{"role":"assistant","content":""},"finish_reason":"content_filter"}`,
		"refusal":       `{"index":0,"message":{"role":"assistant","content":null,"refusal":"I cannot help."},"finish_reason":"stop"}`,
		"second choice": good + `,{"index":1,"message":{"role":"assistant","content":"The"},"finish_reason":"length"}`,
		"":              good,
	} {
		g := newGateway(t, withSemanticCache)
		g.openai.answers(embedding("1", "0"))
		g.xai.answers(completionOf(choices))
		for index, want := range []string{"miss", map[bool]string{true: "hit-semantic", false: "miss"}[name == ""]} {
			response := g.post(chatPath, ask(chatPath, grok, `"temperature":0`))
			document(t, response, http.StatusOK)
			if got := response.Header().Get("X-Polaris-Cache"); got != want {
				t.Errorf("%s, request %d: X-Polaris-Cache = %q, want %q", name, index, got, want)
			}
		}
	}
}

func TestCountTokens(t *testing.T) {
	const path = "/v1/tokens/count"
	g := newGateway(t, nil)
	g.anthropic.answers(sends(`{"input_tokens":41}`))
	for name, body := range map[string]string{
		"messages": `{"model":"claude","messages":[{"role":"user","content":"ping"}],"requested_interface":"messages","max_output_tokens":7}`,
		"input":    `{"model":"claude","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"ping"}]}],"max_output_tokens":7}`,
		"tools":    `{"model":"claude","input":"ping","tools":[{"type":"function","name":"f"},{"type":"function","function":{"name":"g"}}],"max_output_tokens":7}`,
	} {
		response := g.post(path, body)
		got := document(t, response, http.StatusOK)
		if got["model"] != anthropicModel || got["input_tokens"] != 41.0 || got["output_tokens_estimate"] != 7.0 || got["source"] != "provider_reported" {
			t.Errorf("%s: %s", name, response.Body)
		}
		if normalized := strings.Contains(response.Body.String(), "input was normalized"); normalized != (name != "messages") {
			t.Errorf("%s: notes = %v", name, got["notes"])
		}
		sent := g.anthropic.last(t)
		if tools, _ := sent.body["tools"].([]any); sent.path != "/v1/messages/count_tokens" || name == "tools" && len(tools) != 2 {
			t.Errorf("%s: Anthropic got %s at %s", name, sent.raw, sent.path)
		}
		if response.Header().Get("X-Polaris-Resolved-Model") != anthropicModel {
			t.Errorf("headers = %v", response.Header())
		}
	}
	if outcome := g.reported(); outcome.Model != "" {
		t.Errorf("counting is recorded as %+v", outcome)
	}

	// An estimate is better than nothing.
	estimate := func(g *gateway, body string) {
		t.Helper()
		response := g.post(path, body)
		got := document(t, response, http.StatusOK)
		if got["source"] != "estimated" || got["input_tokens"].(float64) < 4 || got["output_tokens_estimate"] != 4096.0 || len(got["notes"].([]any)) == 0 {
			t.Errorf("answer = %s", response.Body)
		}
	}
	g.anthropic.answers(fails(500, "down"))
	estimate(g, `{"model":"claude","messages":[{"role":"user","content":"ping"}]}`)
	g.anthropic.answers(sends(`{"input_tokens":41}`))
	estimate(g, `{"model":"grok","messages":[{"role":"user","content":"ping"}]}`)
	estimate(g, `{"model":"claude","input":[{"type":"reasoning","id":"rs_1"},{"role":"user","content":"ping"}]}`)
	estimate(g, `{"model":"claude","messages":[{"role":"user","content":[{"type":"file","file":{"file_id":"pl_file_1"}}]}]}`)
	g.wantCalls(0, 0, 0)
	g = newGateway(t, guarded(policy("request", "redact", "anthropic/*")))
	estimate(g, `{"model":"claude","messages":[{"role":"user","content":"mail ann@example.com"}]}`)
	g.wantCalls(0, 0, 0)

	for name, test := range map[string]struct {
		body, code, param string
		status            int
	}{
		"nothing":         {`{"model":"claude"}`, "missing_input", "messages", 400},
		"both":            {`{"model":"claude","input":"a","messages":[{"role":"user","content":"a"}]}`, "invalid_input", "input", 400},
		"no model":        {`{"input":"a"}`, "missing_model", "model", 400},
		"other interface": {`{"model":"claude","input":"a","requested_interface":"video"}`, "invalid_requested_interface", "requested_interface", 400},
		"no answer":       {`{"model":"claude","input":"a","max_output_tokens":0}`, "invalid_max_output_tokens", "max_output_tokens", 400},
		"unknown field":   {`{"model":"claude","input":"a","tool_context":"b"}`, "compatibility_projection_not_supported", "tool_context", 422},
		"unknown model":   {`{"model":"nobody","input":"a"}`, "unknown_alias", "model", 404},
		"foreign file":    {`{"model":"claude","input":[{"role":"user","content":[{"type":"input_file","file_id":"file-1"}]}]}`, "invalid_file_id", "messages.content.file.file_id", 400},
	} {
		if refusal := wantRefusal(t, g.post(path, test.body), test.status, test.code); refusal["param"] != test.param {
			t.Errorf("%s: %v", name, refusal)
		}
	}
	g.auth = middleware.AuthContext{AllowedModels: []string{"openai/*"}}
	wantRefusal(t, g.post(path, `{"model":"claude","input":"a"}`), http.StatusForbidden, "model_not_allowed")
	g.wantCalls(0, 0, 0)
}

// counting is an adapter that keeps how it was asked to count.
type counting struct {
	scripted
	request *modality.ChatRequest
	until   time.Time
}

func (a *counting) CountTokens(ctx context.Context, request *modality.ChatRequest) (*modality.TokenCountResult, error) {
	a.request = request
	a.until, _ = ctx.Deadline()
	return &modality.TokenCountResult{InputTokens: 1}, nil
}

func TestProvidersCountForTheirModel(t *testing.T) {
	g := newGateway(t, nil)
	adapter := new(counting)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/tokens/count", nil)
	h := New(Deps{Runtime: g.holder})
	request := &modality.ChatRequest{Model: "alias", Routing: &modality.RoutingOptions{CostTier: "low"}, MaxTokens: 5}
	if _, err := h.countAtProvider(c, adapter, testModel, &tokenCount{request: request}); err != nil {
		t.Error(err)
	}
	if want := (&modality.ChatRequest{Model: testModel.ID, MaxTokens: 5}); !reflect.DeepEqual(adapter.request, want) {
		t.Errorf("request = %+v", adapter.request)
	}
	if left := time.Until(adapter.until); left <= 0 || left > countingTime {
		t.Errorf("the provider has %v to count", left)
	}
}

func TestEstimateTokens(t *testing.T) {
	image := modality.ContentPart{Type: "image_url", ImageURL: &modality.ImageURLPart{URL: "data:image/png;base64," + strings.Repeat("A", 1<<20)}}
	linked := modality.ContentPart{Type: "image_url", ImageURL: &modality.ImageURLPart{URL: "https://example.test/a.png"}}
	audio := modality.ContentPart{Type: "input_audio", InputAudio: &modality.InputAudioPart{Data: strings.Repeat("A", 1280), Format: "wav"}}
	pdf := modality.ContentPart{Type: "file", File: &modality.FilePart{Data: strings.Repeat("A", 25600)}}
	for want, parts := range map[int][]modality.ContentPart{
		0: {{Type: "text", Text: ""}}, 3: {{Type: "text", Text: "a b c"}}, 4: {{Type: "text", Text: "abcdefghijk"}},
		2048: {image}, 256: {linked}, 64: {audio}, 100: {pdf},
	} {
		request := &modality.ChatRequest{Messages: []modality.ChatMessage{{Role: "user", Content: modality.NewPartContent(parts...)}}}
		estimate := estimateTokens(request)
		if got := estimate.InputTokens - 4 - textTokens("user"); got != want {
			t.Errorf("%.60v = %d tokens, want %d", parts, got, want)
		}
		if rough := len(estimate.Notes) == 2; rough != (parts[0].Type != "text") {
			t.Errorf("%.60v: notes = %q", parts, estimate.Notes)
		}
	}

	// "assistant", "f", "a" and "{}" have 3, 1, 1 and 1 tokens.
	calls := []modality.ToolCall{{ID: "a", Type: "function", Function: modality.ToolCallFunction{Name: "f", Arguments: "{}"}}}
	tools := []modality.ToolDefinition{{Type: "function", Function: modality.FunctionDefinition{Name: "f", Description: "one two", Parameters: json.RawMessage(`{}`)}}}
	request := &modality.ChatRequest{Tools: tools, Messages: []modality.ChatMessage{{Role: "assistant", ToolCalls: calls}}}
	if got, want := estimateTokens(request).InputTokens, (4+3)+(8+1+1+1)+(8+1+3+1); got != want {
		t.Errorf("a call and a tool = %d tokens, want %d", got, want)
	}
}
