package observability

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	otellog "go.opentelemetry.io/otel/log"
	lognoop "go.opentelemetry.io/otel/log/noop"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/sdk/resource"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
)

type testSignal struct {
	kind              SignalKind
	invalid, startErr error
	resource          *resource.Resource
	stop              func(context.Context) error
}

func (s *testSignal) Kind() SignalKind { return s.kind }
func (s *testSignal) Validate() error  { return s.invalid }
func (s *testSignal) Start(_ context.Context, res *resource.Resource) (Providers, func(context.Context) error, error) {
	s.resource = res
	return Providers{tracenoop.NewTracerProvider(), metricnoop.NewMeterProvider(), lognoop.NewLoggerProvider()}, s.stop, s.startErr
}

func TestNewValidatesBeforeStarting(t *testing.T) {
	bad := errors.New("invalid config")
	for _, tc := range []struct {
		name string
		last Signal
		want string
	}{
		{"invalid", &testSignal{kind: KindMetrics, invalid: bad}, "metrics"},
		{"duplicate", &testSignal{kind: KindTrace}, "trace"},
		{"unknown", &testSignal{kind: "other"}, "other"},
		{"nil", nil, "nil"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first := &testSignal{kind: KindTrace}
			_, err := New(t.Context(), Service{}, first, tc.last)
			if err == nil || !strings.Contains(err.Error(), tc.want) || first.resource != nil {
				t.Fatalf("New error = %v, first started = %v", err, first.resource != nil)
			}
			if tc.name == "invalid" && !errors.Is(err, bad) {
				t.Fatalf("lost validation error: %v", err)
			}
		})
	}
}

func TestResourcePerService(t *testing.T) {
	var resources []*resource.Resource
	for _, name := range []string{"order", "user"} {
		a, b := &testSignal{kind: KindLog}, &testSignal{kind: KindTrace}
		r, err := New(t.Context(), Service{Name: name}, a, b)
		if err != nil || a.resource == nil || a.resource != b.resource {
			t.Fatalf("shared resource = %v, %v; error = %v", a.resource, b.resource, err)
		}
		resources = append(resources, a.resource)
		if err := r.Shutdown(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	for i, name := range []string{"order", "user"} {
		got, _ := resources[i].Set().Value("service.name")
		if got.AsString() != name {
			t.Errorf("service.name = %q, want %q", got.AsString(), name)
		}
	}
}

func TestOmittedSignals(t *testing.T) {
	r, err := New(t.Context(), Service{Name: "empty"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, span := r.TracerProvider.Tracer("test").Start(t.Context(), "noop")
	if span.IsRecording() {
		t.Error("omitted trace provider is recording")
	}
	counter, err := r.MeterProvider.Meter("test").Int64Counter("calls")
	if err != nil {
		t.Fatal(err)
	}
	counter.Add(ctx, 1)
	r.LoggerProvider.Logger("test").Emit(ctx, otellog.Record{})
	span.End()
	if err := r.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestServiceInheritsDefaultResource(t *testing.T) {
	defaults := resource.Default().Set()
	for _, service := range []Service{{}, {Name: "order"}, {Name: "order", Version: "2", Environment: "staging"}} {
		s := &testSignal{kind: KindTrace}
		r, err := New(t.Context(), service, s)
		if err != nil {
			t.Fatal(err)
		}
		for key, override := range map[attribute.Key]string{
			"service.name": service.Name, "service.version": service.Version, "env": service.Environment,
		} {
			want, present := defaults.Value(key)
			if override != "" {
				want, present = attribute.StringValue(override), true
			}
			got, ok := s.resource.Set().Value(key)
			if ok != present || got.AsString() != want.AsString() {
				t.Errorf("Service %+v: %s = %q (present %t), want %q (present %t)", service, key, got.AsString(), ok, want.AsString(), present)
			}
		}
		if err := r.Shutdown(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}

func TestShutdownAfterPartialStart(t *testing.T) {
	startErr, closeErr := errors.New("startup"), errors.New("cleanup")
	var order []SignalKind
	first := &testSignal{kind: KindLog, stop: func(context.Context) error {
		order = append(order, KindLog)
		return nil
	}}
	second := &testSignal{kind: KindMetrics, stop: func(context.Context) error {
		order = append(order, KindMetrics)
		return closeErr
	}}
	_, err := New(t.Context(), Service{}, first, second, &testSignal{kind: KindTrace, startErr: startErr})
	if !errors.Is(err, startErr) || !errors.Is(err, closeErr) || !slices.Equal(order, []SignalKind{KindMetrics, KindLog}) {
		t.Fatalf("New error = %v, shutdown order = %v", err, order)
	}
}

func TestConcurrentShutdown(t *testing.T) {
	failure := errors.New("shutdown failed")
	started, release := make(chan struct{}), make(chan struct{})
	var order []SignalKind
	r, err := New(t.Context(), Service{}, &testSignal{kind: KindTrace, stop: func(context.Context) error {
		order = append(order, KindTrace)
		return nil
	}}, &testSignal{kind: KindMetrics, stop: func(context.Context) error {
		order = append(order, KindMetrics)
		close(started)
		<-release
		return failure
	}})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if err := r.Shutdown(t.Context()); !errors.Is(err, failure) {
				t.Errorf("Shutdown = %v", err)
			}
		})
	}
	<-started
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := r.Shutdown(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("waiting Shutdown = %v", err)
	}
	close(release)
	wg.Wait()
	for range 32 {
		if err := r.Shutdown(ctx); !errors.Is(err, failure) {
			t.Fatalf("completed Shutdown = %v, want original error", err)
		}
	}
	if !slices.Equal(order, []SignalKind{KindMetrics, KindTrace}) {
		t.Errorf("shutdown order = %v", order)
	}
}
