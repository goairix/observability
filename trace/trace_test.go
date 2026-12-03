package trace_test

import (
	"context"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/goairix/observability"
	"github.com/goairix/observability/trace"
	oteltrace "go.opentelemetry.io/otel/trace"
	"go.uber.org/goleak"
)

func TestSampling(t *testing.T) {
	for _, tc := range []struct {
		name      string
		sampler   trace.SamplerConfig
		low, high bool
	}{
		{"default", trace.SamplerConfig{}, true, true},
		{"always", trace.SamplerConfig{Type: "always"}, true, true},
		{"never", trace.SamplerConfig{Type: "never"}, false, false},
		{"zero", trace.SamplerConfig{Type: "ratio", Ratio: 0}, false, false},
		{"half", trace.SamplerConfig{Type: "ratio", Ratio: .5}, true, false},
		{"full", trace.SamplerConfig{Type: "ratio", Ratio: 1}, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rt, err := observability.New(t.Context(), observability.Service{}, trace.New(trace.Config{Sampler: tc.sampler}))
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := rt.Shutdown(t.Context()); err != nil {
					t.Error(err)
				}
			}()
			tracer := rt.TracerProvider.Tracer("sampling")
			for id, want := range map[oteltrace.TraceID]bool{{15: 1}: tc.low, {8: 0xff}: tc.high} {
				parent := oteltrace.NewSpanContext(oteltrace.SpanContextConfig{TraceID: id, SpanID: oteltrace.SpanID{7: 1}})
				_, span := tracer.Start(oteltrace.ContextWithRemoteSpanContext(t.Context(), parent), "child")
				sc := span.SpanContext()
				if !sc.IsValid() || sc.TraceID() != id || sc.IsSampled() != want || span.IsRecording() != want {
					t.Errorf("trace %s: context=%v recording=%t, want sampled=%t", id, sc, span.IsRecording(), want)
				}
				span.End()
			}
		})
	}
}

func TestInvalidSampling(t *testing.T) {
	for _, sampler := range []trace.SamplerConfig{
		{Type: "random"}, {Type: "ratio", Ratio: -.1}, {Type: "ratio", Ratio: 1.1},
		{Type: "ratio", Ratio: math.NaN()}, {Type: "ratio", Ratio: math.Inf(1)},
	} {
		if err := trace.New(trace.Config{Sampler: sampler}).Validate(); err == nil {
			t.Errorf("invalid sampler %+v passed validation", sampler)
		}
	}
}

func TestCanceledShutdownStopsBatchWorker(t *testing.T) {
	defer goleak.VerifyNone(t, goleak.IgnoreCurrent())
	r, err := observability.New(t.Context(), observability.Service{}, trace.New(trace.Config{
		Enabled: true, Endpoint: "http://127.0.0.1:4318",
	}))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := r.Shutdown(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Shutdown = %v, want context.Canceled", err)
	}
}

func runtimeWithSpan(t *testing.T, endpoint string) *observability.Runtime {
	t.Helper()
	r, err := observability.New(t.Context(), observability.Service{Name: "order"}, trace.New(trace.Config{Enabled: true, Endpoint: endpoint}))
	if err != nil {
		t.Fatal(err)
	}
	_, span := r.TracerProvider.Tracer("test").Start(t.Context(), "checkout")
	span.End()
	return r
}

func TestCancelDuringShutdownInterruptsExport(t *testing.T) {
	defer goleak.VerifyNone(t, goleak.IgnoreCurrent())
	t.Setenv("OTEL_BSP_SCHEDULE_DELAY", "3600000")
	t.Setenv("OTEL_BSP_MAX_EXPORT_BATCH_SIZE", "512")
	guard, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	ctx, cancel := context.WithCancel(guard)
	defer cancel()
	disconnected := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		cancel()
		select {
		case <-r.Context().Done():
			close(disconnected)
		case <-guard.Done():
		}
	}))
	defer srv.Close()
	r := runtimeWithSpan(t, srv.URL)
	if err := r.Shutdown(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Shutdown = %v, want context.Canceled", err)
	}
	select {
	case <-disconnected:
	case <-guard.Done():
		t.Fatal("Collector request remained active after cancellation")
	}
}

func TestShutdownReturnsFinalExportError(t *testing.T) {
	t.Setenv("OTEL_BSP_SCHEDULE_DELAY", "3600000")
	t.Setenv("OTEL_BSP_MAX_EXPORT_BATCH_SIZE", "512")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "rejected", http.StatusBadRequest)
	}))
	defer srv.Close()
	r := runtimeWithSpan(t, srv.URL)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := r.Shutdown(ctx); err == nil || !strings.Contains(err.Error(), "400") {
		t.Fatalf("Shutdown = %v, want Collector rejection", err)
	}
}

// Notify the test once the shutdown path starts using its context.
type shutdownContext struct {
	context.Context
	once    sync.Once
	started chan struct{}
}

func (c *shutdownContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.started) })
	return c.Context.Done()
}

func TestShutdownReturnsInFlightExportError(t *testing.T) {
	t.Setenv("OTEL_BSP_MAX_EXPORT_BATCH_SIZE", "1")
	base, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ctx := &shutdownContext{Context: base, started: make(chan struct{})}
	requested := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(requested)
		select {
		case <-ctx.started:
			http.Error(w, "rejected", http.StatusBadRequest)
		case <-base.Done():
		}
	}))
	defer srv.Close()
	r := runtimeWithSpan(t, srv.URL)
	select {
	case <-requested:
	case <-base.Done():
		t.Fatal("batch did not reach the Collector")
	}
	if err := r.Shutdown(ctx); err == nil || !strings.Contains(err.Error(), "400") {
		t.Fatalf("Shutdown = %v, want in-flight Collector rejection", err)
	}
}
