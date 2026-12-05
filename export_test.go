package observability_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/goairix/observability"
	"github.com/goairix/observability/log"
	"github.com/goairix/observability/metrics"
	"github.com/goairix/observability/trace"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	otellog "go.opentelemetry.io/otel/log"
	collectlog "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	collectmetric "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	collecttrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	"google.golang.org/protobuf/proto"
)

type request struct {
	path     string
	body     []byte
	encoding string
}

func receiver(t *testing.T, tls bool) (*httptest.Server, <-chan request) {
	t.Helper()
	requests := make(chan request, 32)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload io.Reader = r.Body
		if r.Header.Get("Content-Encoding") == "gzip" {
			zipped, err := gzip.NewReader(r.Body)
			if err != nil {
				t.Errorf("opening gzip payload: %v", err)
				http.Error(w, "invalid gzip", http.StatusBadRequest)
				return
			}
			defer func() {
				if err := zipped.Close(); err != nil {
					t.Errorf("closing gzip payload: %v", err)
				}
			}()
			payload = zipped
		}
		body, err := io.ReadAll(payload)
		if err != nil {
			t.Errorf("reading OTLP request: %v", err)
			return
		}
		if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/x-protobuf" {
			t.Errorf("unexpected OTLP request: %s, %s", r.Method, r.Header.Get("Content-Type"))
		}
		select {
		case requests <- request{path: r.URL.EscapedPath(), body: body, encoding: r.Header.Get("Content-Encoding")}:
		default:
			t.Error("too many OTLP requests")
		}
		w.Header().Set("Content-Type", "application/x-protobuf")
		w.WriteHeader(http.StatusOK)
	})
	var srv *httptest.Server
	if tls {
		srv = httptest.NewTLSServer(handler)
	} else {
		srv = httptest.NewServer(handler)
	}
	t.Cleanup(srv.Close)
	return srv, requests
}

