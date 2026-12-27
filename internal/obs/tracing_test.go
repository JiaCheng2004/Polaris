package obs

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

func TestSampler(t *testing.T) {
	id := trace.TraceID{1}
	caller := func(flags trace.TraceFlags) trace.SpanContext {
		return trace.NewSpanContext(trace.SpanContextConfig{TraceID: id, SpanID: trace.SpanID{1}, TraceFlags: flags, Remote: true})
	}
	for name, test := range map[string]struct {
		ratio  float64
		caller trace.SpanContext
		want   sdktrace.SamplingDecision
	}{
		"no share":                    {ratio: 0, want: sdktrace.Drop},
		"every trace":                 {ratio: 1, want: sdktrace.RecordAndSample},
		"caller records its trace":    {ratio: 0, caller: caller(trace.FlagsSampled), want: sdktrace.RecordAndSample},
		"caller does not record this": {ratio: 1, caller: caller(0), want: sdktrace.Drop},
	} {
		parameters := sdktrace.SamplingParameters{
			ParentContext: trace.ContextWithRemoteSpanContext(t.Context(), test.caller),
			TraceID:       id,
			Name:          "request",
		}
		if got := sampler(test.ratio).ShouldSample(parameters).Decision; got != test.want {
			t.Errorf("%s: decision = %v, want %v", name, got, test.want)
		}
	}
}

func TestSpansReachTheCollector(t *testing.T) {
	paths := make(chan string, 1)
	collector := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { paths <- r.URL.Path }))
	defer collector.Close()
	before := otel.GetTracerProvider()
	defer otel.SetTracerProvider(before)

	for path, want := range map[string]string{
		"": "/v1/traces", "/": "/v1/traces", "/v1/traces": "/v1/traces", "/team/otlp": "/team/otlp",
	} {
		tracing, err := Setup(t.Context(), config.TracesConfig{
			Enabled: true, Endpoint: collector.URL + path, Insecure: true, ServiceName: "polaris", SampleRatio: 1,
		}, "test")
		if err != nil {
			t.Fatal(err)
		}
		_, span := otel.Tracer("test").Start(t.Context(), "request")
		span.End()
		if err := tracing.Shutdown(t.Context()); err != nil {
			t.Errorf("%q: %v", path, err)
		}
		select {
		case got := <-paths:
			if got != want {
				t.Errorf("%q: spans went to %q, want %q", path, got, want)
			}
		default:
			t.Errorf("%q: no span arrived", path)
		}
	}
}
