package obs

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
)

// shutdownTime is how long the last spans may take to reach the collector.
const shutdownTime = 5 * time.Second

// Tracing is the exporter of the process.
type Tracing struct {
	provider *sdktrace.TracerProvider
}

// Setup makes the process export its spans if the configuration wants that. Version is that
// of Polaris. Trace IDs of callers are passed on to providers in any case.
func Setup(ctx context.Context, cfg config.TracesConfig, version string) (*Tracing, error) {
	otel.SetTextMapPropagator(propagation.TraceContext{})
	if !cfg.Enabled {
		return &Tracing{}, nil
	}

	clientOpts := []otlptracehttp.Option{
		otlptracehttp.WithEndpointURL(collectorURL(cfg.Endpoint)),
	}
	if cfg.Insecure {
		clientOpts = append(clientOpts, otlptracehttp.WithInsecure())
	}
	exporter, err := otlptracehttp.New(ctx, clientOpts...)
	if err != nil {
		return nil, fmt.Errorf("create otlp trace exporter: %w", err)
	}
	provider := sdktrace.NewTracerProvider(
		sdktrace.WithBatcher(exporter),
		sdktrace.WithSampler(sampler(cfg.SampleRatio)),
		sdktrace.WithResource(resource.NewWithAttributes(
			semconv.SchemaURL,
			semconv.ServiceName(cfg.ServiceName),
			semconv.ServiceVersion(version),
		)),
	)
	otel.SetTracerProvider(provider)
	return &Tracing{provider: provider}, nil
}

// collectorURL is where spans are sent. A URL without a path names only the collector, which
// takes them at the path that OTLP prescribes.
func collectorURL(endpoint string) string {
	address, err := url.Parse(endpoint)
	if err != nil || strings.Trim(address.Path, "/") != "" {
		return endpoint
	}
	return address.JoinPath("v1", "traces").String()
}

// sampler records the given share of the traces that begin here. A trace that a caller has
// begun is recorded if the caller records it, so that it does not have gaps.
func sampler(ratio float64) sdktrace.Sampler {
	return sdktrace.ParentBased(sdktrace.TraceIDRatioBased(ratio))
}

// Shutdown exports the spans that are still queued.
func (t *Tracing) Shutdown(ctx context.Context) error {
	if t == nil || t.provider == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, shutdownTime)
	defer cancel()
	return t.provider.Shutdown(ctx)
}
