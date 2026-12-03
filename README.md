# observability

`github.com/goairix/observability/httptrace` 为标准 `net/http` handler 添加服务端追踪。可传入 `http.ServeMux`、Gin engine 或业务 handler。

```go
import (
    "net/http"

    "github.com/goairix/observability/httptrace"
    "go.opentelemetry.io/otel/trace"
)

func handler(tp trace.TracerProvider) http.Handler {
    mux := http.NewServeMux()
    mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
        span := trace.SpanFromContext(r.Context())
        w.Header().Set("X-Trace-Id", span.SpanContext().TraceID().String())
        w.WriteHeader(http.StatusOK)
    })
    return httptrace.NewHandler(mux, tp)
}
```

包装器默认从 W3C `traceparent`、`tracestate` 和 `baggage` 提取上下文。传入 `httptrace.WithLegacyHeaders()` 可同时接受 `X-Trace-Id` 和 `X-Span-Id`。已有服务使用其他请求头时，可以按 trace ID、span ID 的顺序指定名称。

```go
handler := httptrace.NewHandler(mux, tp, httptrace.WithLegacyHeaderNames("X-Request-Trace", "X-Request-Span"))
```

每个空名称使用该项的默认值。指定的两个头共同标识父 span；两套格式指向同一父 span 时保留 W3C 标志和状态。兼容头有效但冲突时采用兼容头，无效时回退到 W3C。

每个请求创建一个 server span。默认关闭包装器的 HTTP 指标，服务可以沿用已有指标。服务负责创建并关闭传入的 TracerProvider。
