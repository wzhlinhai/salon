package aitrace

import (
	"context"
	"errors"
	"log/slog"
	"strings"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// 环境变量：OTLP 地址用 OpenTelemetry 的标准名；正文开关是本项目的。
const (
	EndpointEnv       = "OTEL_EXPORTER_OTLP_ENDPOINT"
	TracesEndpointEnv = "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT"
	CaptureEnv        = "AI_OTEL_CAPTURE_CONTENT"
	serviceName       = "salon-backend"
)

// Configured 报告环境里是否配了 OTLP 地址（通用的或 traces 专用的）。
func Configured(getenv func(string) string) bool {
	return strings.TrimSpace(getenv(EndpointEnv)) != "" || strings.TrimSpace(getenv(TracesEndpointEnv)) != ""
}

// Setup 按环境变量接好追踪：没配 OTLP 地址就什么都不建（保持 noop tracer，没有 processor、没有 goroutine），
// 返回的 shutdown 什么都不做；配了就建 OTLP/HTTP 导出器和批处理的 SDK，进程退出时调 shutdown 把没发的 span 发完。
// 导出器本身的参数（头、超时、证书等）由 OpenTelemetry 标准环境变量决定。
func Setup(ctx context.Context, getenv func(string) string) (shutdown func(context.Context) error, err error) {
	if !Configured(getenv) {
		return func(context.Context) error { return nil }, nil
	}
	exporter, err := otlptracehttp.New(ctx)
	if err != nil {
		return nil, err
	}
	res, err := resource.New(ctx, resource.WithAttributes(attribute.String("service.name", serviceName)), resource.WithFromEnv())
	if err != nil {
		return nil, errors.Join(err, exporter.Shutdown(ctx))
	}
	tp := sdktrace.NewTracerProvider(sdktrace.WithBatcher(exporter), sdktrace.WithResource(res))
	restore := Install(tp, strings.EqualFold(strings.TrimSpace(getenv(CaptureEnv)), "on"))
	return func(ctx context.Context) error {
		err := tp.Shutdown(ctx)
		restore()
		return err
	}, nil
}

// SetupOrNoop 同 Setup，但追踪配置有问题时不让服务起不来：记一行警告（只有错误类型文字，不带环境变量的值），
// 退回 noop tracer，shutdown 什么都不做。追踪是旁路，不能因为它的配置格式错了就停掉营业用的服务。
func SetupOrNoop(ctx context.Context, getenv func(string) string) (shutdown func(context.Context) error) {
	shutdown, err := Setup(ctx, getenv)
	if err != nil {
		slog.Warn("salon: ai tracing disabled, bad OTLP configuration", "err", err)
		return func(context.Context) error { return nil }
	}
	return shutdown
}
