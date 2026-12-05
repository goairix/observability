package observability_test

import (
	"context"
	"errors"
	"net"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/goairix/observability"
	"github.com/goairix/observability/log"
	"github.com/goairix/observability/metrics"
	"github.com/goairix/observability/trace"
	"go.opentelemetry.io/otel/attribute"
	otellog "go.opentelemetry.io/otel/log"
	collectlog "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	collectmetric "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	collecttrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// The generated services decode the incoming protobuf before the interceptor runs.
func grpcReceiver(t *testing.T, tls bool) (string, <-chan any) {
	t.Helper()
	requests := make(chan any, 8)
	server := grpc.NewServer(grpc.UnaryInterceptor(func(_ context.Context, req any, _ *grpc.UnaryServerInfo, _ grpc.UnaryHandler) (any, error) {
		requests <- req
		switch req.(type) {
		case *collecttrace.ExportTraceServiceRequest:
			return &collecttrace.ExportTraceServiceResponse{}, nil
		case *collectmetric.ExportMetricsServiceRequest:
			return &collectmetric.ExportMetricsServiceResponse{}, nil
		case *collectlog.ExportLogsServiceRequest:
			return &collectlog.ExportLogsServiceResponse{}, nil
		default:
			panic("unexpected Collector service")
		}
	}))
	collecttrace.RegisterTraceServiceServer(server, &collecttrace.UnimplementedTraceServiceServer{})
	collectmetric.RegisterMetricsServiceServer(server, &collectmetric.UnimplementedMetricsServiceServer{})
	collectlog.RegisterLogsServiceServer(server, &collectlog.UnimplementedLogsServiceServer{})
	return startGRPCServer(t, server, tls), requests
}

func startGRPCServer(t *testing.T, server *grpc.Server, tls bool) string {
	t.Helper()
	if tls {
		t.Cleanup(server.Stop)
		srv := httptest.NewUnstartedServer(server)
		srv.EnableHTTP2 = true
		srv.StartTLS()
		t.Cleanup(srv.Close)
		trustTestCertificate(t, srv)
		return srv.URL
	}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- server.Serve(lis) }()
	t.Cleanup(func() {
		server.Stop()
		if err := <-serveErr; err != nil && !errors.Is(err, grpc.ErrServerStopped) {
			t.Errorf("serving gRPC requests: %v", err)
		}
	})
	return "http://" + lis.Addr().String()
}

func TestGRPCTraceShutdownReturnsCollectorError(t *testing.T) {
	t.Setenv("OTEL_BSP_SCHEDULE_DELAY", "3600000")
	t.Setenv("OTEL_BSP_MAX_EXPORT_BATCH_SIZE", "512")
	// A Collector without a trace receiver rejects the call with Unimplemented.
	target := startGRPCServer(t, grpc.NewServer(), false)
	r, err := observability.New(t.Context(), observability.Service{Name: "order"},
		trace.New(trace.Config{Enabled: true, Protocol: observability.ProtocolGRPC, Endpoint: target}))
	if err != nil {
		t.Fatal(err)
	}
	_, span := r.TracerProvider.Tracer("test").Start(t.Context(), "checkout")
	span.End()
	if err := r.Shutdown(bounded(t)); status.Code(err) != codes.Unimplemented {
		t.Fatalf("Shutdown = %v, want gRPC Unimplemented", err)
	}
}

func TestProtocolValidation(t *testing.T) {
	for _, tc := range []struct {
		signal observability.Signal
		field  string
	}{
		{trace.New(trace.Config{Enabled: true, Protocol: "unknown", Endpoint: "http://collector"}), "protocol"},
		{metrics.New(metrics.Config{Enabled: true, Protocol: observability.ProtocolGRPC, Endpoint: "https://collector/v1/metrics"}), "endpoint"},
		{log.New(log.Config{Enabled: true, Protocol: observability.ProtocolGRPC}), "endpoint"},
	} {
		_, err := observability.New(t.Context(), observability.Service{}, tc.signal)
		if err == nil || !strings.Contains(err.Error(), tc.field) || !strings.Contains(err.Error(), string(tc.signal.Kind())) {
			t.Errorf("expected %s %s validation error, got %v", tc.signal.Kind(), tc.field, err)
		}
	}
	r, err := observability.New(t.Context(), observability.Service{}, trace.New(trace.Config{Protocol: observability.ProtocolGRPC}),
		metrics.New(metrics.Config{Protocol: observability.ProtocolGRPC}), log.New(log.Config{Protocol: observability.ProtocolGRPC}))
	if err != nil {
		t.Fatal(err)
	}
	_, span := r.TracerProvider.Tracer("test").Start(t.Context(), "local")
	if !span.SpanContext().IsValid() {
		t.Error("disabled export lost the local span")
	}
	span.End()
	if err := r.Shutdown(bounded(t)); err != nil {
		t.Fatal(err)
	}
}

