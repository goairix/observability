package httptrace_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/baggage"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/goairix/observability/httptrace"
)

type countingMeterProvider struct {
	noop.MeterProvider
	calls int
}

func (p *countingMeterProvider) Meter(name string, opts ...metric.MeterOption) metric.Meter {
	p.calls++
	return p.MeterProvider.Meter(name, opts...)
}

func shutdownTracerProvider(t *testing.T, tp *sdktrace.TracerProvider) {
	t.Helper()
	if err := tp.Shutdown(t.Context()); err != nil {
		t.Errorf("shutting down tracer provider: %v", err)
	}
}

func TestTracingDoesNotRegisterHTTPMetricsByDefault(t *testing.T) {
	previous := otel.GetMeterProvider()
	t.Cleanup(func() { otel.SetMeterProvider(previous) })
	mp := &countingMeterProvider{}
	otel.SetMeterProvider(mp)
	handler := httptrace.NewHandler(http.NotFoundHandler(), otel.GetTracerProvider())
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
	if mp.calls != 0 {
		t.Fatalf("registered %d meters on the application's provider", mp.calls)
	}
}

func TestServeMuxTrace(t *testing.T) {
	const w3c = "0123456789abcdef0123456789abcdef"
	const legacy = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const parent = "1122334455667788"
	const traceparent = "00-" + w3c + "-" + parent + "-00"
	for _, tc := range []struct {
		name, w3c, oldTrace, oldSpan, wantParent string
		compat, wantSampled, wantState           bool
	}{
		{"w3c", traceparent, legacy, parent, w3c, false, false, true},
		{"legacy disabled", "", legacy, parent, "", false, false, false},
		{"legacy only", "", legacy, parent, legacy, true, true, false},
		{"conflict", traceparent, legacy, parent, legacy, true, true, false},
		{"same parent", traceparent, w3c, parent, w3c, true, false, true},
		{"invalid legacy", traceparent, "bad", parent, w3c, true, false, true},
		{"missing legacy span", traceparent, legacy, "", w3c, true, false, true},
		{"no valid parent", "broken", legacy, "bad", "", true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := tracetest.NewSpanRecorder()
			tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec), sdktrace.WithSampler(sdktrace.AlwaysSample()))
			defer shutdownTracerProvider(t, tp)
			mux := http.NewServeMux()
			mux.HandleFunc("GET /orders/{id}", func(w http.ResponseWriter, r *http.Request) {
				if got := baggage.FromContext(r.Context()).Member("tenant").Value(); got != "demo" {
					t.Errorf("baggage = %q", got)
				}
				if !trace.SpanContextFromContext(r.Context()).IsValid() {
					t.Error("handler received no span")
				}
				w.WriteHeader(http.StatusServiceUnavailable)
			})
			var opts []otelhttp.Option
			if tc.compat {
				opts = append(opts, httptrace.WithLegacyHeaders())
			}
			handler := httptrace.NewHandler(mux, tp, opts...)
			r := httptest.NewRequest("GET", "/orders/42", nil)
			r.Header.Set("traceparent", tc.w3c)
			r.Header.Set("tracestate", "test=value")
			r.Header.Set("baggage", "tenant=demo")
			r.Header.Set("X-Trace-Id", tc.oldTrace)
			r.Header.Set("X-Span-Id", tc.oldSpan)
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			spans := rec.Ended()
			if len(spans) != 1 {
				t.Fatalf("ended spans = %d, want 1", len(spans))
			}
			span := spans[0]
			if span.Name() != "GET /orders/{id}" || span.SpanKind() != trace.SpanKindServer || span.Status().Code != codes.Error || w.Code != 503 {
				t.Errorf("name=%q kind=%v status=%v http=%d", span.Name(), span.SpanKind(), span.Status(), w.Code)
			}
			p := span.Parent()
			if tc.wantParent == "" {
				if p.IsValid() {
					t.Error("expected a root span")
				}
			} else if !p.IsRemote() || p.TraceID().String() != tc.wantParent || p.SpanID().String() != parent || p.IsSampled() != tc.wantSampled || (p.TraceState().Get("test") == "value") != tc.wantState {
				t.Errorf("unexpected parent %v", p)
			}
			handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/unknown/42", nil))
			if got := rec.Ended()[1].Name(); got != "GET" {
				t.Errorf("unmatched span name = %q", got)
			}
		})
	}
}

func TestLegacyHeaderNames(t *testing.T) {
	const customID = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const defaultID = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	const w3cID = "cccccccccccccccccccccccccccccccc"
	const customSpan = "1111111111111111"
	const defaultSpan = "2222222222222222"
	const w3cSpan = "3333333333333333"
	for _, tc := range []struct {
		name, traceHeader, spanHeader, customValue, wantTrace, wantSpan string
	}{
		{"custom pair", "x-request-trace", "x-request-span", customID, customID, customSpan},
		{"invalid custom pair falls back to W3C", "X-Request-Trace", "X-Request-Span", "invalid", w3cID, w3cSpan},
		{"empty trace name", "", "X-Request-Span", customID, defaultID, customSpan},
		{"empty span name", "X-Request-Trace", "", customID, customID, defaultSpan},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := tracetest.NewSpanRecorder()
			tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
			defer shutdownTracerProvider(t, tp)
			handler := httptrace.NewHandler(http.NotFoundHandler(), tp, httptrace.WithLegacyHeaderNames(tc.traceHeader, tc.spanHeader))
			r := httptest.NewRequest("GET", "/", nil)
			r.Header.Set("traceparent", "00-"+w3cID+"-"+w3cSpan+"-01")
			r.Header.Set("X-Trace-Id", defaultID)
			r.Header.Set("X-Span-Id", defaultSpan)
			r.Header.Set("X-Request-Trace", tc.customValue)
			r.Header.Set("X-Request-Span", customSpan)
			handler.ServeHTTP(httptest.NewRecorder(), r)
			p := rec.Ended()[0].Parent()
			if !p.IsRemote() || p.TraceID().String() != tc.wantTrace || p.SpanID().String() != tc.wantSpan {
				t.Fatalf("parent = %v, want %s/%s", p, tc.wantTrace, tc.wantSpan)
			}
		})
	}
}
