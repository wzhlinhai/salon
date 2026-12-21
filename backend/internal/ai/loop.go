package ai

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/aitrace"
	"github.com/wzhlinhai/salon/backend/internal/ops"
)

// MaxStopContinues 是 BeforeStop 连续要求继续的次数上限：模型每次都不调工具、BeforeStop 每次又都要它继续时，
// 撞上限以 ErrStopLimit 结束，不假装完成。有工具调用的一轮会把计数清零；循环本身不设轮数上限（#423）。
const MaxStopContinues = 20

// StopNotice 是 BeforeTool 要求停止却没给理由时，被拦下的调用和本批其余调用的工具结果。
const StopNotice = "已停止"

// ErrStopLimit 表示 BeforeStop 连续要求继续超过 MaxStopContinues 次，循环被中止。
var ErrStopLimit = errors.New("ai loop: before-stop asked to continue too many times")

// DefaultMaxRounds 是一次运行默认的模型调用轮数硬上限（#728）。
const DefaultMaxRounds = 32

// DefaultMaxToolCalls 是一次运行默认的工具调用次数硬上限（#728）。
const DefaultMaxToolCalls = 64

// ErrRoundLimit 表示一次运行的模型轮数达到硬上限，运行按失败结束。
var ErrRoundLimit = errors.New("ai loop: round limit reached")

// ErrToolCallLimit 表示一次运行的工具调用次数达到硬上限，运行按失败结束。
var ErrToolCallLimit = errors.New("ai loop: tool call limit reached")

// MaxContinuations 是一条回答因长度被截断（Message.Truncated）时最多续写几次；续写后仍被截断就按现有的用。
const MaxContinuations = 2

// ContinueNotice 是续写被截断的回答时追加的 user 消息；它只出现在那次续写请求里，不进 history。
const ContinueNotice = "你的上一条回答因为长度被截断了，请从断处接着写，不要重复已经写过的内容。"

// TruncatedCallNotice 是带工具调用的回答被长度截断时，每个调用的工具结果：参数可能不完整，一个都不执行。
const TruncatedCallNotice = "输出被截断，这次调用没有执行，请重新发起"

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

