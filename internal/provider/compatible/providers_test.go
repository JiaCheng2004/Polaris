package compatible

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/openaicompat"
)

// models names one model per provider, with the name its API expects.
var models = map[string]struct{ canonical, wire string }{
	"deepseek":   {"deepseek/deepseek-chat", "deepseek-chat"},
	"fireworks":  {"fireworks/accounts/fireworks/models/glm-5p3-flash", "accounts/fireworks/models/glm-5p3-flash"},
	"groq":       {"groq/openai/gpt-oss-120b", "openai/gpt-oss-120b"},
	"mistral":    {"mistral/mistral-small-2603", "mistral-small-2603"},
	"nvidia":     {"nvidia/nvidia/nemotron-3.5-super-vl-120b-a12b", "nvidia/nemotron-3.5-super-vl-120b-a12b"},
	"openrouter": {"openrouter/openai/gpt-6-luna", "openai/gpt-6-luna"},
	"together":   {"together/zai-org/GLM-5.3-Flash", "zai-org/GLM-5.3-Flash"},
	"xai":        {"xai/grok-4.7", "grok-4.7"},
}

func TestProvidersAreWellFormed(t *testing.T) {
	seen := map[string]bool{}
	for _, provider := range Providers() {
		if provider.Slug == "" || provider.Name == "" {
			t.Errorf("provider %+v needs a slug and a name", provider.Profile)
		}
		if seen[provider.Slug] {
			t.Errorf("provider %s is listed twice", provider.Slug)
		}
		seen[provider.Slug] = true
		if base, err := url.Parse(provider.BaseURL); err != nil || base.Scheme != "https" || base.Host == "" {
			t.Errorf("provider %s has base URL %q, want an absolute HTTPS URL", provider.Slug, provider.BaseURL)
		}
		if _, tested := models[provider.Slug]; !tested {
			t.Errorf("provider %s has no model in the contract test", provider.Slug)
		}
	}
}

func TestChatContract(t *testing.T) {
	for _, provider := range Providers() {
		t.Run(provider.Slug, func(t *testing.T) {
			t.Parallel()
			model := models[provider.Slug]
			request := &modality.ChatRequest{
				Model:    model.canonical,
				Messages: []modality.ChatMessage{{Role: "user", Content: modality.NewTextContent("hello")}},
			}

			t.Run("complete", func(t *testing.T) {
				var seen exchange
				client := connect(t, provider, &seen, http.StatusOK, "application/json", `{
					"id":"chatcmpl-1","object":"chat.completion","created":1744329600,"model":"served-model",
					"choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],
					"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}`)
				response, err := openaicompat.NewChatAdapter(client, model.canonical).Complete(t.Context(), request)
				if err != nil {
					t.Fatalf("Complete() error = %v", err)
				}
				seen.want(t, "/chat/completions", model.wire)
				if response.Model != model.canonical || response.Usage.TotalTokens != 5 ||
					len(response.Choices) != 1 || *response.Choices[0].Message.Content.Text != "ok" {
					t.Fatalf("response = %+v", response)
				}
			})

			t.Run("stream", func(t *testing.T) {
				var seen exchange
				client := connect(t, provider, &seen, http.StatusOK, "text/event-stream",
					`data: {"id":"chatcmpl-1","choices":[{"index":0,"delta":{"role":"assistant","content":"o"}}]}`+"\n\n"+
						`data: {"id":"chatcmpl-1","choices":[{"index":0,"delta":{"content":"k"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}`+"\n\n"+
						"data: [DONE]\n\n")
				chunks, err := openaicompat.NewChatAdapter(client, model.canonical).Stream(t.Context(), request)
				if err != nil {
					t.Fatalf("Stream() error = %v", err)
				}
				text, finish, total := "", "", 0
				for chunk := range chunks {
					if chunk.Err != nil {
						t.Fatalf("stream error = %v", chunk.Err)
					}
					if chunk.Model != model.canonical {
						t.Fatalf("chunk model = %q, want %q", chunk.Model, model.canonical)
					}
					if chunk.Usage != nil {
						total = chunk.Usage.TotalTokens
					}
					for _, choice := range chunk.Choices {
						text += choice.Delta.Content
						if choice.FinishReason != nil {
							finish = *choice.FinishReason
						}
					}
				}
				seen.want(t, "/chat/completions", model.wire)
				if seen.body["stream"] != true {
					t.Fatalf("request does not ask for a stream: %v", seen.body)
				}
				if text != "ok" || finish != "stop" || total != 5 {
					t.Fatalf("text %q, finish %q, total %d", text, finish, total)
				}
			})

			for _, failure := range []struct {
				name           string
				status         int
				wantStatus     int
				wantType, code string
			}{
				{"refused credential", http.StatusUnauthorized, http.StatusBadGateway, "provider_error", "provider_auth_failed"},
				{"rate limit", http.StatusTooManyRequests, http.StatusTooManyRequests, "rate_limit_error", "provider_rate_limit"},
				{"outage", http.StatusServiceUnavailable, http.StatusBadGateway, "provider_error", "provider_server_error"},
			} {
				t.Run(failure.name, func(t *testing.T) {
					client := connect(t, provider, &exchange{}, failure.status, "application/json", `{"error":{"message":"no"}}`)
					_, err := openaicompat.NewChatAdapter(client, model.canonical).Complete(t.Context(), request)
					var apiErr *apierror.APIError
					if !errors.As(err, &apiErr) {
						t.Fatalf("error = %v, want an API error", err)
					}
					if apiErr.Status != failure.wantStatus || apiErr.Type != failure.wantType || apiErr.Code != failure.code {
						t.Fatalf("got %d %s %s, want %d %s %s", apiErr.Status, apiErr.Type, apiErr.Code, failure.wantStatus, failure.wantType, failure.code)
					}
				})
			}
		})
	}
}

