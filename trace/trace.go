// Package trace provides local tracing with optional batched OTLP/HTTP export.
package trace

import (
	"context"

	"github.com/goairix/observability"
	"github.com/goairix/observability/internal/otlphttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

type Config struct {
	Enabled  bool
	Endpoint string
}

// New selects an always-sampled tracer. Enabled controls network export only.
func New(cfg Config) observability.Signal {
	return otlphttp.NewSignal(observability.KindTrace, cfg.Enabled, cfg.Endpoint, "/v1/traces", start)
}

func start(ctx context.Context, res *resource.Resource, endpoint string) (observability.Providers, func(context.Context) error, error) {
	opts := []sdktrace.TracerProviderOption{sdktrace.WithResource(res), sdktrace.WithSampler(sdktrace.AlwaysSample())}
	if endpoint != "" {
		exp, err := otlptracehttp.New(ctx, otlptracehttp.WithEndpointURL(endpoint))
		if err != nil {
			return observability.Providers{}, nil, err
		}
		opts = append(opts, sdktrace.WithBatcher(exp))
	}
	p := sdktrace.NewTracerProvider(opts...)
	return observability.Providers{TracerProvider: p}, p.Shutdown, nil
}
