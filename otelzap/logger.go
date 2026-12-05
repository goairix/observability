// Package otelzap connects a service's local Zap output to OpenTelemetry logs.
package otelzap

import (
	"context"
	"time"

	bridge "go.opentelemetry.io/contrib/bridges/otelzap"
	"go.opentelemetry.io/otel/log"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

// New builds a logger with the local core's level policy. A nil provider keeps
// logs local. The caller owns the local output and the provider's shutdown.
func New(local zapcore.Core, scope string, provider log.LoggerProvider, opts ...zap.Option) *zap.Logger {
	if provider == nil {
		return zap.New(local, opts...)
	}
	remote := bridge.NewCore(scope, bridge.WithLoggerProvider(provider))
	logger := zap.New(zapcore.NewTee(local, remote), zap.IncreaseLevel(local))
	if flusher, ok := provider.(interface{ ForceFlush(context.Context) error }); ok {
		// Panic and Fatal can end the process before normal provider shutdown.
		logger = logger.WithOptions(zap.Hooks(func(entry zapcore.Entry) error {
			if entry.Level < zapcore.PanicLevel {
				return nil
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			return flusher.ForceFlush(ctx)
		}))
	}
	return logger.WithOptions(opts...)
}

// AppendTraceFields adds the active span's identifiers to local logs. When
// export is enabled it also passes the original context to the OTel bridge.
func AppendTraceFields(ctx context.Context, fields []zap.Field, export bool) []zap.Field {
	if export {
		// The bridge reads Interface, while the local encoder ignores SkipType.
		fields = append(fields, zap.Field{Type: zapcore.SkipType, Interface: ctx})
	}
	span := trace.SpanFromContext(ctx)
	sc := span.SpanContext()
	if sc.HasTraceID() {
		fields = append(fields, zap.String("trace_id", sc.TraceID().String()))
	}
	if sc.HasSpanID() {
		fields = append(fields, zap.String("span_id", sc.SpanID().String()))
	}
	if recording, ok := span.(sdktrace.ReadWriteSpan); ok {
		fields = append(fields, zap.String("span_name", recording.Name()))
		if parent := recording.Parent(); parent.HasSpanID() {
			fields = append(fields, zap.String("parent_span_id", parent.SpanID().String()))
		}
	}
	return fields
}
