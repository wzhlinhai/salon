package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/aitrace"
	"github.com/wzhlinhai/salon/backend/internal/ops"
)

// 一次运行的种类，对应 ai_model_calls.run_kind。
const (
	RunKindChat       = "chat"
	RunKindStore      = "store"
	RunKindStaff      = "staff"
	RunKindDigest     = "digest"
	RunKindClassifier = "classifier"
	// RunKindCompaction 是上下文压缩的摘要调用（所属运行的模型调用之外的另一次调用）。
	RunKindCompaction = "compaction"
	// RunKindMemory 是 AI 记忆的召回和夜间整理调用。
	RunKindMemory = "memory"
	// RunKindDelegate 是 delegate 子运行里的模型调用，挂在父运行的收件箱或会话下，并记子运行的编号（ModelCall.SubRunID）。
	RunKindDelegate = "delegate"
	// RunKindOnlineEval 是在线抽样评测的裁判模型调用，计入每日 AI 花费和用量页。
	RunKindOnlineEval = "online_eval"
)

// ErrDailyLimit 表示本店今天的 AI 花费已到每日上限，这次模型调用没有发出；ChatRecorded 不记账（没有调用发生）。
var ErrDailyLimit = errors.New("ai: daily usage limit reached")

// DailyLimitError 是 ErrDailyLimit 的具体说明：上限是多少元、属于哪个营业日。
type DailyLimitError struct {
	LimitYuan int
	// Day 是撞上限的营业日（UTC 零点的日历日期），提醒店主时用它判重。
	Day time.Time
}

func (e *DailyLimitError) Error() string {
	return fmt.Sprintf("今天的 AI 额度用完了（上限 %d 元）", e.LimitYuan)
}

// Is 让调用方用 errors.Is(err, ErrDailyLimit) 识别。
func (e *DailyLimitError) Is(target error) bool { return target == ErrDailyLimit }

// recordTimeout 是记一次模型调用最多等多久。记账脱离了调用方的取消和期限，
// 没有它库卡住时每次模型调用都会无限阻塞在记账上；超时只记日志，业务结果照常返回。
var recordTimeout = 5 * time.Second

// maxCallErrorRunes 是模型调用失败原因最多保留的字数。
const maxCallErrorRunes = 200

// Usage 是模型返回的一次调用用量；服务商没给的项为 nil，表示未知，不是 0。
type Usage struct {
	InputTokens       *int64 `json:"input_tokens,omitempty"`
	CachedInputTokens *int64 `json:"cached_input_tokens,omitempty"`
	OutputTokens      *int64 `json:"output_tokens,omitempty"`
}

// UsageSum 是一组调用的用量合计；某一项没有任何调用给出时为 nil。
type UsageSum struct {
	InputTokens       *int64 `json:"input_tokens,omitempty"`
	CachedInputTokens *int64 `json:"cached_input_tokens,omitempty"`
	OutputTokens      *int64 `json:"output_tokens,omitempty"`
}

// Add 把一次调用的已知用量加进合计，未知项不加。
func (s *UsageSum) Add(u *Usage) {
	if u == nil {
		return
	}
	s.InputTokens = addTokens(s.InputTokens, u.InputTokens)
	s.CachedInputTokens = addTokens(s.CachedInputTokens, u.CachedInputTokens)
	s.OutputTokens = addTokens(s.OutputTokens, u.OutputTokens)
}

// Known 报告合计里是否有任何已知的项。
func (s UsageSum) Known() bool {
	return s.InputTokens != nil || s.CachedInputTokens != nil || s.OutputTokens != nil
}

func addTokens(total, add *int64) *int64 {
	if add == nil {
		return total
	}
	sum := *add
	if total != nil {
		sum += *total
	}
	return &sum
}

// UsageMeter 包住一个模型，累计每次响应带回的用量与调用次数，供评测报告使用。
type UsageMeter struct {
	Inner Model
	sum   UsageSum
	calls int
}

// Chat 转发给内部模型并累计用量。
func (m *UsageMeter) Chat(ctx context.Context, messages []Message, tools []ops.Tool) (Message, error) {
	m.calls++
	message, err := m.Inner.Chat(ctx, messages, tools)
	if err == nil {
		m.sum.Add(message.Usage)
	}
	return message, err
}

// ModelName 返回内部模型的名字，让用量记录和评测能认出它。
func (m *UsageMeter) ModelName() string { return ModelName(m.Inner) }

// Sum 返回到目前为止的用量合计。
func (m *UsageMeter) Sum() UsageSum { return m.sum }

// Calls 返回到目前为止的模型调用次数。
func (m *UsageMeter) Calls() int { return m.calls }

// NamedModel 是能说出自己模型名的 Model，用量记录用它填模型名。
type NamedModel interface {
	ModelName() string
}

// UnknownModelName 是模型说不出名字时记录里用的模型名。
const UnknownModelName = "unknown"

// ModelName 返回模型名；模型没有实现 NamedModel 时返回 UnknownModelName。
func ModelName(m Model) string {
	if named, ok := m.(NamedModel); ok && named.ModelName() != "" {
		return named.ModelName()
	}
	return UnknownModelName
}

