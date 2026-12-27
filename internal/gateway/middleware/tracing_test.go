package middleware

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/config"
	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/gin-gonic/gin"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

// traced serves one request and returns its span.
func traced(t *testing.T, genAI bool, request *http.Request, handler gin.HandlerFunc) (sdktrace.ReadOnlySpan, *httptest.ResponseRecorder) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	recorder := tracetest.NewSpanRecorder()
	provider, propagator := otel.GetTracerProvider(), otel.GetTextMapPropagator()
	defer func() {
		otel.SetTracerProvider(provider)
		otel.SetTextMapPropagator(propagator)
	}()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder)))
	otel.SetTextMapPropagator(propagation.TraceContext{})

	cfg := config.Default()
	cfg.Observability.Traces.GenAI = genAI
	engine := gin.New()
	engine.Use(Tracing(), Runtime(gwruntime.NewHolder(&cfg, nil)))
	engine.POST("/v1/chat/completions", handler)
	response := serve(engine, request)
	spans := recorder.Ended()
	if len(spans) != 1 {
		t.Fatalf("%d spans, want one", len(spans))
	}
	return spans[0], response
}

func TestSpanDescribesTheRequest(t *testing.T) {
	request := func(path string) *http.Request { return httptest.NewRequest(http.MethodPost, path, nil) }
	answers := func(outcome RequestOutcome) gin.HandlerFunc {
		return func(c *gin.Context) {
			SetAuthContext(c, AuthContext{ProjectID: "project"})
			SetRequestOutcome(c, outcome)
			c.Header("X-Polaris-Cache", "miss")
			c.Status(http.StatusOK)
		}
	}
	full := RequestOutcome{
		Model: "openai/gpt-6.2-sol", Provider: "openai", Modality: modality.ModalityChat, TokenSource: modality.TokenCountSourceProviderReported,
		FallbackModel: "xai/grok-4.7", Toolset: "toolset", MCPBinding: "binding", PromptTokens: 5, CompletionTokens: 3, FinishReasons: []string{"stop"},
	}
	described := map[string]any{
		"http.request.method": "POST", "url.path": "/v1/chat/completions", "http.route": "/v1/chat/completions", "http.response.status_code": int64(200),
		"polaris.project_id": "project", "polaris.interface_family": "chat_completions", "polaris.model": "openai/gpt-6.2-sol", "polaris.provider": "openai",
		"polaris.modality": "chat", "polaris.token_source": "provider_reported", "polaris.cache_status": "miss", "polaris.fallback_to": "xai/grok-4.7",
		"polaris.toolset_id": "toolset", "polaris.mcp_binding_id": "binding",
	}
	with := func(members map[string]any) map[string]any {
		all := maps.Clone(described)
		maps.Copy(all, members)
		return all
	}
	for name, test := range map[string]struct {
		genAI   bool
		request *http.Request
		handler gin.HandlerFunc
		span    string
		want    map[string]any
	}{
		"everything": {false, request("/v1/chat/completions"), answers(full), "POST /v1/chat/completions", described},
		"everything, for the conventions of generative AI": {true, request("/v1/chat/completions"), answers(full), "POST /v1/chat/completions", with(map[string]any{
			"gen_ai.operation.name": "chat", "gen_ai.system": "openai", "gen_ai.request.model": "openai/gpt-6.2-sol", "gen_ai.response.model": "openai/gpt-6.2-sol",
			"gen_ai.usage.input_tokens": int64(5), "gen_ai.usage.output_tokens": int64(3), "gen_ai.response.finish_reasons": []string{"stop"},
		})},
		"only a model": {true, request("/v1/chat/completions"), answers(RequestOutcome{Model: "model", Modality: modality.ModalityImage}), "POST /v1/chat/completions", map[string]any{
			"http.request.method": "POST", "url.path": "/v1/chat/completions", "http.route": "/v1/chat/completions", "http.response.status_code": int64(200),
			"polaris.project_id": "project", "polaris.interface_family": "chat_completions", "polaris.model": "model", "polaris.modality": "image",
			"polaris.token_source": "unavailable", "polaris.cache_status": "miss",
			"gen_ai.operation.name": "image", "gen_ai.request.model": "model", "gen_ai.response.model": "model",
		}},
		// Callers can think of any number of paths, but not of any number of spans.
		"unknown route": {true, request("/anything"), nil, "POST", map[string]any{
			"http.request.method": "POST", "url.path": "/anything", "http.response.status_code": int64(404), "polaris.token_source": "unavailable",
		}},
	} {
		span, _ := traced(t, test.genAI, test.request, test.handler)
		got := map[string]any{}
		for _, attribute := range span.Attributes() {
			got[string(attribute.Key)] = attribute.Value.AsInterface()
		}
		if span.Name() != test.span || !reflect.DeepEqual(got, test.want) {
			t.Errorf("%s: span %q = %v\nwant %q = %v", name, span.Name(), got, test.span, test.want)
		}
	}
}

func TestSpanFailsWithTheServer(t *testing.T) {
	for status, want := range map[int]codes.Code{200: codes.Unset, 404: codes.Unset, 499: codes.Unset, 500: codes.Error, 503: codes.Error} {
		for name, handler := range map[string]gin.HandlerFunc{
			"before the answer": func(c *gin.Context) { c.Status(status) },
			"during the answer": func(c *gin.Context) {
				SetRequestOutcome(c, RequestOutcome{StatusCode: status})
				c.Status(http.StatusOK)
			},
		} {
			span, _ := traced(t, false, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil), handler)
			if got := span.Status().Code; got != want {
				t.Errorf("status %d %s: the span ends with %v, want %v", status, name, got, want)
			}
		}
	}
}

func TestSpanContinuesTheTraceOfTheCaller(t *testing.T) {
	const caller, parent = "4bf92f3577b34da6a3ce929d0e0e4736", "00f067aa0ba902b7"
	request := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	request.Header.Set("traceparent", "00-"+caller+"-"+parent+"-01")
	var seen trace.SpanContext
	var logged string
	span, response := traced(t, false, request, func(c *gin.Context) {
		seen, logged = trace.SpanContextFromContext(c.Request.Context()), GetTraceID(c)
	})
	if span.SpanContext().TraceID().String() != caller || span.Parent().SpanID().String() != parent || span.SpanKind() != trace.SpanKindServer {
		t.Errorf("the span %v belongs to %v", span.SpanContext(), span.Parent())
	}
	if !seen.Equal(span.SpanContext()) {
		t.Errorf("the handler works for the span %v, not for %v", seen, span.SpanContext())
	}
	if header := response.Header().Get("X-Trace-ID"); header != caller || logged != caller {
		t.Errorf("the trace is called %q in the answer and %q in the logs", header, logged)
	}
}
