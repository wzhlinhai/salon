package ai

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
)

// 工具调用遥测的渠道取值，对应 ai_tool_calls.channel。
const (
	ToolChannelChat    = "ai_chat"
	ToolChannelStoreAI = "storeai"
)

// 工具调用遥测的错误类型取值，对应 ai_tool_calls.error_kind。
const (
	ToolErrorNone       = "none"
	ToolErrorRule       = "rule"
	ToolErrorValidation = "validation"
	ToolErrorPermission = "permission"
	ToolErrorTimeout    = "timeout"
	ToolErrorInternal   = "internal"
)

// 工具调用遥测的结果类型取值，对应 ai_tool_calls.outcome。
const (
	ToolOutcomeRead     = "read"
	ToolOutcomeDirect   = "direct"
	ToolOutcomeDraft    = "draft"
	ToolOutcomeChoice   = "choice"
	ToolOutcomeMissing  = "missing"
	ToolOutcomeConflict = "conflict"
	ToolOutcomeError    = "error"
)

var toolCallNamePattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.:-]{0,63}$`)

func normalizeToolCallName(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return "unknown"
	}
	if !toolCallNamePattern.MatchString(name) {
		return "other"
	}
	return name
}

// ToolCallEvent 是一次 AI 工具调用的零隐私遥测记录，不携带顾客姓名、手机号、提示词或参数原文。
type ToolCallEvent struct {
	TenantID       uuid.UUID
	StoreID        uuid.UUID
	CalledAt       time.Time
	RunKind        string
	ConversationID *uuid.UUID
	SessionID      *uuid.UUID
	ToolName       string
	Channel        string
	OK             bool
	ErrorKind      string
	Latency        time.Duration
	Outcome        string
}

// ToolCallRecorder 记下一次 AI 工具调用的遥测指标；写失败只记日志，绝不阻塞或影响工具执行。
type ToolCallRecorder interface {
	RecordToolCall(ctx context.Context, event ToolCallEvent)
}

// ToolCallRecorderFunc 把函数适配为 ToolCallRecorder。
type ToolCallRecorderFunc func(ctx context.Context, event ToolCallEvent)

// RecordToolCall 实现 ToolCallRecorder。
func (f ToolCallRecorderFunc) RecordToolCall(ctx context.Context, event ToolCallEvent) {
	if f != nil {
		f(ctx, event)
	}
}

// ToolCallTx 在一个租户事务里执行 fn；db.InTenant 和 storeai 的 in.Tx 均满足此签名。
type ToolCallTx func(ctx context.Context, fn func(q *dbgen.Queries) error) error

// InsertToolCall 把一次工具调用事件写入 ai_tool_calls，并对缺省枚举和耗时做安全规整。
func InsertToolCall(ctx context.Context, q *dbgen.Queries, event ToolCallEvent) error {
	runKind := strings.TrimSpace(event.RunKind)
	if runKind == "" {
		runKind = RunKindChat
	}
	toolName := normalizeToolCallName(event.ToolName)
	channel := normalizeToolChannel(event.Channel, runKind)
	errorKind := normalizeToolErrorKind(event.ErrorKind, event.OK)
	outcome := normalizeToolOutcome(event.Outcome, event.OK)
	latencyMs := clampLatencyMs(event.Latency)
	return q.InsertAIToolCall(ctx, dbgen.InsertAIToolCallParams{
		TenantID:       event.TenantID,
		StoreID:        event.StoreID,
		CalledAt:       pgtype.Timestamptz{Time: event.CalledAt, Valid: true},
		RunKind:        runKind,
		ConversationID: event.ConversationID,
		SessionID:      event.SessionID,
		ToolName:       toolName,
		Channel:        channel,
		Ok:             event.OK,
		ErrorKind:      errorKind,
		LatencyMs:      latencyMs,
		Outcome:        outcome,
	})
}

// NewTxToolCallRecorder 返回基于租户事务回调的容错工具遥测记录器；写库失败或超时只记日志，不影响业务。
func NewTxToolCallRecorder(tx ToolCallTx, logger *slog.Logger) ToolCallRecorder {
	if tx == nil {
		return nil
	}
	if logger == nil {
		logger = slog.Default()
	}
	return ToolCallRecorderFunc(func(ctx context.Context, event ToolCallEvent) {
		recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
		defer cancel()
		if err := tx(recordCtx, func(q *dbgen.Queries) error {
			return InsertToolCall(recordCtx, q, event)
		}); err != nil {
			logger.Error("ai telemetry: record tool call failed", "err", err, "tool", event.ToolName, "run_kind", event.RunKind, "store_id", event.StoreID)
		}
	})
}

// NewDBToolCallRecorder 返回基于数据库连接池的容错工具遥测记录器，每次按事件租户在 db.InTenant 内写入。
func NewDBToolCallRecorder(pool *pgxpool.Pool, logger *slog.Logger) ToolCallRecorder {
	if pool == nil {
		return nil
	}
	if logger == nil {
		logger = slog.Default()
	}
	return ToolCallRecorderFunc(func(ctx context.Context, event ToolCallEvent) {
		recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
		defer cancel()
		err := db.InTenant(recordCtx, pool, event.TenantID, func(q *dbgen.Queries) error {
			return InsertToolCall(recordCtx, q, event)
		})
		if err != nil {
			logger.Error("ai telemetry: record tool call failed", "err", err, "tool", event.ToolName, "run_kind", event.RunKind, "store_id", event.StoreID)
		}
	})
}

// ClassifyToolError 将工具调用的错误或拦截状态归类为 ai_tool_calls.error_kind 枚举。
func ClassifyToolError(err error, blocked bool) string {
	if err == nil && !blocked {
		return ToolErrorNone
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrTimeout) {
		return ToolErrorTimeout
	}
	if errors.Is(err, ops.ErrForbidden) || errors.Is(err, ops.ErrUnauthenticated) {
		return ToolErrorPermission
	}
	var toolErr *ops.ToolError
	if errors.As(err, &toolErr) {
		return ToolErrorValidation
	}
	var ruleErr *ops.RuleError
	if errors.As(err, &ruleErr) || errors.Is(err, ops.ErrDraftRequired) || errors.Is(err, ops.ErrNotFound) || errors.Is(err, ops.ErrUnknownOperation) {
		return ToolErrorRule
	}
	if blocked {
		return ToolErrorRule
	}
	return ToolErrorInternal
}

// ClassifySlotfillStatus 将填槽位工具结果的 status 映射为 ai_tool_calls.outcome 枚举。
func ClassifySlotfillStatus(status string) (string, bool) {
	switch status {
	case "drafted":
		return ToolOutcomeDraft, true
	case "direct", "executed":
		return ToolOutcomeDirect, true
	case "choose":
		return ToolOutcomeChoice, true
	case "missing":
		return ToolOutcomeMissing, true
	case "conflict":
		return ToolOutcomeConflict, true
	default:
		return ToolOutcomeError, false
	}
}

// ClassifyToolOutcome 根据工具名、返回 JSON、错误和调用方提示归类 ai_tool_calls.outcome。
func ClassifyToolOutcome(toolName string, raw json.RawMessage, err error, blocked bool, hint string) string {
	if err != nil || blocked {
		return ToolOutcomeError
	}
	if strings.HasPrefix(toolName, ops.FillPrefix) || toolName == "submit_fill" {
		var res struct {
			Status string `json:"status"`
		}
		if json.Unmarshal(raw, &res) == nil {
			if outcome, ok := ClassifySlotfillStatus(res.Status); ok {
				return outcome
			}
		}
		return ToolOutcomeError
	}
	if hint != "" {
		return normalizeToolOutcome(hint, true)
	}
	return ToolOutcomeRead
}

func normalizeToolChannel(channel, runKind string) string {
	switch channel {
	case ToolChannelChat, ToolChannelStoreAI:
		return channel
	default:
		if runKind == RunKindChat {
			return ToolChannelChat
		}
		return ToolChannelStoreAI
	}
}

func normalizeToolErrorKind(kind string, ok bool) string {
	if ok {
		return ToolErrorNone
	}
	switch kind {
	case ToolErrorRule, ToolErrorValidation, ToolErrorPermission, ToolErrorTimeout, ToolErrorInternal:
		return kind
	default:
		return ToolErrorInternal
	}
}

func normalizeToolOutcome(outcome string, ok bool) string {
	if !ok {
		return ToolOutcomeError
	}
	switch outcome {
	case ToolOutcomeRead, ToolOutcomeDirect, ToolOutcomeDraft, ToolOutcomeChoice, ToolOutcomeMissing, ToolOutcomeConflict:
		return outcome
	default:
		return ToolOutcomeRead
	}
}

func clampLatencyMs(d time.Duration) int32 {
	ms := d.Milliseconds()
	if ms < 0 {
		return 0
	}
	if ms > 1<<31-1 {
		return 1<<31 - 1
	}
	return int32(ms)
}