// Failed 表示这次调用没有成功：执行出错，或没有执行（被拦下、被中止）。
func (r ToolResult) Failed() bool { return r.Blocked || r.Err != nil }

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
// 有就逐个执行、每个调用都补一条工具结果 → 下一轮。工具列表里有 LoopTools 时，read_tool_result 和 compact 由循环自己执行。
// 工具列表里有 delegate 时，由循环自己开只读子运行（Delegate）。
// 工具结果进 history 前统一限长（超长的存档，见 Archive）。不设轮数和 token 上限，结束靠模型不再调工具、钩子要求结束、ctx 中止。
// 两边的差异写成下面的配置字段和 Hooks。
type Loop struct {
	Model Model
	Tools []ops.Tool
	// ModelTools 决定每次调模型时发哪些工具：拿到当前的 Tools，返回要发的那部分；nil 表示全发。
	// 软收尾（Guard）用它在进收尾后只留结束用的工具；Execute 和压缩估算仍按完整的 Tools。
	ModelTools func(tools []ops.Tool) []ops.Tool
	System     Message
	Meta       ModelCall
	Record     CallRecorder
	// ToolRecord 记下每次工具调用的零隐私指标；nil 表示不记录。
	ToolRecord ToolCallRecorder
	// ToolChannel 是工具调用指标里的渠道名（ai_chat 或 storeai）；为空时按 Meta.RunKind 推断。
	ToolChannel string
	// ConversationID 是员工对话编号，写进工具调用指标；后台运行为空。
	ConversationID *uuid.UUID
	// ToolOutcome 由调用方按工具调用和结果给出非填槽位工具的 outcome（如 direct、draft、read）；
	// nil 时填槽位工具按结果 status 分类，其余成功调用记为 read。
	ToolOutcome func(call ToolCall, result ToolResult) string
	// ToolSkipRecord 报告某次被 BeforeTool 拦截的调用是不是缓存回放（不是失败、不重复记入指标）；nil 表示所有拦截都记。
	ToolSkipRecord func(call ToolCall) bool
	// Compaction 是压缩的窗口和阈值，全零值按模型名取配置（CompactConfigFor）。
	Compaction CompactConfig
	// Archive 存放超长工具结果的完整原文；nil 表示不存档，超长结果退回 TruncateToolResult 截断（评测、测试）。
	Archive Archive
	// Request 判断一条 user 消息算不算压缩后要原样留着的「当前请求」的候选；nil 表示所有非摘要的 user 消息都算。
	Request func(Message) bool
	// Context 把 history 组成发给模型的消息（不含 System）和每条消息在 history 里的下标；nil 表示 history 原样发。
	Context func(history []Message) (messages []Message, origin []int)
	// OnCompact 在压缩发生后把压缩记录并进 history 并返回新的 history；nil 表示压缩只在内存里，history 直接换成压缩后的消息。
	OnCompact func(history []Message, compaction *Compaction, origin []int) []Message
	// OnCompacted 在一次压缩成功、history 已更新后调用（运行自己的护栏借它清掉已不在模型眼前的只读结果缓存）；nil 表示不通知。
	OnCompacted func()
	// Execute 执行一次工具调用。
	Execute func(ctx context.Context, call ToolCall) (json.RawMessage, error)
	// ModelDone 在每次模型调用返回后调用（err 是模型错误，成功时为 nil）：返回非空就按 Stop 结束（Err 为空时正常结束，
	// 这次的响应不进 history）；返回 nil 时模型出错就把 err 原样交回调用方，成功就继续。
	ModelDone func(ctx context.Context, err error) *Stop
	// Sleep 是模型调用重试前的等待，测试注入它免得真等；nil 表示真实等待（ctx 先结束就提前返回）。
	Sleep func(ctx context.Context, d time.Duration) error
	// Checkpoint 在模型返回带工具调用的回答、追加进 history 之后（执行第一个工具之前），和每个工具结果追加进 history 之后调用，
	// 用来把 history 存下以便运行中途断了能接上；返回错误就以这个错误结束循环。nil 表示不存检查点。
	Checkpoint func(ctx context.Context, history []Message) error
	// Delegate 是 delegate 工具开子运行用的配置；nil 表示不派子运行（工具列表里也不放 delegate）。
	Delegate *Delegate
	// MCP 是这次运行可用的外部工具；nil 表示没有（工具列表里也不放 tool_search）。tool_search 和 mcp__ 开头的调用由循环交给它执行，
	// 不经调用方的 Execute；取过定义的工具从下一轮起加进 Tools 末尾。
	MCP *MCPRun
	// Deferred 是这次运行里按需取用的起草工具（tool-trim，#568）：不在 Tools 里，提示里列了名字，用 tool_search 取到定义后才追加到 Tools 末尾、才能调用；
	// 没取就调是规则错误。已按调用者的权限筛过；nil 表示没有。
	Deferred []ops.Tool
	// Stream 接收这次运行的增量事件：模型文字、开始调工具（只有中文名）、模型调用重试；nil 表示不流式（模型客户端照旧一次返回完整回复）。
	Stream StreamFunc
	// MaxRounds 是模型调用轮数硬上限；0 使用 DefaultMaxRounds，负数不限。
	MaxRounds int
	// MaxToolCalls 是工具调用次数硬上限；0 使用 DefaultMaxToolCalls，负数不限。
	MaxToolCalls int
	Hooks

	stats LoopStats
}

// LoopStats 是一次工具循环的只读运行遥测信号（零隐私，供在线评测与监控消费）。
type LoopStats struct {
	PeakContextRatio float64
	ToolSteps        int
	Compactions      int
}

// Stats 返回最近一次 Run 的只读运行遥测统计。
func (l *Loop) Stats() LoopStats { return l.stats }

