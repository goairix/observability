// Package httptrace provides HTTP server tracing for standard net/http handlers.
package httptrace

import (
	"cmp"
	"context"
	"net/http"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

var w3c = propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{})

// NewHandler traces requests using tp and W3C propagation. HTTP metrics are disabled by default.
func NewHandler(next http.Handler, tp trace.TracerProvider, opts ...otelhttp.Option) http.Handler {
	defaults := []otelhttp.Option{
		otelhttp.WithTracerProvider(tp),
		otelhttp.WithPropagators(w3c),
		otelhttp.WithMeterProvider(noop.NewMeterProvider()),
	}
	return otelhttp.NewHandler(next, "HTTP", append(defaults, opts...)...)
}

// WithLegacyHeaders also accepts a valid X-Trace-Id and X-Span-Id pair as the remote parent.
func WithLegacyHeaders() otelhttp.Option {
	return WithLegacyHeaderNames("", "")
}

// WithLegacyHeaderNames reads the remote trace and span IDs from the specified headers.
// An empty name defaults to X-Trace-Id or X-Span-Id, respectively.
func WithLegacyHeaderNames(traceIDHeader, spanIDHeader string) otelhttp.Option {
	return otelhttp.WithPropagators(legacyHeaders{
		TextMapPropagator: w3c,
		traceIDHeader:     cmp.Or(traceIDHeader, "X-Trace-Id"),
		spanIDHeader:      cmp.Or(spanIDHeader, "X-Span-Id"),
	})
}

type legacyHeaders struct {
	propagation.TextMapPropagator
	traceIDHeader string
	spanIDHeader  string
}

func (p legacyHeaders) Extract(ctx context.Context, carrier propagation.TextMapCarrier) context.Context {
	ctx = p.TextMapPropagator.Extract(ctx, carrier)
	traceID, err := trace.TraceIDFromHex(carrier.Get(p.traceIDHeader))
	if err != nil {
		return ctx
	}
	spanID, err := trace.SpanIDFromHex(carrier.Get(p.spanIDHeader))
	if err != nil {
		return ctx
	}
	parent := trace.SpanContextFromContext(ctx)
	// Preserve tracestate and sampling flags when both formats identify the same parent.
	if parent.IsRemote() && parent.TraceID() == traceID && parent.SpanID() == spanID {
		return ctx
	}
	return trace.ContextWithRemoteSpanContext(ctx, trace.NewSpanContext(trace.SpanContextConfig{
		TraceID: traceID, SpanID: spanID, TraceFlags: trace.FlagsSampled,
	}))
}