// ModelCall 是一次模型调用的记录，成功失败都有。
type ModelCall struct {
	TenantID  uuid.UUID
	StoreID   uuid.UUID
	Model     string
	RunKind   string
	InboxID   *uuid.UUID
	SessionID *uuid.UUID
	// SubRunID 是子运行那一行的编号，只有 RunKindDelegate 的调用（和子运行里的压缩摘要调用）有值。
	SubRunID *uuid.UUID
	// CalledAt 是调用方传入的时刻，不是调用结束的时刻。
	CalledAt time.Time
	Usage    *Usage
	Latency  time.Duration
	OK       bool
	// Error 是截短的失败原因，只写错误类型或状态码，不写正文。
	Error string
}

// CallRecorder 把一次模型调用记下来；记账失败只能自己记日志，不能影响业务。
type CallRecorder func(ctx context.Context, call ModelCall)

// ChatRecorded 调一次模型，并把结果（成功失败都记）交给 record；record 为 nil 时只调模型。
// meta 提供调用者、种类、收件箱、会话和时刻；用量、耗时、模型名、结果由这里填。
func ChatRecorded(ctx context.Context, model Model, messages []Message, tools []ops.Tool, meta ModelCall, record CallRecorder) (Message, error) {
	elapsed := stopwatch()
	// 模型调用的 span（chat <模型>，#619）：ctx 带着它进模型，去标识的模型借它放去标识后的正文。
	spanCtx, span := aitrace.StartChat(ctx, traceModelName(model))
	spanDone := false
	defer aitrace.EndOnPanic(span, &spanDone) // 模型 panic 时 span 也要结束；panic 照旧往上走
	message, err := model.Chat(spanCtx, messages, tools)
	finishChatSpan(span, model, message, err)
	spanDone = true
	if errors.Is(err, ErrDailyLimit) || errors.Is(err, ErrCircuitOpen) {
		// 被每日上限或上游熔断器拦下，调用没有发出，不记一行失败的调用。
		return message, err
	}
	if record == nil {
		return message, err
	}
	meta.Model = ModelName(model)
	meta.Latency = elapsed()
	meta.OK = err == nil
	if err != nil {
		meta.Error = CallErrorText(err)
	} else {
		meta.Usage = message.Usage
	}
	// 调用已经结束；调用方的上下文超时或取消时，记账仍要完成，但要有自己的期限，库卡住时不能拖住业务。
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()
	record(recordCtx, meta)
	if recordCtx.Err() != nil {
		slog.Error("ai usage: record model call timed out", "run_kind", meta.RunKind, "store_id", meta.StoreID)
	}
	return message, err
}

// CallErrorText 把模型错误压成只含类型或状态码的短文字，不带响应正文。
func CallErrorText(err error) string {
	var text string
	var modelErr *ModelError
	switch {
	case errors.Is(err, ErrDailyLimit):
		text = "daily_limit"
	case errors.Is(err, ErrCircuitOpen):
		text = "circuit_open"
	case errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrTimeout):
		text = "timeout"
	case errors.Is(err, context.Canceled):
		text = "canceled"
	case errors.Is(err, ErrNotConfigured):
		text = "not_configured"
	case errors.As(err, &modelErr) && modelErr.Status != 0:
		text = "model_http_" + strconv.Itoa(modelErr.Status)
	case errors.Is(err, ErrMalformedResponse):
		text = "malformed_response"
	case errors.As(err, &modelErr):
		text = "model_unavailable"
	default:
		text = "error"
	}
	if utf8.RuneCountInString(text) > maxCallErrorRunes {
		text = string([]rune(text)[:maxCallErrorRunes])
	}
	return text
}

// parseUsage 读 Chat Completions 响应里 usage 的原始 JSON。
// 缓存命中优先取 prompt_tokens_details.cached_tokens，其次取 DeepSeek 的 prompt_cache_hit_tokens。
func parseUsage(raw string) *Usage {
	if raw == "" || raw == "null" {
		return nil
	}
	var in struct {
		PromptTokens        *int64 `json:"prompt_tokens"`
		CompletionTokens    *int64 `json:"completion_tokens"`
		PromptCacheHit      *int64 `json:"prompt_cache_hit_tokens"`
		PromptTokensDetails *struct {
			CachedTokens *int64 `json:"cached_tokens"`
		} `json:"prompt_tokens_details"`
	}
	if json.Unmarshal([]byte(raw), &in) != nil {
		return nil
	}
	usage := &Usage{InputTokens: in.PromptTokens, OutputTokens: in.CompletionTokens}
	if in.PromptTokensDetails != nil && in.PromptTokensDetails.CachedTokens != nil {
		usage.CachedInputTokens = in.PromptTokensDetails.CachedTokens
	} else {
		usage.CachedInputTokens = in.PromptCacheHit
	}
	if usage.InputTokens == nil && usage.CachedInputTokens == nil && usage.OutputTokens == nil {
		return nil
	}
	return usage
}

// Stopwatch 开始量一段耗时，返回的函数给出已过的时间；耗时不是业务时刻，调用方不要拿它当「现在」。
func Stopwatch() func() time.Duration { return stopwatch() }

// stopwatch 量一段耗时。耗时不是业务时刻，不走 env.Now。
func stopwatch() func() time.Duration {
	start := time.Now() //nolint:forbidigo // 只用来量模型调用耗时，不是业务时刻。
	return func() time.Duration {
		return time.Since(start) //nolint:forbidigo // 同上。
	}
}
