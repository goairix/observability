// Package metrics provides periodic OTLP/HTTP metric export.
package metrics

import (
	"context"
	"time"

	"github.com/goairix/observability"
	"github.com/goairix/observability/internal/otlphttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
)

type Config struct {
	Enabled  bool
	Endpoint string
	// Interval overrides the SDK export interval when positive.
	Interval time.Duration
}

// New selects the metrics provider. Disabled metrics use a no-op provider.
func New(cfg Config) observability.Signal {
	return otlphttp.NewSignal(observability.KindMetrics, cfg.Enabled, cfg.Endpoint, "/v1/metrics", cfg.start)
}

func (cfg Config) start(ctx context.Context, res *resource.Resource, endpoint string) (observability.Providers, func(context.Context) error, error) {
	if endpoint == "" {
		return observability.Providers{MeterProvider: noop.NewMeterProvider()}, nil, nil
	}
	exp, err := otlpmetrichttp.New(ctx, otlpmetrichttp.WithEndpointURL(endpoint))
	if err != nil {
		return observability.Providers{}, nil, err
	}
	reader := sdkmetric.NewPeriodicReader(exp, sdkmetric.WithInterval(cfg.Interval))
	p := sdkmetric.NewMeterProvider(sdkmetric.WithResource(res), sdkmetric.WithReader(reader))
	return observability.Providers{MeterProvider: p}, p.Shutdown, nil
}
