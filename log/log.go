// Package log provides batched OTLP/HTTP export of OpenTelemetry log records.
package log

import (
	"context"

	"github.com/goairix/observability"
	"github.com/goairix/observability/internal/otlphttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploghttp"
	"go.opentelemetry.io/otel/log/noop"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	"go.opentelemetry.io/otel/sdk/resource"
)

type Config struct {
	Enabled  bool
	Endpoint string
}

// New selects the log provider. A bare host:port endpoint uses HTTP.
func New(cfg Config) observability.Signal {
	return otlphttp.NewSignal(observability.KindLog, cfg.Enabled, cfg.Endpoint, "/v1/logs", start)
}

func start(ctx context.Context, res *resource.Resource, endpoint string) (observability.Providers, func(context.Context) error, error) {
	if endpoint == "" {
		return observability.Providers{LoggerProvider: noop.NewLoggerProvider()}, nil, nil
	}
	exp, err := otlploghttp.New(ctx, otlploghttp.WithEndpointURL(endpoint))
	if err != nil {
		return observability.Providers{}, nil, err
	}
	p := sdklog.NewLoggerProvider(sdklog.WithResource(res), sdklog.WithProcessor(sdklog.NewBatchProcessor(exp)))
	return observability.Providers{LoggerProvider: p}, p.Shutdown, nil
}
