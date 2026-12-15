// Package aitrace 把 AI 运行（员工对话、门店 AI 运行）的追踪接到 OpenTelemetry（工单 #619）。
//
// 属性名依据 OpenTelemetry GenAI 语义约定（semantic-conventions v1.41.0 的 gen-ai 注册表，状态 Development）。
// Go 的 semconv 包还没有 gen_ai 常量，所以这里照官方文档字面写。
// span 树：invoke_agent <名>（一次对话或一次运行）→ chat <模型>（每次模型调用）、execute_tool <工具名>（每次工具执行）。
//
// 隐私：默认不放提示词、回答、工具参数和结果的正文；开关 AI_OTEL_CAPTURE_CONTENT=on 打开后只放去标识后的那一份（见 ai.Deidentify）。
// 导出：只有配了 OTLP 地址才建 SDK 和导出器；没配时用 noop tracer，不建 processor、不起 goroutine。
package aitrace

import (
	"context"
	"sync/atomic"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
)

// SemconvVersion 是实现所依据的 GenAI 语义约定版本。
const SemconvVersion = "1.41.0"

// 官方 gen_ai 属性名（v1.41.0）。
const (
	KeyOperationName     = "gen_ai.operation.name"
	KeyProviderName      = "gen_ai.provider.name"
	KeyAgentName         = "gen_ai.agent.name"
	KeyConversationID    = "gen_ai.conversation.id"
	KeyRequestModel      = "gen_ai.request.model"
	KeyResponseModel     = "gen_ai.response.model"
	KeyFinishReasons     = "gen_ai.response.finish_reasons"
	KeyInputTokens       = "gen_ai.usage.input_tokens"
	KeyOutputTokens      = "gen_ai.usage.output_tokens"
	KeyCacheReadTokens   = "gen_ai.usage.cache_read.input_tokens"
	KeyToolName          = "gen_ai.tool.name"
	KeyToolCallID        = "gen_ai.tool.call.id"
	KeyToolType          = "gen_ai.tool.type"
	KeyToolCallArguments = "gen_ai.tool.call.arguments"
	KeyToolCallResult    = "gen_ai.tool.call.result"
	KeyInputMessages     = "gen_ai.input.messages"
	KeyOutputMessages    = "gen_ai.output.messages"
	KeyErrorType         = "error.type"
)

// 本项目自有属性（salon.*）：只放编号，不放姓名和手机号。
const (
	KeyStoreID   = "salon.store_id"
	KeyTenantID  = "salon.tenant_id"
	KeyInboxID   = "salon.inbox_id"
	KeySessionID = "salon.session_id"
	KeyRunID     = "salon.run_id"
	KeyTurnID    = "salon.turn_id"
)

// 标准 OpenTelemetry 关联属性（供 Langfuse 等后端按会话与脱敏用户聚合；绝不放姓名和手机号）。
const (
	KeyOTelSessionID = "session.id"
	KeyOTelUserID    = "user.id"
)

// 操作名（gen_ai.operation.name 的取值）。
const (
	OpInvokeAgent = "invoke_agent"
	OpChat        = "chat"
	OpExecuteTool = "execute_tool"
	OpRetrieval   = "retrieval"
)

// 检索 span 属性名（严格去标识：只记查询长度、脱敏后查询、类别、命中统计和文件路径列表，绝不放顾客姓名或手机号）。
const (
	KeyRetrievalCategory      = "retrieval.category"
	KeyRetrievalQueryLength   = "retrieval.query_length"
	KeyRetrievalQueryRedacted = "retrieval.query_redacted"
	KeyRetrievalTotalHits     = "retrieval.total_hits"
	KeyRetrievalReturned      = "retrieval.returned"
	KeyRetrievalTruncated     = "retrieval.truncated"
	KeyRetrievalSources       = "retrieval.sources"
)

// Provider 是模型服务商名：线上只用 DeepSeek 的 OpenAI 兼容接口。
const Provider = "deepseek"

// MaxContentRunes 是一个正文属性最多放多少字（超出截断），免得导出器收到巨大的 span。
const MaxContentRunes = 16000

