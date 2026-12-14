package aitrace

import (
	"context"
	"encoding/base64"
	"errors"
	"log/slog"
	"strings"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"

	"github.com/wzhlinhai/salon/backend/internal/buildinfo"
)

// 环境变量：OTLP 地址与头用 OpenTelemetry 标准名；Langfuse 密钥对、正文与用量模式是可选增强配置。
const (
	EndpointEnv            = "OTEL_EXPORTER_OTLP_ENDPOINT"
	TracesEndpointEnv      = "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT"
	OTLPHeadersEnv         = "OTEL_EXPORTER_OTLP_HEADERS"
	OTLPTracesHeadersEnv   = "OTEL_EXPORTER_OTLP_TRACES_HEADERS"
	LangfusePublicKeyEnv   = "LANGFUSE_PUBLIC_KEY"
	LangfuseSecretKeyEnv   = "LANGFUSE_SECRET_KEY"
	UsageExclusiveInputEnv = "OTEL_USAGE_EXCLUSIVE_INPUT"
	CaptureEnv             = "AI_OTEL_CAPTURE_CONTENT"
	serviceName            = "salon-backend"
)

// Configured 报告环境里是否配了 OTLP 地址（通用的或 traces 专用的）。
func Configured(getenv func(string) string) bool {
	if getenv == nil {
		return false
	}
	return strings.TrimSpace(getenv(EndpointEnv)) != "" || strings.TrimSpace(getenv(TracesEndpointEnv)) != ""
}

// ValidateLangfuseKeys 校验 LANGFUSE_PUBLIC_KEY 与 LANGFUSE_SECRET_KEY 成对配置；错误信息绝不包含密钥原文。
func ValidateLangfuseKeys(getenv func(string) string) error {
	if getenv == nil {
		return nil
	}
	pk := strings.TrimSpace(getenv(LangfusePublicKeyEnv))
	sk := strings.TrimSpace(getenv(LangfuseSecretKeyEnv))
	if (pk == "") != (sk == "") {
		return errors.New("LANGFUSE_PUBLIC_KEY and LANGFUSE_SECRET_KEY must both be set or both be empty")
	}
	return nil
}

// langfuseHeaders 在配齐 Langfuse 密钥对且未显式设置 OTLP 自定义头时，返回 Basic Auth 和 v4 接入版本头。
func langfuseHeaders(getenv func(string) string) map[string]string {
	if getenv == nil {
		return nil
	}
	if strings.TrimSpace(getenv(OTLPHeadersEnv)) != "" || strings.TrimSpace(getenv(OTLPTracesHeadersEnv)) != "" {
		return nil
	}
	pk := strings.TrimSpace(getenv(LangfusePublicKeyEnv))
	sk := strings.TrimSpace(getenv(LangfuseSecretKeyEnv))
	if pk == "" || sk == "" {
		return nil
	}
	cred := base64.StdEncoding.EncodeToString([]byte(pk + ":" + sk))
	return map[string]string{
		"Authorization":                "Basic " + cred,
		"x-langfuse-ingestion-version": "4",
	}
}

// Setup 按环境变量接好追踪：没配 OTLP 地址就什么都不建（保持 noop tracer，没有 processor、没有 goroutine），
// 返回的 shutdown 什么都不做；配了就建 OTLP/HTTP 导出器和批处理的 SDK，进程退出时调 shutdown 把没发的 span 发完。
// 若配置了 LANGFUSE_PUBLIC_KEY 与 LANGFUSE_SECRET_KEY 且未设 OTEL_EXPORTER_OTLP_HEADERS，会自动附加 Basic Auth 与 v4 头，绝不记录密钥。
func Setup(ctx context.Context, getenv func(string) string) (shutdown func(context.Context) error, err error) {
	if !Configured(getenv) {
		return func(context.Context) error { return nil }, nil
	}
	if err := ValidateLangfuseKeys(getenv); err != nil {
		return nil, err
	}
	var opts []otlptracehttp.Option
	if hdrs := langfuseHeaders(getenv); len(hdrs) > 0 {
		opts = append(opts, otlptracehttp.WithHeaders(hdrs))
	}
	exporter, err := otlptracehttp.New(ctx, opts...)
	if err != nil {
		return nil, err
	}
	bi := buildinfo.Info()
	res, err := resource.New(ctx,
		resource.WithAttributes(
			attribute.String("service.name", serviceName),
			attribute.String("service.version", bi.Version),
		),
		resource.WithFromEnv(),
	)
	if err != nil {
		return nil, errors.Join(err, exporter.Shutdown(ctx))
	}
	tp := sdktrace.NewTracerProvider(sdktrace.WithBatcher(exporter), sdktrace.WithResource(res))
	capture := strings.EqualFold(strings.TrimSpace(getenv(CaptureEnv)), "on")
	exclusive := strings.EqualFold(strings.TrimSpace(getenv(UsageExclusiveInputEnv)), "on")
	restore := InstallWithOptions(tp, capture, exclusive)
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
