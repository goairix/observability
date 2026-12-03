// Package trace provides local tracing with optional batched OTLP export.
package trace

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sync/atomic"

	"github.com/goairix/observability"
	"github.com/goairix/observability/internal/otlp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

type Config struct {
	Enabled  bool
	Endpoint string
	Protocol observability.Protocol
	Sampler  SamplerConfig
}

// SamplerConfig selects the local sampling decision. The zero value samples every span.
type SamplerConfig struct {
	Type  string  // "always" (default), "never", or "ratio".
	Ratio float64 // Fraction in [0, 1] when Type is "ratio".
}

func (s SamplerConfig) sampler() (sdktrace.Sampler, error) {
	switch s.Type {
	case "", "always":
		return sdktrace.AlwaysSample(), nil
	case "never":
		return sdktrace.NeverSample(), nil
	case "ratio":
		if math.IsNaN(s.Ratio) || s.Ratio < 0 || s.Ratio > 1 {
			return nil, fmt.Errorf("sampler ratio must be between 0 and 1, got %v", s.Ratio)
		}
		return sdktrace.TraceIDRatioBased(s.Ratio), nil
	default:
		return nil, fmt.Errorf("unknown sampler type %q", s.Type)
	}
}

// New selects a locally sampled tracer. Enabled controls network export only.
func New(cfg Config) observability.Signal {
	sampler, err := cfg.Sampler.sampler()
	if err != nil {
		return otlp.InvalidSignal(observability.KindTrace, err)
	}
	return otlp.NewSignal(observability.KindTrace, cfg.Enabled, cfg.Protocol, cfg.Endpoint, "/v1/traces",
		func(ctx context.Context, res *resource.Resource, endpoint string) (observability.Providers, func(context.Context) error, error) {
			return cfg.start(ctx, res, endpoint, sampler)
		})
}

// The SDK reports batch failures to the OTel error handler, including those
// from in-flight exports. Keep the first failure during shutdown for its caller.
type shutdownExporter struct {
	sdktrace.SpanExporter
	draining     atomic.Bool
	firstFailure chan error
}

func (e *shutdownExporter) ExportSpans(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
	err := e.SpanExporter.ExportSpans(ctx, spans)
	if err != nil && e.draining.Load() {
		select {
		case e.firstFailure <- err:
		default:
		}
	}
	return err
}

func (cfg Config) start(ctx context.Context, res *resource.Resource, endpoint string, sampler sdktrace.Sampler) (observability.Providers, func(context.Context) error, error) {
	opts := []sdktrace.TracerProviderOption{sdktrace.WithResource(res), sdktrace.WithSampler(sampler)}
	if endpoint == "" {
		p := sdktrace.NewTracerProvider(opts...)
		return observability.Providers{TracerProvider: p}, p.Shutdown, nil
	}
	exp, err := cfg.newExporter(ctx, endpoint)
	if err != nil {
		return observability.Providers{}, nil, err
	}
	exporter := &shutdownExporter{SpanExporter: exp, firstFailure: make(chan error, 1)}
	batch := sdktrace.NewBatchSpanProcessor(exporter)
	opts = append(opts, sdktrace.WithSpanProcessor(batch))
	p := sdktrace.NewTracerProvider(opts...)
	stop := func(ctx context.Context) error {
		exporter.draining.Store(true)
		stopErr := p.Shutdown(ctx)
		if ctx.Err() != nil {
			// The provider may skip the processor after cancellation. Interrupt
			// in-flight exports and signal the worker to exit in that case.
			stopErr = errors.Join(stopErr, exp.Shutdown(ctx), batch.Shutdown(ctx))
		}
		select {
		case err := <-exporter.firstFailure:
			return errors.Join(err, stopErr)
		default:
			return stopErr
		}
	}
	return observability.Providers{TracerProvider: p}, stop, nil
}

func (cfg Config) newExporter(ctx context.Context, endpoint string) (sdktrace.SpanExporter, error) {
	if cfg.Protocol == observability.ProtocolGRPC {
		return otlptracegrpc.New(ctx, otlptracegrpc.WithEndpointURL(endpoint))
	}
	return otlptracehttp.New(ctx, otlptracehttp.WithEndpointURL(endpoint))
}
