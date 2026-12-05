# observability

`github.com/goairix/observability` 为 Go 服务组装 OpenTelemetry 追踪、指标和日志。按需导入信号包，通过返回的 provider 埋点。模块要求 Go 1.26.11 或更高版本。

| 包 | 用途 |
| --- | --- |
| `trace` | 创建本地 span，按需批量导出。关闭上报时仍生成可关联的 trace ID。 |
| `metrics` | 周期导出指标，通过 `Interval` 指定上报间隔。 |
| `log` | 批量导出 OTel 日志。用包含 span 的 context 调用 `Emit` 可关联追踪。 |
| `otelzap` | 用 `New(localCore, scope, provider, opts...)` 将 Zap 日志同时写入本地和 OTel。传入 nil provider 时仅写入本地。用 `AppendTraceFields` 将日志与当前 span 关联。 |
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

## 追踪采样

`trace.Config.Sampler` 默认为全量采样。设置 `Type: "never"` 时仍生成可传播的 trace ID 和 span ID。按比例采样时，`Ratio` 取值为 0 到 1（含两端），同一 trace ID 的采样决策一致。采样对本地 span 和上报的 span 均生效。

```go
trace.New(trace.Config{
    Enabled: true, Endpoint: "http://localhost:4318",
    Sampler: trace.SamplerConfig{Type: "ratio", Ratio: 0.1},
})
```

## 选择 Collector 协议

每种信号通过自己的 `Config.Protocol` 选择传输协议。配置在创建 Runtime 时生效。例如，只把追踪切到 gRPC，指标和日志仍可沿用各自的配置。

```go
trace.New(trace.Config{
    Enabled:  true,
    Protocol: observability.ProtocolGRPC,
    Endpoint: "https://collector:4317",
})
```

| Protocol 配置值 | Endpoint 示例 | 地址规则 |
| --- | --- | --- |
| 空值或 `http/protobuf` | `http://collector:4318` | 根地址自动补上 `/v1/traces`、`/v1/metrics` 或 `/v1/logs`，也支持自定义路径。日志兼容裸 `host:port`，按明文 HTTP 连接。 |
| `grpc` | `https://collector:4317` | 填写 Collector 地址，RPC 方法由 SDK 选择。裸 `host:port` 默认使用 TLS；本地明文接收端可写 `http://localhost:4317`。 |

开启上报时必须填写地址。两种协议使用 `https://` 时都会校验证书。初始化会拒绝未知协议、带凭据或查询参数的地址，以及带自定义路径的 gRPC 地址。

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
