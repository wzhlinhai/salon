package ai

import (
	"context"
	"encoding/json"
	"errors"
	"unicode/utf8"

	"github.com/wzhlinhai/salon/backend/internal/ops"
)

// MaxStopContinues 是 BeforeStop 连续要求继续的次数上限：模型每次都不调工具、BeforeStop 每次又都要它继续时，
// 撞上限以 ErrStopLimit 结束，不假装完成。有工具调用的一轮会把计数清零；循环本身不设轮数上限（#423）。
const MaxStopContinues = 20

// StopNotice 是 BeforeTool 要求停止却没给理由时，被拦下的调用和本批其余调用的工具结果。
const StopNotice = "已停止"

// ErrStopLimit 表示 BeforeStop 连续要求继续超过 MaxStopContinues 次，循环被中止。
var ErrStopLimit = errors.New("ai loop: before-stop asked to continue too many times")

// ToolResult 是一次工具调用将写进 history 的结果，BeforeTool 拦下的、被中止的调用也一样走 AfterTool。
type ToolResult struct {
	// Raw 和 Err 是 Execute 的返回；调用没有执行（Blocked）时都为空。
	Raw json.RawMessage
	Err error
	// Blocked 表示调用没有执行：被 BeforeTool 拦下，或同一批里排在停止之后；Text 是拦下的理由。
	Blocked bool
	// Text 是将写进 history 的工具结果文字：执行成功时是 Raw，出错时是错误原文，拦下时是理由；AfterTool 可以改它。
	Text string
}

// Stop 是钩子要求结束循环。
type Stop struct {
	// Err 非空时循环立即以这个错误结束；为空时正常结束。两种都不再问 BeforeStop。
	Err error
	// Soft 表示这只是「想结束」：先问 BeforeStop 有没有要接的输入，它不要求继续才结束（Err 为空时有效）。
	Soft bool
}

// Hooks 是循环上写死的五个钩子点（照 pi-durable）；都可以为 nil。不做注册表，各调用方直接给函数。
type Hooks struct {
	// BeforeModel 在每次调模型前、组上下文之前调用：返回的消息接到 history 末尾（注入上下文）。
	BeforeModel func(ctx context.Context, history []Message) ([]Message, error)
	// BeforeTool 在执行一次工具调用前调用：理由非空就不执行，理由作为该调用的工具结果；
	// stopBatch 为 true 时本批其余调用也不执行，补上同一条理由，这一批结束后循环结束。若拆成多条检查，第一条拦下就停。
	BeforeTool func(ctx context.Context, call ToolCall) (reason string, stopBatch bool)
	// AfterTool 在每个调用有了结果后调用（成功、出错、被拦下、被中止的都经过），可以改 result.Text 即将写进 history 的文字。
	AfterTool func(ctx context.Context, call ToolCall, result *ToolResult)
	// AfterRound 在一批工具调用全部有了结果之后调用：返回非空就要求结束循环（见 Stop）。
	AfterRound func(ctx context.Context, calls []ToolCall) *Stop
	// BeforeStop 在模型不再调工具、或有钩子想结束（Soft）时调用：返回的消息追加到 history 并再跑一轮；
	// 返回空就结束。连续要求继续超过 MaxStopContinues 次以 ErrStopLimit 结束；返回错误则以这个错误结束。
	BeforeStop func(ctx context.Context, history []Message) ([]Message, error)
}

// Loop 是员工对话和后台运行共用的工具循环：组上下文 → 压缩 → 调模型 → 没有工具调用就准备结束，
// 有就逐个执行、每个调用都补一条工具结果 → 下一轮。不设轮数和 token 上限，结束靠模型不再调工具、钩子要求结束、ctx 中止。
// 两边的差异写成下面的配置字段和 Hooks。
type Loop struct {
	Model  Model
	Tools  []ops.Tool
	System Message
	Meta   ModelCall
	Record CallRecorder
	// Compaction 是压缩的窗口和阈值，全零值用默认配置。
	Compaction CompactConfig
	// Context 把 history 组成发给模型的消息（不含 System）和每条消息在 history 里的下标；nil 表示 history 原样发。
	Context func(history []Message) (messages []Message, origin []int)
	// OnCompact 在压缩发生后把压缩记录并进 history 并返回新的 history；nil 表示压缩只在内存里，history 直接换成压缩后的消息。
	OnCompact func(history []Message, compaction *Compaction, origin []int) []Message
	// Execute 执行一次工具调用。
	Execute func(ctx context.Context, call ToolCall) (json.RawMessage, error)
	// ModelDone 在每次模型调用返回后调用（err 是模型错误，成功时为 nil）：返回非空就按 Stop 结束（Err 为空时正常结束，
	// 这次的响应不进 history）；返回 nil 时模型出错就把 err 原样交回调用方，成功就继续。
	ModelDone func(ctx context.Context, err error) *Stop
	Hooks
}

