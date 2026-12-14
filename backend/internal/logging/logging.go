// Package logging 配置结构化日志（JSON/文本、级别）并从 context 注入 OpenTelemetry 的 trace_id 与 span_id。
package logging

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"

	"go.opentelemetry.io/otel/trace"
)

// 配置结构化日志所用的环境变量名。
const (
	FormatEnv = "LOG_FORMAT"
	LevelEnv  = "LOG_LEVEL"
)

// 支持的日志格式。
const (
	FormatText = "text"
	FormatJSON = "json"
)

// Config 是结构化日志的格式和级别配置。
type Config struct {
	Format string
	Level  slog.Level
}

// ParseConfig 按环境变量解析日志格式和级别；未设置时默认 text 与 info，非法值返回错误。
func ParseConfig(getenv func(string) string) (Config, error) {
	if getenv == nil {
		getenv = func(string) string { return "" }
	}
	format := strings.ToLower(strings.TrimSpace(getenv(FormatEnv)))
	switch format {
	case "", FormatText:
		format = FormatText
	case FormatJSON:
	default:
		return Config{}, fmt.Errorf("%s: unsupported format %q (want %q or %q)", FormatEnv, format, FormatText, FormatJSON)
	}

	levelText := strings.ToLower(strings.TrimSpace(getenv(LevelEnv)))
	var level slog.Level
	switch levelText {
	case "", "info":
		level = slog.LevelInfo
	case "debug":
		level = slog.LevelDebug
	case "warn", "warning":
		level = slog.LevelWarn
	case "error":
		level = slog.LevelError
	default:
		return Config{}, fmt.Errorf("%s: unsupported level %q (want debug, info, warn, or error)", LevelEnv, levelText)
	}

	return Config{Format: format, Level: level}, nil
}

// New 按配置创建带 OpenTelemetry 追踪关联的 logger，输出写到 w。
func New(w io.Writer, cfg Config) *slog.Logger {
	if w == nil {
		w = os.Stderr
	}
	opts := &slog.HandlerOptions{Level: cfg.Level}
	var base slog.Handler
	if cfg.Format == FormatJSON {
		base = slog.NewJSONHandler(w, opts)
	} else {
		base = slog.NewTextHandler(w, opts)
	}
	return slog.New(NewTraceHandler(base))
}

// Setup 按环境变量配置全局默认 slog logger（输出到 stderr，不污染 stdout）。
func Setup(getenv func(string) string) (*slog.Logger, error) {
	cfg, err := ParseConfig(getenv)
	if err != nil {
		return nil, err
	}
	logger := New(os.Stderr, cfg)
	slog.SetDefault(logger)
	return logger, nil
}

// TraceHandler 包装任意 slog.Handler：当 ctx 中存在有效的 OpenTelemetry SpanContext 时，自动注入 trace_id 与 span_id。
type TraceHandler struct {
	base slog.Handler
}

// NewTraceHandler 返回注入 trace_id 与 span_id 的 slog.Handler。
func NewTraceHandler(base slog.Handler) *TraceHandler {
	return &TraceHandler{base: base}
}

// Enabled 转发级别判断给底层 handler。
func (h *TraceHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.base.Enabled(ctx, level)
}

// Handle 在有效 span 上下文存在时克隆记录并附加 trace_id 与 span_id。
func (h *TraceHandler) Handle(ctx context.Context, r slog.Record) error {
	if ctx != nil {
		if sc := trace.SpanContextFromContext(ctx); sc.IsValid() {
			r = r.Clone()
			r.AddAttrs(
				slog.String("trace_id", sc.TraceID().String()),
				slog.String("span_id", sc.SpanID().String()),
			)
		}
	}
	return h.base.Handle(ctx, r)
}

// WithAttrs 返回附带固定属性的 TraceHandler。
func (h *TraceHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &TraceHandler{base: h.base.WithAttrs(attrs)}
}

// WithGroup 返回分组后的 TraceHandler。
func (h *TraceHandler) WithGroup(name string) slog.Handler {
	return &TraceHandler{base: h.base.WithGroup(name)}
}