type state struct {
	tracer         trace.Tracer
	capture        bool
	exclusiveInput bool
}

var current atomic.Pointer[state]

// Tracer 返回当前的 tracer；没安装过就是 noop（零开销）。
func Tracer() trace.Tracer {
	if s := current.Load(); s != nil {
		return s.tracer
	}
	return noop.NewTracerProvider().Tracer("")
}

// CaptureContent 报告是否把（去标识后的）正文放进 span。
func CaptureContent() bool {
	s := current.Load()
	return s != nil && s.capture
}

// ExclusiveInput 报告是否在 span 里只上报未命中缓存的输入 token（避免 Langfuse 对 DeepSeek 重复计数）。
func ExclusiveInput() bool {
	s := current.Load()
	return s != nil && s.exclusiveInput
}

// Install 安装 tracer provider 和正文开关，返回恢复原状的函数（测试用）。
func Install(tp trace.TracerProvider, capture bool) (restore func()) {
	return InstallWithOptions(tp, capture, false)
}

// InstallWithOptions 安装 tracer provider、正文开关以及输入 token 排他模式开关，返回恢复原状的函数。
func InstallWithOptions(tp trace.TracerProvider, capture, exclusiveInput bool) (restore func()) {
	prev := current.Load()
	current.Store(&state{
		tracer:         tp.Tracer("github.com/wzhlinhai/salon/backend/internal/aitrace"),
		capture:        capture,
		exclusiveInput: exclusiveInput,
	})
	return func() { current.Store(prev) }
}

// Attr 是简写：字符串属性，空串不放。
func Attr(key, value string) attribute.KeyValue { return attribute.String(key, value) }

// StartAgent 开一次对话或运行的根 span（名称 invoke_agent <名>）。
func StartAgent(ctx context.Context, name string, attrs ...attribute.KeyValue) (context.Context, trace.Span) {
	base := []attribute.KeyValue{
		attribute.String(KeyOperationName, OpInvokeAgent),
		attribute.String(KeyProviderName, Provider),
		attribute.String(KeyAgentName, name),
	}
	return Tracer().Start(ctx, OpInvokeAgent+" "+name, trace.WithSpanKind(trace.SpanKindInternal), trace.WithAttributes(append(base, attrs...)...))
}

// StartChat 开一次模型调用的 span（名称 chat <模型>）。
// model 为空（模型说不出名字）时 span 名就是 chat，也不放 gen_ai.request.model。
func StartChat(ctx context.Context, model string) (context.Context, trace.Span) {
	name := OpChat
	attrs := []attribute.KeyValue{
		attribute.String(KeyOperationName, OpChat),
		attribute.String(KeyProviderName, Provider),
	}
	if model != "" {
		name += " " + model
		attrs = append(attrs, attribute.String(KeyRequestModel, model))
	}
	return Tracer().Start(ctx, name, trace.WithSpanKind(trace.SpanKindClient), trace.WithAttributes(attrs...))
}

// StartTool 开一次工具执行的 span（名称 execute_tool <工具名>）。
func StartTool(ctx context.Context, name, callID string) (context.Context, trace.Span) {
	return Tracer().Start(ctx, OpExecuteTool+" "+name, trace.WithSpanKind(trace.SpanKindInternal), trace.WithAttributes(
		attribute.String(KeyOperationName, OpExecuteTool),
		attribute.String(KeyToolName, name),
		attribute.String(KeyToolCallID, callID),
		attribute.String(KeyToolType, "function"),
	))
}

// RetrievalResult 是一次知识检索结束时的脱敏统计：sources 只允许填记忆文件路径，绝不放顾客资料。
type RetrievalResult struct {
	TotalHits     int
	Returned      int
	Truncated     bool
	Sources       []string
	QueryRedacted string
}