// Run 跑循环直到结束，返回最终的 history（调用方交来的 history 加上本次新增的消息）。出错时 history 同样返回，
// 每条 assistant 工具调用后面都已补齐工具结果，调用方可以照常保存（检查点出错时除外：这一批可能只补了一部分）。
func (l *Loop) Run(ctx context.Context, history []Message) ([]Message, error) {
	l.stats = LoopStats{}
	compactor := Compactor{Config: l.Compaction, Model: l.Model, Record: l.Record, Meta: l.Meta, Request: l.Request}
	continues := 0
	// 续跑：取过定义的外部工具和按需起草工具从 history 里的 tool_search 调用恢复。
	l.addTools(l.restoreSearched(history))
	// 上次运行中断在一次 delegate 调用上：先按调用编号找回子运行，补上这次调用的结果。
	history, err := l.resumeDelegates(ctx, history)
	if err != nil {
		return history, err
	}
	// compactRequested 表示模型调了 compact 工具：这一批工具全部有了结果、写进 history 后，下一次调模型前强制压缩一次。
	compactRequested := false
	maxRounds := l.MaxRounds
	if maxRounds == 0 {
		maxRounds = DefaultMaxRounds
	}
	maxToolCalls := l.MaxToolCalls
	if maxToolCalls == 0 {
		maxToolCalls = DefaultMaxToolCalls
	}
	rounds := 0
	for {
		if maxRounds > 0 && rounds >= maxRounds {
			return history, ErrRoundLimit
		}
		rounds++
		if l.BeforeModel != nil {
			extra, err := l.BeforeModel(ctx, history)
			if err != nil {
				return history, err
			}
			history = append(history, extra...)
		}
		var sent []Message
		forced := false
		if compactRequested {
			compactRequested = false
			var err error
			if sent, history, forced, err = l.compactNow(ctx, &compactor, history, true); err != nil {
				// 模型主动要求的压缩失败了：不是被迫压缩，只记日志，原样发。
				slog.Warn("ai loop: requested compaction failed, sending the original context", "err", err)
			}
		}
		if !forced {
			var err error
			if sent, history, _, err = l.compactNow(ctx, &compactor, history, false); err != nil {
				return history, err
			}
		}
		message, finished, err := l.firstTurn(ctx, &compactor, &history, &sent)
		if finished || err != nil {
			return history, err
		}
		for n := 0; n < MaxContinuations && message.Truncated && len(message.ToolCalls) == 0; n++ {
			partial := message
			partial.Role, partial.Usage = RoleAssistant, nil
			ask := append(append([]Message(nil), sent...), partial, Message{Role: RoleUser, Content: ContinueNotice})
			next, finished, err := l.modelTurn(ctx, ask)
			if finished || err != nil {
				return history, err
			}
			next.Content = message.Content + next.Content
			message = next
		}
		if message.Truncated && len(message.ToolCalls) == 0 {
			slog.Warn("ai model reply still truncated after continuing", "continuations", MaxContinuations)
		}
		message.Role = RoleAssistant
		truncatedCalls := message.Truncated && len(message.ToolCalls) > 0
		if truncatedCalls {
			// 半截的参数不一定是合法 JSON，换成空对象：history 要能原样发回模型和存进会话。
			for i, call := range message.ToolCalls {
				if !json.Valid([]byte(call.Arguments)) {
					message.ToolCalls[i].Arguments = "{}"
				}
			}
		}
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
		if err := l.checkpoint(ctx, history); err != nil {
			return history, err
		}
		stopBatch, notice := false, ""
		if truncatedCalls {
			notice = TruncatedCallNotice
		}
		for _, call := range message.ToolCalls {
			l.stats.ToolSteps++
			if maxToolCalls > 0 && l.stats.ToolSteps > maxToolCalls {
				return history, ErrToolCallLimit
			}
			elapsed := stopwatch()
			result := ToolResult{Blocked: true, Text: notice}
			if !stopBatch && !truncatedCalls {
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
					l.streamTool(call)
					result = l.execute(ctx, history, call, &compactRequested)
				}
			}
			if l.AfterTool != nil {
				l.AfterTool(ctx, call, &result)
			}
			l.recordToolCall(ctx, call, result, elapsed())
			text, archiveID := l.shrinkResult(ctx, call, result.Text)
			history = append(history, Message{Role: RoleTool, Content: text, ToolCallID: call.ID, ArchiveID: archiveID, Failed: result.Failed()})
			if err := l.checkpoint(ctx, history); err != nil {
				return history, err
			}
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

// compactNow 组出发给模型的消息并压缩：force 为 false 时按阈值（Compact），为 true 时强制（Force）。
// 压缩发生了就更新 history（OnCompact，没有就换成压缩后的消息），compacted 为 true；
// 失败（ErrCompactionFailed）时 history 原样返回。sent 的第一条是 System。
func (l *Loop) compactNow(ctx context.Context, c *Compactor, history []Message, force bool) (sent, newHistory []Message, compacted bool, err error) {
	modelMessages, origin := history, []int(nil)
	if l.Context != nil {
		modelMessages, origin = l.Context(history)
	}
	input := append([]Message{l.System}, modelMessages...)
	if budget := c.Config.resolved(c.Model).BudgetWindow(); budget > 0 {
		if ratio := float64(estimateContext(input, l.Tools)) / float64(budget); ratio > l.stats.PeakContextRatio {
			l.stats.PeakContextRatio = ratio
		}
	}
	var compaction *Compaction
	if force {
		sent, compaction, err = c.Force(ctx, input)
	} else {
		sent, compaction, err = c.Compact(ctx, input, l.Tools)
	}
	if err != nil {
		return input, history, false, err
	}
	if compaction == nil {
		// 没压缩：history 不变，但发给模型的是 Compact 给的消息（可能已把旧工具结果换成占位）。
		return sent, history, false, nil
	}
	l.stats.Compactions++
	if l.OnCompact != nil {
		history = l.OnCompact(history, compaction, origin)
	} else {
		history = sent[1:]
	}
	if l.OnCompacted != nil {
		l.OnCompacted()
	}
	return sent, history, true, nil
}

// contextTooLong 报告这次模型错误是服务商说上下文超长（调用方自己的取消和期限不算）。
func contextTooLong(ctx context.Context, err error) bool {
	var modelErr *ModelError
	return ctx.Err() == nil && errors.As(err, &modelErr) && modelErr.ContextTooLong
}

// firstTurn 是一轮里的第一次模型调用：服务商报上下文超长时强制压缩成「摘要 + 当前请求 + 最近几条」后重试一次，
// 压缩不成或仍然超长就以 ErrContextTooLong 结束。history 和 sent 被压缩后的内容替换。
func (l *Loop) firstTurn(ctx context.Context, c *Compactor, history, sent *[]Message) (message Message, finished bool, err error) {
	message, err = l.callModel(ctx, *sent)
	if contextTooLong(ctx, err) {
		slog.Warn("ai loop: context too long, compacting and retrying once")
		message, err = l.retryCompacted(ctx, c, history, sent)
	}
	return l.finishTurn(ctx, message, err)
}

func (l *Loop) retryCompacted(ctx context.Context, c *Compactor, history, sent *[]Message) (Message, error) {
	forced, compactedHistory, compacted, err := l.compactNow(ctx, c, *history, true)
	if err != nil || !compacted {
		slog.Warn("ai loop: forced compaction after context overflow did not help", "err", err, "compacted", compacted)
		return Message{}, ErrContextTooLong
	}
	*history, *sent = compactedHistory, forced
	l.streamReset()
	message, err := l.callModel(ctx, forced)
	if contextTooLong(ctx, err) {
		return Message{}, ErrContextTooLong
	}
	return message, err
}

// modelTurn 调一次模型（含重试），再交给 ModelDone：finished 为 true 表示它要求结束，err 是结束的错误（可为 nil）。
func (l *Loop) modelTurn(ctx context.Context, sent []Message) (message Message, finished bool, err error) {
	message, err = l.callModel(ctx, sent)
	return l.finishTurn(ctx, message, err)
}

// finishTurn 把一次模型调用的结果交给 ModelDone。
func (l *Loop) finishTurn(ctx context.Context, message Message, err error) (Message, bool, error) {
	if l.ModelDone != nil {
		if stop := l.ModelDone(ctx, err); stop != nil {
			return message, true, stop.Err
		}
	}
	return message, false, err
}

// checkpoint 调检查点函数；没有就什么都不做。
func (l *Loop) checkpoint(ctx context.Context, history []Message) error {
	if l.Checkpoint == nil {
		return nil
	}
	return l.Checkpoint(ctx, history)
}

// execute 执行一次调用并给出初始的结果文字；read_tool_result 和 compact 由循环自己执行（compact 把 compactRequested 置位）。
func (l *Loop) execute(ctx context.Context, history []Message, call ToolCall, compactRequested *bool) ToolResult {
	// 工具执行的 span（execute_tool <工具名>，#619）：子运行等嵌套的 span 挂在它下面；没执行的调用（被拦下、被中止）没有 span。
	ctx, span := aitrace.StartTool(ctx, call.Name, call.ID)
	spanDone := false
	defer aitrace.EndOnPanic(span, &spanDone) // 工具 panic 时 span 也要结束；panic 照旧往上走
	l.traceToolContent(ctx, span, aitrace.KeyToolCallArguments, call.Arguments, true)
	raw, handled, err := l.builtinTool(ctx, history, call, compactRequested)
	if !handled {
		raw, err = l.Execute(ctx, call)
	}
	result := ToolResult{Raw: raw, Err: err, Text: string(raw)}
	errType := ""
	if err != nil {
		result.Text = err.Error()
		errType = toolErrorType(err)
	}
	l.traceToolContent(ctx, span, aitrace.KeyToolCallResult, result.Text, false)
	aitrace.End(span, errType)
	spanDone = true
	return result
}

// knownToolName 报告 name 是否是本次运行实际提供给模型的工具（含按需取用的起草工具和配置的外部工具）。
func (l *Loop) knownToolName(name string) bool {
	if slices.ContainsFunc(l.Tools, func(tool ops.Tool) bool { return tool.Name == name }) ||
		slices.ContainsFunc(l.Deferred, func(tool ops.Tool) bool { return tool.Name == name }) {
		return true
	}
	return l.MCP != nil && slices.Contains(l.MCP.Names(), name)
}

// telemetryToolName 把模型自己编出来的工具名并入一个 other 桶，不把任意字符串写成指标标签或遥测行里的新名字。
func (l *Loop) telemetryToolName(name string) string {
	if l.knownToolName(name) {
		return name
	}
	return "other"
}

// recordToolCall 把一次工具调用的零隐私指标交给 ToolRecord；缓存回放不重复记。
func (l *Loop) recordToolCall(ctx context.Context, call ToolCall, result ToolResult, latency time.Duration) {
	if l.ToolRecord == nil {
		return
	}
	if result.Blocked && l.ToolSkipRecord != nil && l.ToolSkipRecord(call) {
		return
	}
	errForClassify := result.Err
	if result.Blocked && errForClassify == nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		errForClassify = context.DeadlineExceeded
	}
	ok := !result.Failed()
	errorKind := ClassifyToolError(errForClassify, result.Blocked)
	// #711：工具调用种类的唯一判定是 ClassifyToolCall；Loop.ToolOutcome 回调返回的就是该函数的判定结果（ai 对话/门店运行各自提供 Direct/Draft 上下文），
	// 没有回调（评测/测试）时按工具名/返回/错误自行判定（没有额外上下文）。
	var outcome string
	if l.ToolOutcome != nil {
		outcome = l.ToolOutcome(call, result)
	}
	if outcome == "" {
		outcome = ClassifyToolCall(ToolCallInput{Tool: call.Name, Raw: result.Raw, Err: errForClassify, Blocked: result.Blocked})
	}
	runKind := l.Meta.RunKind
	if runKind == "" {
		runKind = RunKindChat
	}
	l.ToolRecord.RecordToolCall(ctx, ToolCallEvent{
		TenantID:       l.Meta.TenantID,
		StoreID:        l.Meta.StoreID,
		CalledAt:       l.Meta.CalledAt,
		RunKind:        runKind,
		ConversationID: l.ConversationID,
		SessionID:      l.Meta.SessionID,
		ToolName:       l.telemetryToolName(call.Name),
		Channel:        normalizeToolChannel(l.ToolChannel, runKind),
		OK:             ok,
		ErrorKind:      errorKind,
		Latency:        latency,
		Outcome:        outcome,
	})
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
