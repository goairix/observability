// Package metrics provides periodic OTLP metric export.
package metrics

import (
	"context"
	"time"

	"github.com/goairix/observability"
	"github.com/goairix/observability/internal/otlp"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetricgrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
)

type Config struct {
	Enabled  bool
	Endpoint string
	Protocol observability.Protocol
	// Interval overrides the SDK export interval when positive.
	Interval time.Duration
}

// New selects the metrics provider. Disabled metrics use a no-op provider.
func New(cfg Config) observability.Signal {
	return otlp.NewSignal(observability.KindMetrics, cfg.Enabled, cfg.Protocol, cfg.Endpoint, "/v1/metrics", cfg.start)
}

func (cfg Config) start(ctx context.Context, res *resource.Resource, endpoint string) (observability.Providers, func(context.Context) error, error) {
	if endpoint == "" {
		return observability.Providers{MeterProvider: noop.NewMeterProvider()}, nil, nil
	}
	exp, err := cfg.newExporter(ctx, endpoint)
	if err != nil {
		return observability.Providers{}, nil, err
	}
	reader := sdkmetric.NewPeriodicReader(exp, sdkmetric.WithInterval(cfg.Interval))
	p := sdkmetric.NewMeterProvider(sdkmetric.WithResource(res), sdkmetric.WithReader(reader))
	return observability.Providers{MeterProvider: p}, p.Shutdown, nil
}

func (cfg Config) newExporter(ctx context.Context, endpoint string) (sdkmetric.Exporter, error) {
	if cfg.Protocol == observability.ProtocolGRPC {
		return otlpmetricgrpc.New(ctx, otlpmetricgrpc.WithEndpointURL(endpoint))
	}
	return otlpmetrichttp.New(ctx, otlpmetrichttp.WithEndpointURL(endpoint))
}