// StartRetrieval 开一次知识检索的 span（名称 retrieval <类别>），供 Langfuse 等后端展示检索链路。
// 调用方只传类别和查询字数；原始查询绝不直接写入 span。
func StartRetrieval(ctx context.Context, category string, queryLength int) (context.Context, trace.Span) {
	name := OpRetrieval
	attrs := []attribute.KeyValue{
		attribute.String(KeyOperationName, OpRetrieval),
		attribute.Int(KeyRetrievalQueryLength, max(0, queryLength)),
	}
	if category != "" {
		name += " " + category
		attrs = append(attrs, attribute.String(KeyRetrievalCategory, category))
	}
	return Tracer().Start(ctx, name, trace.WithSpanKind(trace.SpanKindInternal), trace.WithAttributes(attrs...))
}

// RetrievalDone 把检索结果统计记进 span 并结束它；query_redacted 只在显式开启正文采集且非空时记录。
func RetrievalDone(span trace.Span, res RetrievalResult, errType string) {
	if errType == "" {
		attrs := []attribute.KeyValue{
			attribute.Int(KeyRetrievalTotalHits, res.TotalHits),
			attribute.Int(KeyRetrievalReturned, res.Returned),
			attribute.Bool(KeyRetrievalTruncated, res.Truncated),
		}
		if len(res.Sources) > 0 {
			attrs = append(attrs, attribute.StringSlice(KeyRetrievalSources, res.Sources))
		}
		span.SetAttributes(attrs...)
		if res.QueryRedacted != "" {
			SetContent(span, KeyRetrievalQueryRedacted, res.QueryRedacted)
		}
	}
	End(span, errType)
}

// Usage 是一次模型调用的用量；nil 表示服务商没给。
type Usage struct {
	Input, CacheRead, Output *int64
}

// ChatDone 把一次模型调用的结果记进 span 并结束它：err 非空时状态为 Error，errType 是低基数的错误类型（不带正文）。
func ChatDone(span trace.Span, responseModel string, usage *Usage, finish string, errType string) {
	if errType == "" {
		if responseModel != "" {
			span.SetAttributes(attribute.String(KeyResponseModel, responseModel))
		}
		if finish != "" {
			span.SetAttributes(attribute.StringSlice(KeyFinishReasons, []string{finish}))
		}
		if usage != nil {
			input := usage.Input
			if ExclusiveInput() && input != nil && usage.CacheRead != nil {
				nonCached := max(int64(0), *input-*usage.CacheRead)
				input = &nonCached
			}
			setTokens(span, KeyInputTokens, input)
			// 约定里有缓存读取的属性名（v1.41.0 gen_ai.usage.cache_read.input_tokens），直接用。
			setTokens(span, KeyCacheReadTokens, usage.CacheRead)
			setTokens(span, KeyOutputTokens, usage.Output)
		}
	}
	End(span, errType)
}

func setTokens(span trace.Span, key string, n *int64) {
	if n != nil {
		span.SetAttributes(attribute.Int64(key, *n))
	}
}

// End 结束 span：errType 非空时状态为 Error 并带 error.type。状态描述留空，免得错误原文（可能带正文）进 span。
func End(span trace.Span, errType string) {
	if errType != "" {
		span.SetAttributes(attribute.String(KeyErrorType, errType))
		span.SetStatus(codes.Error, "")
	}
	span.End()
}

// EndOnPanic 用 defer 调：done 已置位（span 已正常结束）就什么都不做；否则说明函数是 panic 离开的，
// 把 span 标成 Error（error.type=panic）并结束。它不 recover，panic 照旧往上走。
func EndOnPanic(span trace.Span, done *bool) {
	if !*done {
		End(span, ErrorTypePanic)
	}
}

// ErrorTypePanic 是 panic 离开 span 时的 error.type。
const ErrorTypePanic = "panic"

// SetContent 在开关打开时把正文放进 span；调用方必须传去标识后的那一份。超长截断。
func SetContent(span trace.Span, key, text string) {
	if !CaptureContent() || text == "" {
		return
	}
	r := []rune(text)
	if len(r) > MaxContentRunes {
		text = string(r[:MaxContentRunes]) + "…"
	}
	span.SetAttributes(attribute.String(key, text))
}
