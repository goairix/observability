package otlp

import (
	"context"

	"github.com/goairix/observability"
	"go.opentelemetry.io/otel/sdk/resource"
)

type startFunc func(context.Context, *resource.Resource, string) (observability.Providers, func(context.Context) error, error)

type signal struct {
	kind     observability.SignalKind
	endpoint string
	err      error
	start    startFunc
}

// InvalidSignal reports a signal-specific configuration error during runtime validation.
func InvalidSignal(kind observability.SignalKind, err error) observability.Signal {
	return signal{kind: kind, err: err}
}

// NewSignal validates and stores the URL once. An empty URL passed to start
// means that the caller explicitly disabled export.
func NewSignal(kind observability.SignalKind, enabled bool, protocol observability.Protocol, raw, path string, start startFunc) observability.Signal {
	s := signal{kind: kind, start: start}
	if enabled {
		s.endpoint, s.err = Endpoint(raw, path, kind == observability.KindLog, protocol)
	}
	return s
}

func (s signal) Kind() observability.SignalKind { return s.kind }
func (s signal) Validate() error                { return s.err }
func (s signal) Start(ctx context.Context, res *resource.Resource) (observability.Providers, func(context.Context) error, error) {
	if s.err != nil {
		return observability.Providers{}, nil, s.err
	}
	return s.start(ctx, res, s.endpoint)
}
