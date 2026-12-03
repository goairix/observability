# observability

`github.com/goairix/observability` 为 Go 服务组装 OpenTelemetry 追踪、指标和日志。按需导入信号包，通过返回的 provider 埋点。模块要求 Go 1.26.11 或更高版本。

| 包 | 用途 |
| --- | --- |
| `trace` | 创建本地 span，按需批量导出。关闭上报时仍生成可关联的 trace ID。 |
| `metrics` | 周期导出指标，通过 `Interval` 指定上报间隔。 |
| `log` | 批量导出 OTel 日志。用包含 span 的 context 调用 `Emit` 可关联追踪。 |
| `httptrace` | 为标准 `net/http` handler 添加追踪。 |

## 只上报指标

下面的服务创建一个计数器，退出时为剩余数据预留 5 秒上报。运行示例时在本机 4318 端口启动支持 OTLP/HTTP 的 Collector。

```go
package main

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/goairix/observability"
	"github.com/goairix/observability/metrics"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() (err error) {
	ctx := context.Background()
	rt, err := observability.New(ctx,
		observability.Service{Name: "order", Version: "1.0", Environment: "dev"},
		metrics.New(metrics.Config{Enabled: true, Endpoint: "http://localhost:4318", Interval: 15 * time.Second}),
	)
	if err != nil {
		return err
	}
	defer func() {
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		err = errors.Join(err, rt.Shutdown(shutdown))
	}()

	orders, err := rt.MeterProvider.Meter("checkout").Int64Counter("orders.created")
	if err != nil {
		return err
	}
	orders.Add(ctx, 1)
	return nil
}
```

每个实例可以同时传入 `trace.New(...)`、`metrics.New(...)` 和 `log.New(...)`，每种信号最多一份。三者共用 `service.name`、`service.version` 和 `env`。`Service` 仅覆盖非空字段，其余沿用 OTel 默认资源，包括部署通过 `OTEL_SERVICE_NAME` 和 `OTEL_RESOURCE_ATTRIBUTES` 设置的值。用 `trace.New(trace.Config{})` 可只在本地追踪。未选的信号提供空操作 provider。实例可以共存，需要全局 provider 的应用自行安装。

`Enabled: true` 时需要填写 OTLP/HTTP 地址。根地址自动补上对应的 `/v1/traces`、`/v1/metrics` 或 `/v1/logs`，也可直接指定采集路径。对于含查询参数、用户凭据或 SDK 会改写的路径（例如编码斜杠 `%2F`）的地址，初始化会返回错误。HTTPS 验证服务端证书。日志兼容裸 `host:port`，按 HTTP 连接。

追踪组件停机时会等待在途请求并刷新队列。此期间发生的首个导出错误会返回给 `Runtime.Shutdown` 的调用方。停机期限耗尽时会中断导出，尚未送达的 span 可能丢失。

## HTTP 服务端追踪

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