func bounded(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func trustTestCertificate(t *testing.T, srv *httptest.Server) {
	t.Helper()
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	ca := filepath.Join(t.TempDir(), "collector.pem")
	if err := os.WriteFile(ca, cert, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OTEL_EXPORTER_OTLP_CERTIFICATE", ca)
}

func only[T any](t *testing.T, items []T) T {
	t.Helper()
	if len(items) != 1 {
		t.Fatalf("expected one %T, got %d", *new(T), len(items))
	}
	return items[0]
}

func decode(t *testing.T, body []byte, msg proto.Message) {
	t.Helper()
	if err := proto.Unmarshal(body, msg); err != nil {
		t.Fatal(err)
	}
}

func TestOTLPExport(t *testing.T) {
	tp, mp, lp := otel.GetTracerProvider(), otel.GetMeterProvider(), otel.GetLoggerProvider()
	for _, tc := range []struct {
		name                string
		trace, metrics, log bool
		prefix              string
	}{
		{"all", true, true, true, ""},
		{"gzip", true, true, true, ""},
		{"https", true, true, true, "/tenant"},
		{"trace", true, false, false, "/tenant"},
		{"metrics", false, true, false, "/tenant"},
		{"log", false, false, true, "/tenant"},
		{"off", false, false, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "gzip" {
				for _, signal := range []string{"TRACES", "METRICS", "LOGS"} {
					t.Setenv("OTEL_EXPORTER_OTLP_"+signal+"_COMPRESSION", "gzip")
				}
			}
			srv, requests := receiver(t, tc.name == "https")
			t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", srv.URL)
			if srv.TLS != nil {
				trustTestCertificate(t, srv)
			}
			endpoint := func(signal string) string {
				if tc.prefix != "" {
					return srv.URL + tc.prefix + "/" + signal
				}
				if signal == "logs" {
					return srv.Listener.Addr().String()
				}
				return srv.URL
			}
			service := observability.Service{Name: tc.name, Version: "1.2", Environment: "dev"}
			r, err := observability.New(t.Context(), service,
				trace.New(trace.Config{Enabled: tc.trace, Endpoint: endpoint("traces")}),
				metrics.New(metrics.Config{Enabled: tc.metrics, Endpoint: endpoint("metrics"), Interval: time.Hour}),
				log.New(log.Config{Enabled: tc.log, Endpoint: endpoint("logs")}),
			)
			if err != nil {
				t.Fatal(err)
			}
			ctx, span := r.TracerProvider.Tracer("test").Start(t.Context(), "checkout")
			traceID := span.SpanContext().TraceID()
			spanID := span.SpanContext().SpanID()
			if !span.IsRecording() || !span.SpanContext().IsSampled() || !traceID.IsValid() {
				t.Fatal("expected a sampled local span")
			}
			counter, err := r.MeterProvider.Meter("test").Int64Counter("orders")
			if err != nil {
				t.Fatal(err)
			}
			counter.Add(ctx, 3)
			var record otellog.Record
			record.SetBody(attribute.StringValue("order created"))
			r.LoggerProvider.Logger("test").Emit(ctx, record)
			span.End()
			if err := r.Shutdown(bounded(t)); err != nil {
				t.Fatal(err)
			}

			prefix := tc.prefix
			if prefix == "" {
				prefix = "/v1"
			}
			want := map[string]bool{"traces": tc.trace, "metrics": tc.metrics, "logs": tc.log}
			for len(requests) > 0 {
				req := <-requests
				if tc.name == "gzip" && req.encoding != "gzip" {
					t.Fatalf("%s Content-Encoding = %q, want gzip", req.path, req.encoding)
				}
				signal := path.Base(req.path)
				if !want[signal] || req.path != prefix+"/"+signal {
					t.Fatalf("unexpected export to %s", req.path)
				}
				delete(want, signal)
				var res *resourcepb.Resource
				switch signal {
				case "traces":
					var data collecttrace.ExportTraceServiceRequest
					decode(t, req.body, &data)
					rs := only(t, data.ResourceSpans)
					s := only(t, only(t, rs.ScopeSpans).Spans)
					if s.Name != "checkout" || !bytes.Equal(s.TraceId, traceID[:]) {
						t.Errorf("unexpected span %v", s)
					}
					res = rs.Resource
				case "metrics":
					var data collectmetric.ExportMetricsServiceRequest
					decode(t, req.body, &data)
					rm := only(t, data.ResourceMetrics)
					m := only(t, only(t, rm.ScopeMetrics).Metrics)
					if m.Name != "orders" || only(t, m.GetSum().GetDataPoints()).GetAsInt() != 3 {
						t.Errorf("unexpected metric %v", m)
					}
					res = rm.Resource
				case "logs":
					var data collectlog.ExportLogsServiceRequest
					decode(t, req.body, &data)
					rl := only(t, data.ResourceLogs)
					rec := only(t, only(t, rl.ScopeLogs).LogRecords)
					if rec.GetBody().GetStringValue() != "order created" || !bytes.Equal(rec.TraceId, traceID[:]) || !bytes.Equal(rec.SpanId, spanID[:]) {
						t.Errorf("unexpected log %v", rec)
					}
					res = rl.Resource
				}
				attrs := map[string]string{}
				for _, kv := range res.GetAttributes() {
					attrs[kv.Key] = kv.Value.GetStringValue()
				}
				if attrs["service.name"] != service.Name || attrs["service.version"] != service.Version || attrs["env"] != service.Environment {
					t.Errorf("unexpected resource %v", attrs)
				}
			}
			for sig, missing := range want {
				if missing {
					t.Errorf("no %s export", sig)
				}
			}
		})
	}
	if otel.GetTracerProvider() != tp || otel.GetMeterProvider() != mp || otel.GetLoggerProvider() != lp {
		t.Error("global providers changed")
	}
}

func TestServicesExportIndependently(t *testing.T) {
	srv, requests := receiver(t, false)
	var runtimes []*observability.Runtime
	for _, name := range []string{"order", "user"} {
		r, err := observability.New(t.Context(), observability.Service{Name: name},
			trace.New(trace.Config{Enabled: true, Endpoint: srv.URL}))
		if err != nil {
			t.Fatal(err)
		}
		runtimes = append(runtimes, r)
	}
	for i, name := range []string{"order", "user"} {
		r := runtimes[i]
		_, span := r.TracerProvider.Tracer("test").Start(t.Context(), name)
		span.End()
		if err := r.Shutdown(bounded(t)); err != nil {
			t.Fatal(err)
		}
		select {
		case req := <-requests:
			var data collecttrace.ExportTraceServiceRequest
			decode(t, req.body, &data)
			rs := only(t, data.ResourceSpans)
			var service string
			for _, kv := range rs.GetResource().GetAttributes() {
				if kv.Key == "service.name" {
					service = kv.Value.GetStringValue()
				}
			}
			if service != name {
				t.Errorf("service.name = %q, want %q", service, name)
			}
		default:
			t.Fatalf("%s did not flush its trace", name)
		}
	}
}

func TestSignalValidation(t *testing.T) {
	for _, tc := range []struct {
		name   string
		signal observability.Signal
	}{
		{"trace", trace.New(trace.Config{Enabled: true})},
		{"metrics", metrics.New(metrics.Config{Enabled: true})},
		{"log", log.New(log.Config{Enabled: true})},
	} {
		_, err := observability.New(t.Context(), observability.Service{}, tc.signal)
		if err == nil || !strings.Contains(err.Error(), tc.name) || !strings.Contains(err.Error(), "endpoint") {
			t.Errorf("invalid %s config: %v", tc.name, err)
		}
	}
	r, err := observability.New(t.Context(), observability.Service{}, trace.New(trace.Config{}), metrics.New(metrics.Config{}), log.New(log.Config{}))
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Shutdown(bounded(t)); err != nil {
		t.Fatal(err)
	}
	_, err = observability.New(t.Context(), observability.Service{}, metrics.New(metrics.Config{}), metrics.New(metrics.Config{Enabled: true, Endpoint: "http://localhost"}))
	if err == nil || !strings.Contains(err.Error(), "duplicate metrics") {
		t.Fatalf("duplicate metrics: %v", err)
	}
}

func TestMetricsInterval(t *testing.T) {
	srv, requests := receiver(t, false)
	ctx := bounded(t)
	r, err := observability.New(ctx, observability.Service{Name: "timer"}, metrics.New(metrics.Config{Enabled: true, Endpoint: srv.URL, Interval: 10 * time.Millisecond}))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := r.Shutdown(bounded(t)); err != nil {
			t.Error(err)
		}
	}()
	counter, err := r.MeterProvider.Meter("test").Int64Counter("orders")
	if err != nil {
		t.Fatal(err)
	}
	counter.Add(ctx, 1)
	select {
	case req := <-requests:
		if req.path != "/v1/metrics" {
			t.Fatalf("unexpected export %s", req.path)
		}
	case <-ctx.Done():
		t.Fatal("no periodic export before shutdown")
	}
}

func TestHTTPSRejectsUntrustedCollector(t *testing.T) {
	srv, requests := receiver(t, true)
	r, err := observability.New(t.Context(), observability.Service{Name: "tls"}, metrics.New(metrics.Config{Enabled: true, Endpoint: srv.URL, Interval: time.Hour}))
	if err != nil {
		t.Fatal(err)
	}
	counter, err := r.MeterProvider.Meter("test").Int64Counter("orders")
	if err != nil {
		t.Fatal(err)
	}
	counter.Add(t.Context(), 1)
	err = r.Shutdown(bounded(t))
	var unknown x509.UnknownAuthorityError
	if !errors.As(err, &unknown) || len(requests) != 0 {
		t.Fatalf("TLS export: error = %v, requests = %d", err, len(requests))
	}
}