// Every model gets a level that its documentation names. Together, for example,
// accepts an unknown one without notice and thinks as much as it can.
func TestReasoningEffort(t *testing.T) {
	const refused = ""
	levels := []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}
	for _, test := range []struct {
		slug, model string
		want        [7]string
	}{
		{"deepseek", "deepseek-v4-pro", [7]string{refused, "minimal", "low", "medium", "high", "xhigh", "max"}},
		{"fireworks", "accounts/fireworks/models/glm-5p3", [7]string{"none", "low", "low", "medium", "high", "xhigh", "max"}},
		{"fireworks", "accounts/fireworks/models/gpt-oss-120b", [7]string{refused, "low", "low", "medium", "high", "high", "high"}},
		{"groq", "openai/gpt-oss-120b", [7]string{refused, "low", "low", "medium", "high", "high", "high"}},
		{"groq", "qwen/qwen3.8-27b", [7]string{"none", "low", "low", "medium", "high", "high", "high"}},
		{"groq", "meta-models/muse-spark-open", [7]string{refused, "low", "low", "medium", "high", "xhigh", "xhigh"}},
		{"groq", "vendor/next", [7]string{"none", "low", "low", "medium", "high", "xhigh", "xhigh"}},
		{"mistral", "mistral-large-4-0", [7]string{refused, "low", "low", "medium", "high", "high", "high"}},
		{"mistral", "mistral-small-2603", [7]string{"none", "high", "high", "high", "high", "high", "high"}},
		{"mistral", "zai-glm-5-3-flash", [7]string{refused, "low", "low", "low", "high", "high", "max"}},
		{"mistral", "next", [7]string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}},
		{"nvidia", "nvidia/nemotron-3.5-super-vl-120b-a12b", [7]string{"none", "low", "low", "low", "high", "high", "high"}},
		{"nvidia", "vendor/next", [7]string{"none", "low", "low", "medium", "high", "high", "max"}},
		{"openrouter", "openai/gpt-6.2-sol", [7]string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}},
		{"together", "zai-org/GLM-5.3", [7]string{refused, "low", "low", "medium", "high", "high", "max"}},
		{"xai", "grok-4.7", [7]string{refused, "low", "low", "medium", "high", "xhigh", "xhigh"}},
		{"xai", "grok-4.5", [7]string{refused, "low", "low", "medium", "high", "high", "high"}},
		{"xai", "grok-4.3", [7]string{"none", "low", "low", "medium", "medium", "medium", "medium"}},
		{"xai", "grok-next", [7]string{"none", "low", "low", "medium", "high", "xhigh", "xhigh"}},
	} {
		index := slices.IndexFunc(Providers(), func(provider Provider) bool { return provider.Slug == test.slug })
		if index < 0 {
			t.Fatalf("no provider %s", test.slug)
		}
		var seen exchange
		client := connect(t, Providers()[index], &seen, http.StatusOK, "application/json",
			`{"id":"chatcmpl-1","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
		for level, effort := range levels {
			_, err := openaicompat.NewChatAdapter(client, test.slug+"/"+test.model).Complete(t.Context(), &modality.ChatRequest{
				Messages:  []modality.ChatMessage{{Role: "user", Content: modality.NewTextContent("hello")}},
				Reasoning: &modality.ReasoningOptions{Effort: effort},
			})
			if test.want[level] == refused {
				if apierror.From(err).Code != "disabled_reasoning_not_supported" {
					t.Errorf("%s %s: %s gave %v", test.slug, test.model, effort, err)
				}
				continue
			}
			if err != nil || seen.body["model"] != test.model || seen.body["reasoning_effort"] != test.want[level] {
				t.Errorf("%s %s: %s became %v, want %s (%v)", test.slug, test.model, effort, seen.body["reasoning_effort"], test.want[level], err)
			}
		}
	}
}

func TestEmbeddingContract(t *testing.T) {
	for _, provider := range Providers() {
		if !provider.Embeddings {
			continue
		}
		t.Run(provider.Slug, func(t *testing.T) {
			var seen exchange
			client := connect(t, provider, &seen, http.StatusOK, "application/json",
				`{"object":"list","data":[{"object":"embedding","index":0,"embedding":[1,2,3]}],"usage":{"prompt_tokens":4,"total_tokens":4}}`)
			canonical := provider.Slug + "/vendor/embedder"
			response, err := openaicompat.NewEmbedAdapter(client, canonical).Embed(t.Context(), &modality.EmbedRequest{
				Model: canonical, Input: modality.NewSingleEmbedInput("hello"),
			})
			if err != nil {
				t.Fatalf("Embed() error = %v", err)
			}
			seen.want(t, "/embeddings", "vendor/embedder")
			if response.Model != canonical || len(response.Data) != 1 || len(response.Data[0].Embedding.Float32) != 3 {
				t.Fatalf("response = %+v", response)
			}
		})
	}
}

func TestMistralRequestAdjustments(t *testing.T) {
	const foreign = "toolu_01A09q90qw90lq917835lq9"
	request := &openaicompat.ChatRequest{
		StreamOptions: &openaicompat.StreamOptions{IncludeUsage: true},
		User:          "u1",
		Messages: []openaicompat.Message{
			{Role: "assistant", ToolCalls: []modality.ToolCall{{ID: foreign}, {ID: "D681PevKs"}}},
			{Role: "tool", ToolCallID: foreign},
			{Role: "tool", ToolCallID: "D681PevKs"},
			{Role: "user"},
		},
	}
	adjustMistralRequest(request)

	if request.StreamOptions != nil || request.User != "" {
		t.Error("stream_options and user must not be sent: Mistral refuses unknown members")
	}
	calls := request.Messages[0].ToolCalls
	if !mistralCallIDFormat.MatchString(calls[0].ID) {
		t.Errorf("foreign call ID became %q, want nine letters or digits", calls[0].ID)
	}
	if result := request.Messages[1].ToolCallID; result != calls[0].ID {
		t.Errorf("the result refers to %q, its call is named %q", result, calls[0].ID)
	}
	if calls[1].ID != "D681PevKs" || request.Messages[2].ToolCallID != "D681PevKs" {
		t.Errorf("Mistral's own ID changed to %q and %q", calls[1].ID, request.Messages[2].ToolCallID)
	}
	if id := request.Messages[3].ToolCallID; id != "" {
		t.Errorf("a message without a call got the ID %q", id)
	}
	if first, second := mistralCallID("call_1"), mistralCallID("call_2"); first == second {
		t.Errorf("two calls share the ID %q", first)
	}

	mistral := Providers()[slices.IndexFunc(Providers(), func(provider Provider) bool { return provider.Slug == "mistral" })]
	var seen exchange
	client := connect(t, mistral, &seen, http.StatusOK, "text/event-stream", "data: [DONE]\n\n")
	stream, err := openaicompat.NewChatAdapter(client, "mistral/mistral-small-2603").Stream(t.Context(), &modality.ChatRequest{
		Metadata: map[string]string{"user_id": "u1"}, Messages: []modality.ChatMessage{{Role: "user", Content: modality.NewTextContent("hi")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	for range stream { // until the exchange is over
	}
	if _, options := seen.body["stream_options"]; options || seen.body["user"] != nil || seen.body["stream"] != true {
		t.Errorf("a stream was requested with %v", seen.body)
	}
}

// exchange is the request that a fake provider received.
type exchange struct {
	path, authorization string
	body                map[string]any
}

func (e *exchange) want(t *testing.T, path, model string) {
	t.Helper()
	if e.path != "/v1"+path || e.authorization != "Bearer sk-test" || e.body["model"] != model {
		t.Fatalf("request = %+v, want path /v1%s, the bearer key and model %s", e, path, model)
	}
}

// connect returns a client whose provider answers every request alike.
func connect(t *testing.T, provider Provider, seen *exchange, status int, contentType, body string) *openaicompat.Client {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen.path, seen.authorization = r.URL.Path, r.Header.Get("Authorization")
		payload, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(payload, &seen.body)
		w.Header().Set("Content-Type", contentType)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(server.Close)
	return openaicompat.NewClient(provider.Profile, config.ProviderConfig{
		APIKey: "sk-test", BaseURL: server.URL + "/v1", Timeout: 5 * time.Second,
	})
}