// Run 跑循环直到结束，返回最终的 history（调用方交来的 history 加上本次新增的消息）。出错时 history 同样返回，
// 每条 assistant 工具调用后面都已补齐工具结果，调用方可以照常保存。
func (l *Loop) Run(ctx context.Context, history []Message) ([]Message, error) {
	compactor := Compactor{Config: l.Compaction, Model: l.Model, Record: l.Record, Meta: l.Meta}
	continues := 0
	for {
		if l.BeforeModel != nil {
			extra, err := l.BeforeModel(ctx, history)
			if err != nil {
				return history, err
			}
			history = append(history, extra...)
		}
		modelMessages, origin := history, []int(nil)
		if l.Context != nil {
			modelMessages, origin = l.Context(history)
		}
		sent, compaction := compactor.Compact(ctx, append([]Message{l.System}, modelMessages...), l.Tools)
		if compaction != nil {
			if l.OnCompact != nil {
				history = l.OnCompact(history, compaction, origin)
			} else {
				history = sent[1:]
			}
		}
		message, err := ChatRecorded(ctx, l.Model, sent, l.Tools, l.Meta, l.Record)
		if l.ModelDone != nil {
			if stop := l.ModelDone(ctx, err); stop != nil {
				return history, stop.Err
			}
		}
		if err != nil {
			return history, err
		}
		message.Role = RoleAssistant
		history = append(history, message)
		if len(message.ToolCalls) == 0 {
			extra, err := l.settle(ctx, history, &continues)
			if err != nil || len(extra) == 0 {
				return history, err
			}
			history = append(history, extra...)
			continue
		}
		continues = 0
		stopBatch, notice := false, ""
		for _, call := range message.ToolCalls {
			result := ToolResult{Blocked: true, Text: notice}
			if !stopBatch {
				reason := ""
				if l.BeforeTool != nil {
					reason, stopBatch = l.BeforeTool(ctx, call)
				}
				if stopBatch && reason == "" {
					reason = StopNotice
				}
				if reason != "" {
					notice = reason
					result.Text = reason
				} else {
					result = l.execute(ctx, call)
				}
			}
			if l.AfterTool != nil {
				l.AfterTool(ctx, call, &result)
			}
			history = append(history, Message{Role: RoleTool, Content: result.Text, ToolCallID: call.ID})
		}
		var stop *Stop
		if l.AfterRound != nil {
			stop = l.AfterRound(ctx, message.ToolCalls)
		}
		if stop == nil && stopBatch {
			stop = &Stop{Soft: true}
		}
		if stop == nil {
			continue
		}
		if stop.Err != nil || !stop.Soft {
			return history, stop.Err
		}
		extra, err := l.settle(ctx, history, &continues)
		if err != nil || len(extra) == 0 {
			return history, err
		}
		history = append(history, extra...)
	}
}

// execute 执行一次调用并给出初始的结果文字。
func (l *Loop) execute(ctx context.Context, call ToolCall) ToolResult {
	raw, err := l.Execute(ctx, call)
	result := ToolResult{Raw: raw, Err: err, Text: string(raw)}
	if err != nil {
		result.Text = err.Error()
	}
	return result
}

// settle 在循环要结束时问 BeforeStop：返回要追加的消息（空表示结束）；连续要求继续超过上限返回 ErrStopLimit。
func (l *Loop) settle(ctx context.Context, history []Message, continues *int) ([]Message, error) {
	if l.BeforeStop == nil {
		return nil, nil
	}
	extra, err := l.BeforeStop(ctx, history)
	if err != nil || len(extra) == 0 {
		return nil, err
	}
	*continues++
	if *continues > MaxStopContinues {
		return nil, ErrStopLimit
	}
	return extra, nil
}

// ToolErrorText 是工具出错时给模型的文字：5xx 只给固定文字 InternalToolError，不暴露内部错误原文；其余照原文。
func ToolErrorText(err error) string {
	if ops.StatusOf(err) >= 500 {
		return InternalToolError
	}
	return err.Error()
}

// TruncateToolResult 是两种运行共用的截断：结果超过 MaxToolResultRunes 个字符就只留前面一部分，并追加 ToolResultTruncated。
func TruncateToolResult(result string) string {
	if utf8.RuneCountInString(result) <= MaxToolResultRunes {
		return result
	}
	return string([]rune(result)[:MaxToolResultRunes]) + ToolResultTruncated
}
