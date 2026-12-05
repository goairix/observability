package otelzap_test

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/goairix/observability/otelzap"
	"go.opentelemetry.io/otel/log/logtest"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

type flushRecorder struct {
	*logtest.Recorder
	flush func(context.Context) error
}

func (r flushRecorder) ForceFlush(ctx context.Context) error { return r.flush(ctx) }

func TestDualOutput(t *testing.T) {
	tracer := sdktrace.NewTracerProvider().Tracer("test")
	ctx, parent := tracer.Start(t.Context(), "parent")
	defer parent.End()
	ctx, span := tracer.Start(ctx, "child")
	defer span.End()

	var output bytes.Buffer
	config := zap.NewProductionEncoderConfig()
	core := zapcore.NewCore(zapcore.NewJSONEncoder(config), zapcore.AddSync(&output), zap.WarnLevel)
	rec := logtest.NewRecorder()
	var flushes int
	provider := flushRecorder{rec, func(ctx context.Context) error {
		flushes++
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) <= 0 || time.Until(deadline) > 5*time.Second {
			t.Error("expected a bounded flush")
		}
		if len(rec.Result()[logtest.Scope{Name: "worker"}]) != 2 {
			t.Error("expected the fatal record before flushing")
		}
		return nil
	}}
	logger := otelzap.New(core, "service", provider, zap.WithFatalHook(zapcore.WriteThenPanic)).Named("worker")
	fields := otelzap.AppendTraceFields(ctx, []zap.Field{zap.Int("job", 42)}, true)
	logger.Info("filtered", fields...)
	logger.Warn("running", fields...)
	func() {
		defer func() {
			if recover() != "stopped" {
				t.Error("expected the fatal hook")
			}
		}()
		logger.Fatal("stopped", fields...)
	}()
	records := rec.Result()[logtest.Scope{Name: "worker"}]
	if len(records) != 2 || records[0].Body.AsString() != "running" || flushes != 1 {
		t.Fatalf("unexpected remote output: %v, flushes: %d", records, flushes)
	}
	if !trace.SpanContextFromContext(records[0].Context).Equal(span.SpanContext()) {
		t.Fatal("remote output lost native span context")
	}
	decoder := json.NewDecoder(&output)
	for _, message := range []string{"running", "stopped"} {
		var entry map[string]any
		if err := decoder.Decode(&entry); err != nil {
			t.Fatal(err)
		}
		if _, leaked := entry[""]; leaked || entry["msg"] != message || entry["job"] != float64(42) ||
			entry["trace_id"] != span.SpanContext().TraceID().String() || entry["span_id"] != span.SpanContext().SpanID().String() ||
			entry["span_name"] != "child" || entry["parent_span_id"] != parent.SpanContext().SpanID().String() {
			t.Fatalf("unexpected local output: %v", entry)
		}
	}
	if decoder.More() {
		t.Error("unexpected extra local record")
	}
}