func TestGRPCRejectsUntrustedCollector(t *testing.T) {
	target, requests := grpcReceiver(t, true)
	t.Setenv("OTEL_EXPORTER_OTLP_CERTIFICATE", "")
	r, err := observability.New(t.Context(), observability.Service{Name: "tls"},
		metrics.New(metrics.Config{Enabled: true, Protocol: observability.ProtocolGRPC, Endpoint: target, Interval: time.Hour}))
	if err != nil {
		t.Fatal(err)
	}
	counter, err := r.MeterProvider.Meter("test").Int64Counter("orders")
	if err != nil {
		t.Fatal(err)
	}
	counter.Add(t.Context(), 1)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if err := r.Shutdown(ctx); err == nil || len(requests) != 0 {
		t.Fatalf("untrusted TLS export: err=%v, requests=%d", err, len(requests))
	}
}

func TestGRPCExport(t *testing.T) {
	for _, name := range []string{"plaintext", "tls", "mixed"} {
		t.Run(name, func(t *testing.T) {
			target, requests := grpcReceiver(t, name == "tls")
			metric := metrics.Config{Enabled: true, Protocol: observability.ProtocolGRPC, Endpoint: target, Interval: time.Hour}
			var httpRequests <-chan request
			if name == "mixed" {
				srv, received := receiver(t, false)
				metric.Protocol, metric.Endpoint, httpRequests = observability.ProtocolHTTPProtobuf, srv.URL, received
			}
			r, err := observability.New(t.Context(), observability.Service{Name: "orders"},
				trace.New(trace.Config{Enabled: true, Protocol: observability.ProtocolGRPC, Endpoint: target}),
				metrics.New(metric),
				log.New(log.Config{Enabled: true, Protocol: observability.ProtocolGRPC, Endpoint: target}),
			)
			if err != nil {
				t.Fatal(err)
			}
			ctx, span := r.TracerProvider.Tracer("test").Start(t.Context(), "checkout")
			counter, err := r.MeterProvider.Meter("test").Int64Counter("orders")
			if err != nil {
				t.Fatal(err)
			}
			counter.Add(ctx, 3)
			var rec otellog.Record
			rec.SetBody(attribute.StringValue("created"))
			r.LoggerProvider.Logger("test").Emit(ctx, rec)
			span.End()
			if err := r.Shutdown(bounded(t)); err != nil {
				t.Fatal(err)
			}
			var traces, measurements, logs int
			for len(requests) > 0 {
				switch req := (<-requests).(type) {
				case *collecttrace.ExportTraceServiceRequest:
					if s := only(t, only(t, only(t, req.ResourceSpans).ScopeSpans).Spans); s.Name != "checkout" {
						t.Fatal(s)
					}
					traces++
				case *collectmetric.ExportMetricsServiceRequest:
					m := only(t, only(t, only(t, req.ResourceMetrics).ScopeMetrics).Metrics)
					if only(t, m.GetSum().GetDataPoints()).GetAsInt() != 3 {
						t.Fatal(m)
					}
					measurements++
				case *collectlog.ExportLogsServiceRequest:
					entry := only(t, only(t, only(t, req.ResourceLogs).ScopeLogs).LogRecords)
					if entry.GetBody().GetStringValue() != "created" {
						t.Fatal(entry)
					}
					logs++
				}
			}
			if name == "mixed" {
				if len(httpRequests) != 1 || (<-httpRequests).path != "/v1/metrics" {
					t.Fatal("expected one HTTP metric export")
				}
				measurements++
			}
			if traces != 1 || measurements != 1 || logs != 1 {
				t.Fatalf("exports: traces=%d metrics=%d logs=%d", traces, measurements, logs)
			}
		})
	}
}
