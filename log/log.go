// Package log provides batched OTLP export of OpenTelemetry log records.
package log

import (
	"context"

	"github.com/goairix/observability"
	"github.com/goairix/observability/internal/otlp"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploggrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploghttp"
	"go.opentelemetry.io/otel/log/noop"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	"go.opentelemetry.io/otel/sdk/resource"
)

type Config struct {
	Enabled  bool
	Endpoint string
	Protocol observability.Protocol
}

// New selects the log provider. A bare host:port endpoint uses HTTP with the default protocol.
func New(cfg Config) observability.Signal {
	return otlp.NewSignal(observability.KindLog, cfg.Enabled, cfg.Protocol, cfg.Endpoint, "/v1/logs", cfg.start)
}

func (cfg Config) start(ctx context.Context, res *resource.Resource, endpoint string) (observability.Providers, func(context.Context) error, error) {
	if endpoint == "" {
		return observability.Providers{LoggerProvider: noop.NewLoggerProvider()}, nil, nil
	}
	exp, err := cfg.newExporter(ctx, endpoint)
	if err != nil {
		return observability.Providers{}, nil, err
	}
	p := sdklog.NewLoggerProvider(sdklog.WithResource(res), sdklog.WithProcessor(sdklog.NewBatchProcessor(exp)))
	return observability.Providers{LoggerProvider: p}, p.Shutdown, nil
}

func (cfg Config) newExporter(ctx context.Context, endpoint string) (sdklog.Exporter, error) {
	if cfg.Protocol == observability.ProtocolGRPC {
		return otlploggrpc.New(ctx, otlploggrpc.WithEndpointURL(endpoint))
	}
	return otlploghttp.New(ctx, otlploghttp.WithEndpointURL(endpoint))
}
