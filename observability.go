// Package observability assembles per-service OpenTelemetry providers.
package observability

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/log"
	lognoop "go.opentelemetry.io/otel/log/noop"
	"go.opentelemetry.io/otel/metric"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/sdk/resource"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"
	"go.opentelemetry.io/otel/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
)

// Service identifies the service in all exported signals. Empty fields
// inherit the corresponding attributes from the default OpenTelemetry resource.
type Service struct {
	Name, Version, Environment string
}

func (s Service) attributes() []attribute.KeyValue {
	var attrs []attribute.KeyValue
	if s.Name != "" {
		attrs = append(attrs, semconv.ServiceName(s.Name))
	}
	if s.Version != "" {
		attrs = append(attrs, semconv.ServiceVersion(s.Version))
	}
	if s.Environment != "" {
		attrs = append(attrs, attribute.String("env", s.Environment))
	}
	return attrs
}

type SignalKind string

// Protocol selects a signal's OTLP transport. The zero value uses HTTP/protobuf.
type Protocol string

const (
	ProtocolHTTPProtobuf Protocol = "http/protobuf"
	ProtocolGRPC         Protocol = "grpc"
)

const (
	KindTrace   SignalKind = "trace"
	KindMetrics SignalKind = "metrics"
	KindLog     SignalKind = "log"
)

// Providers exposes the native OpenTelemetry APIs for instrumentation.
type Providers struct {
	TracerProvider trace.TracerProvider
	MeterProvider  metric.MeterProvider
	LoggerProvider log.LoggerProvider
}

// Signal starts its own kind of provider. On success it returns that provider
// and an optional shutdown function. On failure it cleans up its own resources.
type Signal interface {
	Kind() SignalKind
	Validate() error
	Start(context.Context, *resource.Resource) (Providers, func(context.Context) error, error)
}

// Runtime owns the providers and their shutdown sequence.
type Runtime struct {
	Providers
	stops []func(context.Context) error
	mu    sync.Mutex
	done  chan struct{}
	err   error
}

// New validates the full configuration before starting any signal. Omitted
// signals use no-op providers. Installing globals is left to the caller.
func New(ctx context.Context, service Service, signals ...Signal) (*Runtime, error) {
	seen := make(map[SignalKind]bool, len(signals))
	for _, signal := range signals {
		if signal == nil {
			return nil, errors.New("nil signal")
		}
		kind := signal.Kind()
		switch kind {
		case KindTrace, KindMetrics, KindLog:
		default:
			return nil, fmt.Errorf("unknown signal %q", kind)
		}
		if seen[kind] {
			return nil, fmt.Errorf("duplicate %s signal", kind)
		}
		seen[kind] = true
		if err := signal.Validate(); err != nil {
			return nil, fmt.Errorf("%s: %w", kind, err)
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	res, err := resource.Merge(resource.Default(), resource.NewSchemaless(service.attributes()...))
	if err != nil {
		return nil, fmt.Errorf("service resource: %w", err)
	}
	r := &Runtime{Providers: Providers{
		TracerProvider: tracenoop.NewTracerProvider(),
		MeterProvider:  metricnoop.NewMeterProvider(),
		LoggerProvider: lognoop.NewLoggerProvider(),
	}}
	for _, signal := range signals {
		if err := r.start(ctx, res, signal); err != nil {
			// Startup may have been cancelled while an earlier signal was running.
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			return nil, errors.Join(err, r.Shutdown(cleanup))
		}
	}
	return r, nil
}

func (r *Runtime) start(ctx context.Context, res *resource.Resource, signal Signal) error {
	kind := signal.Kind()
	p, stop, err := signal.Start(ctx, res)
	if err != nil {
		return fmt.Errorf("start %s: %w", kind, err)
	}
	if stop != nil {
		r.stops = append(r.stops, func(ctx context.Context) error {
			if err := stop(ctx); err != nil {
				return fmt.Errorf("shutdown %s: %w", kind, err)
			}
			return nil
		})
	}
	switch {
	case kind == KindTrace && p.TracerProvider != nil:
		r.TracerProvider = p.TracerProvider
	case kind == KindMetrics && p.MeterProvider != nil:
		r.MeterProvider = p.MeterProvider
	case kind == KindLog && p.LoggerProvider != nil:
		r.LoggerProvider = p.LoggerProvider
	default:
		return fmt.Errorf("start %s: missing provider", kind)
	}
	return nil
}

// Shutdown flushes and stops each selected provider once in reverse startup
// order. Concurrent callers can stop waiting when their own context expires.
func (r *Runtime) Shutdown(ctx context.Context) error {
	r.mu.Lock()
	if done := r.done; done != nil {
		r.mu.Unlock()
		// A completed shutdown has a stable result even for an expired caller.
		select {
		case <-done:
			return r.err
		default:
		}
		select {
		case <-done:
			return r.err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	r.done = make(chan struct{})
	r.mu.Unlock()
	for i := len(r.stops) - 1; i >= 0; i-- {
		if err := r.stops[i](ctx); err != nil {
			r.err = errors.Join(r.err, err)
		}
	}
	r.stops = nil
	close(r.done)
	return r.err
}
