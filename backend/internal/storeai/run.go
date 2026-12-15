package storeai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"go.opentelemetry.io/otel/attribute"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/aibrowse"
	"github.com/wzhlinhai/salon/backend/internal/aitrace"
	"github.com/wzhlinhai/salon/backend/internal/aiusage"
	"github.com/wzhlinhai/salon/backend/internal/analysisdata"
	"github.com/wzhlinhai/salon/backend/internal/auth"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/metrics"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/perm"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// runTimeoutDetail 是运行期限到了而中止时写进失败原因和老板提醒的说明。
const runTimeoutDetail = "运行超时，已中止"

// errRunDeadline 是运行期限到期的 cause：runGroup 用它建运行 ctx，Run 据此区分「期限到了」和「父 ctx 被取消」（进程退出等，照旧可重试）。
var errRunDeadline = errors.New("store ai: run deadline exceeded")

// runDeadlineHit 报告运行期限是否已经到了；父 ctx 被取消不算。
func runDeadlineHit(ctx context.Context) bool {
	return ctx.Err() != nil && errors.Is(context.Cause(ctx), errRunDeadline)
}

// ErrRunLimit 表示一次后台运行被中止：同一调用连续重复，或运行期限到了（RunTimeout）；这样的运行算失败，不重试。
var ErrRunLimit = errors.New("store ai: run limit")

// RunLimitError 是运行被中止的具体说明，Detail 是简短中文，会写进事件的失败原因和老板的提醒。
type RunLimitError struct {
	Detail string
	// Cause 是撞上限的原因错误，目前只有每日花费上限（*ai.DailyLimitError）；其余为 nil。
	Cause error
}

func (e *RunLimitError) Error() string { return "撞上运行上限：" + e.Detail }

// Unwrap 让 errors.As 找得到 Cause。
func (e *RunLimitError) Unwrap() error { return e.Cause }

// Is 让调用方用 errors.Is(err, ErrRunLimit) 识别。
func (e *RunLimitError) Is(target error) bool { return target == ErrRunLimit }

// Runner 是门店 AI 的运行：门店收件箱用老板角色，员工收件箱用本人权限。
type Runner struct {
	Registry *ops.Registry
	Model    func() ai.Model
	// Limit 是每日 AI 花费上限的检查（#463）：所有模型（主模型、分类器、记忆、delegate、核对、压缩）都经它包一层，
	// 本店当天花费到上限设置就不再调模型；nil 表示不检查（测试和评测）。
	Limit *aiusage.Limiter
	// Classifier 是分类器单独使用的模型；为空时沿用 Model。
	Classifier func() ai.Model
	Logger     *slog.Logger
	// Compaction 是上下文压缩的窗口和阈值；全零值用默认配置（见 ai.CompactConfig）。
	Compaction ai.CompactConfig
	// Sleep 是模型调用重试的等待函数，原样交给 ai.Loop；为空时真实等待，测试注入立即返回的函数。
	Sleep func(ctx context.Context, d time.Duration) error
	// MCP 是外部工具（MCP 服务）的部署配置；nil 表示没有，工具列表和提示都和没有这项功能时一样。门店运行和员工运行、员工对话可用，汇总运行和子运行没有。
	MCP *ai.MCP
	// Analysis 是数据分析执行器（#556）；nil 表示没配，员工对话没有 analyze_data 工具。只有员工对话用，门店运行、员工运行、汇总运行都没有。
	Analysis analysisdata.Executor
	// Browse 是门店连接的商家后台（#560）；nil 表示没配，员工对话没有 browse_* 工具。只有员工对话用，门店运行、员工运行、汇总运行、子运行都没有。
	Browse aibrowse.Platforms
	// BrowseGap 是浏览翻页间隔的跨运行记录（进程里一个，#560）；nil 只在每次运行内隔开。
	BrowseGap *aibrowse.Gap
	// ConstraintsOff 是员工对话里要关掉的可关约束（AI_CONSTRAINTS_OFF，#577）；nil 全开。只管员工对话，门店运行、员工运行、汇总运行不受影响。
	ConstraintsOff ai.ConstraintsOff
	// Clock 是运行护栏判断「离期限还剩多久」用的时钟；为空用 time.Now，测试注入假时钟。
	Clock func() time.Time
	// AlertWebhook 是可选的外部运维告警 Webhook 推送器（ALERT_WEBHOOK_URL）；nil 表示不推送。
	AlertWebhook *AlertWebhook
	// OnlineEval 是可选的异步在线抽样评测器（AI_ONLINE_EVAL_SAMPLE_RATE > 0 时启用）；nil 表示关闭。
	OnlineEval *OnlineEvaluator
	// nightly 是夜间整理的字节上限（#646）；零值用默认值，测试经 export_test 调小。
	nightly nightlyLimits
}

type runContext struct {
	runner      *Runner
	in          RunInput
	caller      ops.Caller
	storeRun    bool
	rules       settings.Rules
	businessDay time.Time
	memory      AlwaysMemory
	// recalled 是按这次的事件召回的记忆正文，接在记忆区块后面；没有召回时为空。
	recalled string
	events   []dbgen.AiInboxEvent
	// facts 是员工运行里交办对象的结构化事实，按事件编号放进事件批；员工多半没有读这个对象的权限。
	facts      map[uuid.UUID]json.RawMessage
	status     string
	waitingFor *string
	digest     *DigestContent
	digestSent bool
	digestIdle bool
	// revisitIdle 表示这批全是回访清单事件而门店设置每人 0 位：直接结束，不调模型。
	revisitIdle bool
	// draftCalls 是本次运行（含续跑）起草工具的调用次数，失败的也算，上限同员工对话。
	draftCalls int
	// draftIDs 是员工运行里创建的草稿编号，按工具返回的结果记下，运行保存时补上 reminder_id。
	draftIDs []uuid.UUID

	// fed 是已经接进会话消息的事件编号：接着跑时从会话里带回来的，加上本次新接的（含排队输入）；每次存检查点都带上它。
	fed []uuid.UUID

	// feedbackIDs 是本次运行已取出的草稿结果（draft_feedback.go）的编号：followUp 不再重复取，运行保存时记为已带过。
	feedbackIDs []uuid.UUID

	// mcp 是本次运行可用的外部工具；没有时为 nil。
	mcp *ai.MCPRun

	// 以下是工具循环钩子（loop_hooks.go）在一次运行里的状态。
	logger    *slog.Logger
	toolNames map[string]bool
	// lastCall 是上一次调用的比较键；wrote 表示本次运行已有写操作成功；limit 是撞上限的说明（重复调用、运行期限）。
	lastCall string
	wrote    bool
	limit    *RunLimitError

	// guard 是运行护栏（软收尾、循环检测、预算）；directReads 是门店运行直接查数据的次数，delegateHinted 表示已提醒过派子运行。
	guard          *ai.Guard
	directReads    int
	delegateHinted bool

	// 以下是收尾核对（finish_verify.go）的状态。
	// verifyModel 是核对用的模型（分类器同款，没有就用主模型）；record 记它的用量。
	verifyModel ai.Model
	record      ai.CallRecorder
	// runStart 是本次运行在会话消息里的起点：新运行是接事件前的消息数；接着上次中断的运行跑时无从分辨，取 0。
	runStart int
	// verifyRejects 是本次运行里收尾核对已打回的次数，不跨续跑保留。
	verifyRejects int
	// verifyReason 是最后一次打回的原因：被打回后模型不再 finish 就停时，交还给人的说明用它。
	verifyReason string

	// numberFacts 是员工运行里提醒正文的数字能引用的事实（见 reminder_numbers.go）；numberRefusals 是提醒正文因数字核对不过被拒绝的次数。
	numberFacts    *ai.NumberFacts
	numberRefusals int
}

// Run 执行一个收件箱的一组事件，满足 RunFunc。模型未配置时返回错误，让事件按 A 步规则重试。
// 一次运行（员工对话的一轮、门店或员工收件箱的一次运行）是一个根 span invoke_agent <名>（#619）：
// 里面的模型调用和工具执行是它的子 span；属性只放编号，不放姓名和手机号。
func (r *Runner) Run(ctx context.Context, in RunInput) (RunResult, error) {
	name, attrs := traceAgent(in)
	ctx, span := aitrace.StartAgent(ctx, name, attrs...)
	spanDone := false
	defer aitrace.EndOnPanic(span, &spanDone) // 运行 panic 时根 span 也要结束；panic 照旧往上走
	result, err := r.run(ctx, in)
	errType := ""
	if err != nil {
		errType = ai.CallErrorText(err)
	}
	aitrace.End(span, errType)
	spanDone = true
	return result, err
}

// traceAgent 是这次运行在追踪里的名字和编号属性：turn id 是这一轮自己的 uuid，run id 是触发它的第一个事件。
// 同时上报标准 OTel session.id 与零隐私 user.id（仅 UUID 前缀，绝不放姓名和手机号）供 Langfuse 关联。
func traceAgent(in RunInput) (string, []attribute.KeyValue) {
	attrs := []attribute.KeyValue{
		attribute.String(aitrace.KeyTenantID, in.TenantID.String()),
		attribute.String(aitrace.KeyStoreID, in.StoreID.String()),
		attribute.String(aitrace.KeyInboxID, in.Inbox.ID.String()),
		attribute.String(aitrace.KeyTurnID, uuid.NewString()),
	}
	userID := "store:" + in.StoreID.String()
	if in.Inbox.StaffID != nil && *in.Inbox.StaffID != uuid.Nil {
		userID = "staff:" + in.Inbox.StaffID.String()
	}
	attrs = append(attrs, attribute.String(aitrace.KeyOTelUserID, userID))

	if in.Session.ID != uuid.Nil {
		attrs = append(attrs, attribute.String(aitrace.KeySessionID, in.Session.ID.String()))
	}
	if id := runEventID(in.Events); id != nil {
		attrs = append(attrs, attribute.String(aitrace.KeyRunID, id.String()))
	}
	name := "staff_run"
	otelSessionID := ""
	switch {
	case len(in.Events) > 0 && in.Events[0].SubjectKind != nil && *in.Events[0].SubjectKind == SubjectAIConversation:
		name = "staff_conversation"
		if in.Events[0].SubjectID != nil {
			convID := in.Events[0].SubjectID.String()
			attrs = append(attrs, attribute.String(aitrace.KeyConversationID, convID))
			otelSessionID = convID
		}
	case allMemoryNightlyEvents(in.Events):
		name = "memory_nightly"
	case allAIAlertEvents(in.Events):
		name = "ai_alerts"
	case allProactiveScannerEvents(in.Events):
		name = "proactive_scanners"
	case in.Inbox.StaffID == nil:
		name = "store_run"
	}
	if otelSessionID == "" {
		if in.Session.ID != uuid.Nil {
			otelSessionID = in.Session.ID.String()
		} else if in.Inbox.ID != uuid.Nil {
			otelSessionID = in.Inbox.ID.String()
		}
	}
	if otelSessionID != "" {
		attrs = append(attrs, attribute.String(aitrace.KeyOTelSessionID, otelSessionID))
	}
	return name, attrs
}

func (r *Runner) run(ctx context.Context, in RunInput) (RunResult, error) {
	if len(in.Events) > 0 && in.Events[0].SubjectKind != nil && *in.Events[0].SubjectKind == SubjectAIConversation {
		return r.runConversation(ctx, in)
	}
	if allMemoryNightlyEvents(in.Events) {
		return r.runMemoryNightly(ctx, in)
	}
	if allAIAlertEvents(in.Events) {
		return r.runAIAlerts(ctx, in)
	}
	if in.Inbox.StaffID == nil && allProactiveScannerEvents(in.Events) {
		return r.runProactiveScanners(ctx, in)
	}
	if r.Model == nil {
		return RunResult{}, ai.ErrNotConfigured
	}
	model := r.deidentify(r.gate(r.Model(), in), in, nil)
	if model == nil {
		return RunResult{}, ai.ErrNotConfigured
	}
	rc := &runContext{runner: r, in: in, storeRun: in.Inbox.StaffID == nil}
	if err := in.Tx(ctx, func(q *dbgen.Queries) error {
		day, rules, err := settings.CurrentRules(ctx, q, in.StoreID, in.Now)
		if err != nil {
			return err
		}
		rc.rules, rc.businessDay = rules, day
		rc.memory, err = LoadAlwaysMemory(ctx, q, in.Inbox.ID)
		if err != nil {
			return err
		}
		if rc.storeRun {
			rc.caller = storeCaller(in.TenantID, in.StoreID)
			rc.revisitIdle = onlyRevisitEvents(in.Events) && rules.AIRevisitPerStaff() == 0
			return nil
		}
		if mixedDigestEvents(in.Events) {
			return fmt.Errorf("store ai: digest and other events must run separately")
		}
		events, facts, err := rc.prepareEvents(ctx, q, in.Events)
		if err != nil {
			return err
		}
		rc.events, rc.facts = events, facts
		caller, ok, err := auth.LoadCaller(ctx, q, *in.Inbox.StaffID)
		if err != nil {
			return err
		}
		if !ok || caller.StoreID != in.StoreID {
			if allDigestEvents(events) {
				rc.digestIdle = true
				return nil
			}
			return fmt.Errorf("store ai: recipient staff is not active in this store")
		}
		caller.Channel = ops.ChannelAI
		rc.caller = caller
		for _, event := range events {
			if digestPeriodicKey(event) == "" {
				continue
			}
			content, err := loadDigestContent(ctx, q, in.StoreID, *in.Inbox.StaffID, rc.businessDay, event, caller)
			if err != nil {
				return err
			}
			rc.digest = content
			break
		}
		return nil
	}); err != nil {
		return RunResult{}, err
	}
	if rc.digestIdle || rc.revisitIdle || (rc.digest != nil && rc.digest.Empty()) {
		// 停用员工的汇总事件、没有内容的汇总、每人 0 位的回访清单事件：直接结束，不调模型。
		return RunResult{Messages: in.Session.Messages, Status: "closed"}, nil
	}

	if result, handled, err := rc.settleCoupon(ctx); err != nil {
		return RunResult{}, err
	} else if handled {
		// 团购券的确定步骤按规则办完，不调模型（#478）。
		return result, nil
	}

	if result, handled, err := rc.settleRequests(ctx); err != nil {
		return RunResult{}, err
	} else if handled {
		return result, nil
	}

	if result, handled, err := rc.settleEmployeeRequest(ctx); err != nil {
		return RunResult{}, err
	} else if handled {
		return result, nil
	}

	// history 是整段会话（含压缩记录），原文一条不删；每次调模型前由 modelContext 组成发给模型的上下文。
	var history []ai.Message
	var system ai.Message
	if rc.digest != nil {
		payload, err := digestUserPayload(rc.digest)
		if err != nil {
			return RunResult{}, err
		}
		history = []ai.Message{{Role: ai.RoleUser, Content: string(payload)}}
		system = ai.Message{Role: ai.RoleSystem, Content: digestSystemPrompt(rc.digest, rc.caller.Name)}
	} else {
		var err error
		history, err = sessionMessages(in.Session.Messages)
		if err != nil {
			return RunResult{}, err
		}
		// 上次运行在工具执行到一半时中断：没有结果的调用补一条中断说明，一个工具都不重跑。
		history = ai.CompleteInterruptedCalls(history)
		if len(in.Session.RunEventIds) == 0 {
			rc.runStart = len(history)
		}
	}
	if rc.storeRun {
		rc.events = in.Events
	}
	if len(rc.events) == 0 && rc.digest == nil {
		return RunResult{Messages: in.Session.Messages, Status: in.Session.Status}, nil
	}
	if rc.digest == nil {
		// 接着跑：会话里记着已经接进消息的事件，它们不再重复接入；其余的照常作为一批新输入，全都已经在里面就直接从会话继续。
		fresh := rc.events
		if len(in.Session.RunEventIds) > 0 {
			rc.fed = slices.Clone(in.Session.RunEventIds)
			fresh = slices.DeleteFunc(slices.Clone(rc.events), func(event dbgen.AiInboxEvent) bool {
				return slices.Contains(in.Session.RunEventIds, event.ID)
			})
		}
		if len(fresh) > 0 {
			eventInput, err := eventBatch(fresh, rc.facts)
			if err != nil {
				return RunResult{}, err
			}
			history = append(history, ai.Message{Role: ai.RoleUser, Content: string(eventInput)})
			rc.fed = append(rc.fed, eventIDs(fresh)...)
		}
		if mem, ok := r.memoryRunFor(in); ok {
			rc.recalled = mem.recall(ctx, eventQuery(rc.events))
		}
		rc.mcp = r.MCP.Open(ctx, rc.runKind(), mcpArgsCheck(in.Tx, in.StoreID))
		system = ai.Message{Role: ai.RoleSystem, Content: rc.systemPrompt()}
	}
	// 员工运行核对提醒正文的数字；趋势简报的门店运行核对简报正文的数字（#641）。
	if rc.digest == nil && (!rc.storeRun || hasTrendEvent(rc.events)) {
		rc.seedNumberFacts(system.Content, history)
	}
	tools := rc.tools()
	toolNames := make(map[string]bool, len(tools))
	for _, tool := range tools {
		toolNames[tool.Name] = true
	}
	for _, name := range rc.mcp.Names() {
		toolNames[name] = true
	}
	logger := r.Logger
	if logger == nil {
		logger = slog.Default()
	}
	meta := ai.ModelCall{
		TenantID: in.TenantID, StoreID: in.StoreID, RunKind: rc.runKind(),
		InboxID: &in.Inbox.ID, SessionID: &in.Session.ID, CalledAt: in.Now,
	}
	rc.logger, rc.toolNames = logger, toolNames
	// 循环不设次数和 token 上限：结束只有三种，模型不再调工具、钩子（AfterRound、BeforeStop）说结束、中止信号（运行期限到，见 runDeadlineHit）。
	rc.guard = rc.newGuard()
	rc.record = rc.guard.Recorder(aiusage.TxRecorder(aiusage.Tx(in.Tx), logger))
	loop := ai.Loop{
		MCP:   rc.mcp,
		Model: model, Tools: tools, System: system, Meta: meta,
		Record:      rc.record,
		ToolRecord:  withMetricsToolRecorder(ai.NewTxToolCallRecorder(in.Tx, logger)),
		ToolChannel: ai.ToolChannelStoreAI,
		ToolOutcome: func(call ai.ToolCall, result ai.ToolResult) string {
			if result.Failed() {
				return ai.ToolOutcomeError
			}
			if r.Registry.FillTool(call.Name) {
				return ai.ClassifyToolOutcome(call.Name, result.Raw, result.Err, result.Blocked, "")
			}
			if r.Registry.DraftTool(call.Name) || call.Name == "compose_draft" || call.Name == "update_draft_params" {
				return ai.ToolOutcomeDraft
			}
			if rc.readOnly(call.Name) {
				return ai.ToolOutcomeRead
			}
			return ai.ToolOutcomeDirect
		},
		Compaction: r.Compaction, Sleep: r.Sleep,
		Context: modelContext, OnCompact: rc.recordCompaction,
		Execute: func(ctx context.Context, call ai.ToolCall) (json.RawMessage, error) {
			return rc.execute(ctx, call.Name, call.Arguments)
		},
		ModelDone: rc.modelDone, ModelTools: rc.modelTools, OnCompacted: rc.guard.Reset,
		Hooks: ai.Hooks{
			BeforeModel: rc.beforeModel, BeforeTool: rc.beforeTool, AfterTool: rc.afterTool, AfterRound: rc.afterRound, BeforeStop: rc.beforeStop,
		},
	}
	if rc.storeRun {
		promptEvents := len(rc.events)
		loop.BeforeModel = func(ctx context.Context, history []ai.Message) ([]ai.Message, error) {
			if promptEvents != len(rc.events) {
				loop.System.Content = rc.systemPrompt()
				promptEvents = len(rc.events)
			}
			return rc.beforeModel(ctx, history)
		}
	}
	if in.Checkpoint != nil && rc.digest == nil {
		loop.Checkpoint = rc.checkpoint
	}
	if rc.digest == nil {
		// 汇总运行没有 read_tool_result，超长结果照旧截断；其余运行存档，随会话一起删。
		loop.Archive = toolArchive{tx: in.Tx, tenantID: in.TenantID, storeID: in.StoreID, sessionID: &in.Session.ID, now: in.Now}
		// delegate 的子运行用分类器同款模型（没有就用本运行的模型），存进本会话，续跑时按调用编号找回。
		subModel := r.classifierModel(in)
		if subModel == nil {
			subModel = model
		}
		run := ai.RunKindStaff
		if rc.storeRun {
			run = ai.RunKindStore
		}
		rc.verifyModel = subModel
		// 运行自己追加的提醒和打回不是要办的事，压缩时不当作「当前请求」留着。
		loop.Request = func(message ai.Message) bool { return !isRunNotice(message) }
		loop.Delegate = ai.NewDelegate(r.Registry, rc.caller, run, rc.businessDay, subModel,
			subRunStore{tx: in.Tx, tenantID: in.TenantID, storeID: in.StoreID, sessionID: &in.Session.ID, now: in.Now})
		loop.Delegate.Parent, loop.Delegate.Budget = rc.guard, rc.subRunGuard()
	}
	history, loopErr := loop.Run(ctx, history)
	r.enqueueOnlineEvalRun(ctx, in, rc.storeRun, rc.businessDay, history[min(rc.runStart, len(history)):])
	var limit *RunLimitError
	switch {
	case loopErr == nil:
	case errors.Is(loopErr, ai.ErrStopLimit):
		limit = &RunLimitError{Detail: stopLimitDetail}
	case errors.As(loopErr, &limit):
	case errors.Is(loopErr, ai.ErrDailyLimit):
		// 今天的 AI 额度用完了：和撞上运行上限同一条路，事件交还给人、不重试，消息照样存下。
		limit = &RunLimitError{Detail: loopErr.Error(), Cause: loopErr}
	default:
		return RunResult{}, loopErr
	}
	saved, err := json.Marshal(history)
	if err != nil {
		return RunResult{}, err
	}
	status := rc.status
	if status == "" {
		if rc.digest != nil {
			status = "closed"
		} else {
			status = "active"
		}
	}
	result := RunResult{Messages: saved, Status: status, WaitingFor: rc.waitingFor, DraftFeedback: rc.feedbackIDs, EndReason: rc.endReason()}
	if len(rc.draftIDs) > 0 {
		result.Commit = rc.attachDrafts
	}
	if limit != nil {
		// 消息照样交给调用方存下，已经做的工具调用要留痕；错误让事件按失败处理，不重试。
		return result, limit
	}
	return result, nil
}

// storeCaller 是门店运行的调用者：老板角色的全部权限，但没有看完整手机号的权限（工单 #491，顾客手机号不发给外部模型）。
func storeCaller(tenantID, storeID uuid.UUID) ops.Caller {
	permissions := perm.All()
	delete(permissions, perm.CustomerFullPhone)
	return ops.Caller{
		TenantID: tenantID, StoreID: storeID, Owner: true,
		Permissions: permissions, Channel: ops.ChannelAI, Name: "门店 AI", Roles: []string{perm.OwnerRoleName},
	}
}

// prepareEvents 把一批事件准备成可以交给模型的样子：员工运行先滤掉不是交给本人的交办事件并取结构化事实，
// 门店运行原样。首批事件和排队输入的事件都走它。
func (rc *runContext) prepareEvents(ctx context.Context, q *dbgen.Queries, events []dbgen.AiInboxEvent) ([]dbgen.AiInboxEvent, map[uuid.UUID]json.RawMessage, error) {
	if rc.storeRun {
		return events, nil, nil
	}
	kept, err := filterEmployeeRequestEvents(ctx, q, rc.in.StoreID, *rc.in.Inbox.StaffID, events)
	if err != nil {
		return nil, nil, err
	}
	facts, err := loadRequestFacts(ctx, q, rc.in.StoreID, rc.in.Now, kept)
	if err != nil {
		return nil, nil, err
	}
	feedback, err := rc.draftFeedbackEvents(ctx, q, kept)
	if err != nil {
		return nil, nil, err
	}
	return append(kept, feedback...), facts, nil
}

// followUp 在运行要自然结束时查一次排队输入（照 pi 的 followUp）：有新事件就准备成一条 user 消息，
// 并把运行状态清空（会话重新打开，模型稍后会再 finish），返回这条消息让循环继续；没有就返回空照常结束。
// 查事件出错只记日志、按没有新事件结束，不让运行失败；运行期限到了不再查。
func (rc *runContext) followUp(ctx context.Context) ([]ai.Message, error) {
	if rc.in.FollowUp == nil || runDeadlineHit(ctx) {
		return nil, nil
	}
	events, err := rc.in.FollowUp(ctx)
	if err != nil {
		// 父 ctx 被取消即进程退出，不是故障，不记日志；照旧按没有新事件结束。
		if ctx.Err() == nil {
			rc.logger.Error("store ai: take follow-up events", "inbox_id", rc.in.Inbox.ID, "err", err)
		}
		return nil, nil
	}
	if len(events) == 0 {
		return nil, nil
	}
	var kept []dbgen.AiInboxEvent
	var facts map[uuid.UUID]json.RawMessage
	if err := rc.in.Tx(ctx, func(q *dbgen.Queries) error {
		var err error
		kept, facts, err = rc.prepareEvents(ctx, q, events)
		return err
	}); err != nil {
		return nil, err
	}
	if len(kept) == 0 {
		return nil, nil
	}
	input, err := eventBatch(kept, facts)
	if err != nil {
		return nil, err
	}
	rc.status, rc.waitingFor = "", nil
	if rc.storeRun {
		rc.events = append(rc.events[:len(rc.events):len(rc.events)], kept...)
	}
	rc.fed = append(rc.fed, eventIDs(kept)...)
	rc.addFactNumbers(string(input))
	return []ai.Message{{Role: ai.RoleUser, Content: string(input)}}, nil
}

// checkpoint 是 Loop.Checkpoint：把整段会话和已接进会话的事件编号存下来（RunInput.Checkpoint）。
// 写检查点时运行期限到了：写库失败不当作可重试的失败，运行按撞上限结束，会话由 failGroup 照常保存。
func (rc *runContext) checkpoint(ctx context.Context, history []ai.Message) error {
	saved, err := json.Marshal(history)
	if err != nil {
		return err
	}
	err = rc.in.Checkpoint(ctx, saved, rc.fed)
	if err != nil && runDeadlineHit(ctx) {
		// 写检查点时期限刚好到了：不当作可重试的失败，交给后面的钩子按期限中止，会话由 failGroup 照常保存。
		return nil
	}
	return err
}

// runKind 是这次运行在模型调用记录里的种类。
func (rc *runContext) runKind() string {
	switch {
	case rc.storeRun:
		return ai.RunKindStore
	case rc.digest != nil:
		return ai.RunKindDigest
	default:
		return ai.RunKindStaff
	}
}

func (rc *runContext) tools() []ops.Tool {
	tools := rc.runner.Registry.ReadTools(rc.caller)
	if rc.storeRun {
		tools = append(append(tools, memoryTools...), searchKnowledgeTool)
		tools = append(tools, storeRunTools...)
		tools = append(tools, rc.trendTools()...)
		tools = append(append(tools, ai.DelegateTool), ai.LoadSkillTool)
		return append(append(tools, rc.mcp.SearchTools()...), ai.LoopTools...)
	}
	if rc.digest != nil {
		return digestRunTools
	}
	tools = append(append(tools, memoryTools...), searchKnowledgeTool)
	tools = append(tools, employeeRunTools...)
	for _, tool := range rc.runner.Registry.Tools(rc.caller) {
		if tool.Draft {
			tools = append(tools, tool)
		}
	}
	// 员工运行也能起草一组多步写操作（门店运行和汇总运行不能）。
	if tool, ok := rc.runner.Registry.ComposeTool(rc.caller); ok {
		tools = append(tools, tool)
	}
	// load_skill、read_tool_result 和 compact 固定放在末尾（汇总运行不带）：工具列表不随运行增减，前缀缓存才不失效。
	tools = append(append(tools, ai.DelegateTool), ai.LoadSkillTool)
	return append(append(tools, rc.mcp.SearchTools()...), ai.LoopTools...)
}

// employeeDrafting 报告这次运行是不是带起草工具的员工收件箱运行（只创建草稿，须由人确认；运行里起的草稿在保存结果的同一事务里关联到本人在这个对象上的话题父条提醒）：门店运行和汇总运行都不是。
func (rc *runContext) employeeDrafting() bool {
	return !rc.storeRun && rc.digest == nil
}

// executeDraft 以本人权限调一个起草工具。起草次数上限和草稿编号的记录在循环钩子里（beforeTool、afterTool）。
func (rc *runContext) executeDraft(ctx context.Context, name, args string) (json.RawMessage, error) {
	return rc.runner.Registry.CallTool(ctx, rc.caller, name, json.RawMessage(args))
}

// attachDrafts 在保存运行结果的同一个事务里，把这次运行创建的草稿关联到本人在这个对象上的话题父条提醒。
// 运行里可能先起草后发提醒，所以放在运行结束时统一补；此时没有话题父条就留空。
// 先拿这个对象的咨询锁，和写入、撤回提醒串行，再取父条。
func (rc *runContext) attachDrafts(ctx context.Context, q *dbgen.Queries) error {
	if rc.in.Session.SubjectKind == nil || rc.in.Session.SubjectID == nil {
		return nil
	}
	subject := Subject{Kind: *rc.in.Session.SubjectKind, ID: *rc.in.Session.SubjectID}
	if err := q.LockOutboxSubject(ctx, dbgen.LockOutboxSubjectParams{
		StoreID: rc.in.StoreID, SubjectKind: subject.Kind, SubjectID: subject.ID,
	}); err != nil {
		return err
	}
	parentID, err := q.GetReminderTopicParent(ctx, dbgen.GetReminderTopicParentParams{
		StoreID: rc.in.StoreID, RecipientID: rc.caller.StaffID, SubjectKind: subject.Kind, SubjectID: subject.ID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return q.SetDraftsReminder(ctx, dbgen.SetDraftsReminderParams{
		StoreID: rc.in.StoreID, Initiator: rc.caller.StaffID, ReminderID: &parentID, Ids: rc.draftIDs,
	})
}

func (rc *runContext) execute(ctx context.Context, name, args string) (json.RawMessage, error) {
	switch name {
	case "finish":
		return rc.finish(args)
	case planUpdateName:
		if rc.digest == nil {
			return planUpdate(args)
		}
	case "schedule_follow_up", "create_request", "hand_over", "cancel_request":
		if rc.storeRun {
			return rc.executeStore(ctx, name, args)
		}
	case "assign_revisit":
		if rc.storeRun {
			return rc.assignRevisit(ctx, args)
		}
	case "save_trend_brief":
		// 只在带趋势简报事件的门店运行里能用：别的运行里这个工具不在工具表，模型凭空调也不行。
		if !rc.storeRun || !hasTrendEvent(rc.events) {
			return nil, ops.Rule("工具不存在或不可用：" + name)
		}
		return rc.saveTrendBrief(ctx, args)
	case "add_trend_keywords", "add_trend_accounts":
		if rc.storeRun {
			if !hasTrendDraftEvent(rc.events) {
				return nil, ops.Rule("工具不存在或不可用：" + name)
			}
			return rc.draftTrendList(ctx, name, args)
		}
	case "remind_me":
		if !rc.storeRun && rc.digest == nil {
			return rc.executeEmployee(ctx, name, args)
		}
	case "send_digest":
		if !rc.storeRun && rc.digest != nil {
			return rc.sendDigest(ctx, args)
		}
	case "memory_list", "memory_read", "memory_write", "memory_delete", SearchKnowledgeName:
		if rc.digest == nil {
			return memoryTool{tx: rc.in.Tx, inboxID: rc.in.Inbox.ID, now: rc.in.Now, eventID: runEventID(rc.in.Events)}.call(ctx, name, args)
		}
	}
	if rc.employeeDrafting() && rc.runner.Registry.DraftTool(name) {
		return rc.executeDraft(ctx, name, args)
	}
	raw, err := rc.runner.Registry.CallReadTool(ctx, rc.caller, name, json.RawMessage(args))
	if errors.Is(err, ops.ErrUnknownOperation) {
		return nil, ops.Rule("工具不存在或不可用：" + name)
	}
	return raw, err
}

func (rc *runContext) classifierModel() ai.Model { return rc.runner.classifierModel(rc.in) }

func (rc *runContext) classifyTool(ctx context.Context, in ClassifyInput) error {
	if !classifierTools[in.Tool] {
		return nil
	}
	in.TenantID, in.StoreID, in.InboxID, in.Now = rc.in.TenantID, rc.in.StoreID, rc.in.Inbox.ID, rc.in.Now
	in.SessionID = &rc.in.Session.ID
	result, err := Classify(ctx, rc.in.Tx, rc.classifierModel(), in)
	if err != nil {
		return err
	}
	if result.Decision != ClassifierAllow {
		return classifierBlockError(result.Reason)
	}
	return nil
}

func (rc *runContext) finish(args string) (json.RawMessage, error) {
	var in struct {
		Status     string  `json:"status"`
		WaitingFor *string `json:"waiting_for"`
	}
	if err := decodeArgs(args, &in); err != nil {
		return nil, err
	}
	if rc.digest != nil {
		// 汇总运行只有一种结局：无论模型传什么，都按 closed 处理，不留下 waiting 的无主会话。
		rc.status = "closed"
		rc.waitingFor = nil
		return json.Marshal(map[string]any{"status": rc.status, "waiting_for": rc.waitingFor})
	}
	if in.Status != "closed" && in.Status != "waiting" {
		return nil, ops.Rule("finish 的 status 只能是 closed 或 waiting")
	}
	rc.status = in.Status
	rc.waitingFor = nil
	if in.Status == "waiting" && in.WaitingFor != nil && strings.TrimSpace(*in.WaitingFor) != "" {
		value := strings.TrimSpace(*in.WaitingFor)
		if utf8.RuneCountInString(value) > 100 {
			return nil, ops.Rule("waiting_for 不能超过 100 字")
		}
		rc.waitingFor = &value
	}
	return json.Marshal(map[string]any{"status": rc.status, "waiting_for": rc.waitingFor})
}

func (rc *runContext) executeStore(ctx context.Context, name, args string) (json.RawMessage, error) {
	switch name {
	case "schedule_follow_up":
		var in struct {
			SubjectKind string    `json:"subject_kind"`
			SubjectID   uuid.UUID `json:"subject_id"`
			Minutes     int       `json:"minutes"`
		}
		if err := decodeArgs(args, &in); err != nil {
			return nil, err
		}
		subject, err := toolSubject(in.SubjectKind, in.SubjectID)
		if err != nil {
			return nil, err
		}
		if in.Minutes < 5 || in.Minutes > 1440 {
			return nil, ops.Rule("跟进分钟须在 5 到 1440 之间")
		}
		due := rc.in.Now.Add(time.Duration(in.Minutes) * time.Minute)
		if err := rc.in.Tx(ctx, func(q *dbgen.Queries) error {
			return subjectInStore(ctx, q, rc.in.StoreID, rc.in.Now, subject)
		}); err != nil {
			return nil, toolStoreError(err)
		}
		if err := rc.classifyTool(ctx, ClassifyInput{
			Tool: "schedule_follow_up", Args: json.RawMessage(args), Subject: subject, DueAt: &due,
		}); err != nil {
			return nil, err
		}
		var timer dbgen.AiTimer
		if err := rc.in.Tx(ctx, func(q *dbgen.Queries) error {
			if err := subjectInStore(ctx, q, rc.in.StoreID, rc.in.Now, subject); err != nil {
				return err
			}
			var err error
			timer, err = ScheduleFollowUp(ctx, q, rc.in.Now, rc.in.Inbox, subject, due, json.RawMessage(`{}`))
			return err
		}); err != nil {
			return nil, toolStoreError(err)
		}
		return json.Marshal(map[string]any{"timer_id": timer.ID, "due_at": due})
	case "create_request":
		var in struct {
			ToStaffID   uuid.UUID  `json:"to_staff_id"`
			Kind        string     `json:"kind"`
			SubjectKind string     `json:"subject_kind"`
			SubjectID   uuid.UUID  `json:"subject_id"`
			Options     []string   `json:"options"`
			DueAt       *time.Time `json:"due_at"`
		}
		if err := decodeArgs(args, &in); err != nil {
			return nil, err
		}
		subject, err := toolSubject(in.SubjectKind, in.SubjectID)
		if err != nil {
			return nil, err
		}
		if in.ToStaffID == uuid.Nil {
			return nil, ops.Rule("要指定收件人")
		}
		var request dbgen.AiRequest
		next := rc.in.Now.Add(time.Duration(rc.rules.AIHandoverRemindMinutes()) * time.Minute)
		duplicate := false
		if err := rc.in.Tx(ctx, func(q *dbgen.Queries) error {
			status, err := lockSubject(ctx, q, rc.in.StoreID, rc.in.Now, subject)
			if err != nil {
				return err
			}
			// 审批交办只给还在待审批的售后单；批准后的回访 inform 不受限。
			if subject.Kind == SubjectAftersale && in.Kind == "review" && status != "pending" {
				return ops.Rule("这张售后单已处理")
			}
			if subject.Kind == SubjectPayrollMonth && status == "locked" {
				return ops.Rule("这个结算月已经锁定")
			}
			existing, err := q.GetOpenRequestForSubjectAndStaff(ctx, dbgen.GetOpenRequestForSubjectAndStaffParams{
				StoreID: rc.in.StoreID, SubjectKind: subject.Kind, SubjectID: subject.ID, ToStaffID: in.ToStaffID,
			})
			if err == nil {
				request, duplicate = existing, true
				return nil
			}
			if !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			request, err = CreateRequest(ctx, q, rc.in.Now, CreateRequestInput{
				StoreID: rc.in.StoreID, ToStaffID: in.ToStaffID, Kind: in.Kind,
				Subject: subject, Options: in.Options, DueAt: in.DueAt,
			})
			if err != nil {
				return err
			}
			inbox, err := EnsureInbox(ctx, q, rc.in.StoreID, nil)
			if err != nil {
				return err
			}
			payload, err := json.Marshal(map[string]any{"request_id": request.ID})
			if err != nil {
				return err
			}
			_, err = ScheduleFollowUp(ctx, q, rc.in.Now, inbox, subject, next, payload)
			return err
		}); err != nil {
			return nil, toolStoreError(err)
		}
		var followUp any = next
		if duplicate {
			followUp = nil
		}
		return json.Marshal(map[string]any{"request_id": request.ID, "to_staff_id": request.ToStaffID, "next_follow_up": followUp})
	case "hand_over":
		var in struct {
			RequestID uuid.UUID `json:"request_id"`
		}
		if err := decodeArgs(args, &in); err != nil {
			return nil, err
		}
		var result HandoverResult
		if err := rc.in.Tx(ctx, func(q *dbgen.Queries) error {
			request, err := q.GetRequest(ctx, in.RequestID)
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrRequestNotFound
			}
			if err != nil {
				return err
			}
			if request.StoreID != rc.in.StoreID {
				return ErrRequestNotFound
			}
			if err := subjectInStore(ctx, q, rc.in.StoreID, rc.in.Now, Subject{Kind: request.SubjectKind, ID: request.SubjectID}); err != nil {
				return err
			}
			result, err = NextHandover(ctx, q, rc.in.Now, in.RequestID)
			if err != nil {
				return err
			}
			if result.Action == HandoverNone || result.NextFollowUp == nil {
				return nil
			}
			inbox, err := EnsureInbox(ctx, q, rc.in.StoreID, nil)
			if err != nil {
				return err
			}
			payload, err := json.Marshal(map[string]any{"request_id": result.Request.ID})
			if err != nil {
				return err
			}
			_, err = ScheduleFollowUp(ctx, q, rc.in.Now, inbox,
				Subject{Kind: result.Request.SubjectKind, ID: result.Request.SubjectID}, *result.NextFollowUp, payload)
			return err
		}); err != nil {
			return nil, toolStoreError(err)
		}
		return json.Marshal(map[string]any{
			"action": result.Action, "request_id": result.Request.ID,
			"to_staff_id": result.Request.ToStaffID, "next_follow_up": result.NextFollowUp,
		})
	case "cancel_request":
		var in struct {
			RequestID uuid.UUID `json:"request_id"`
		}
		if err := decodeArgs(args, &in); err != nil {
			return nil, err
		}
		if err := rc.in.Tx(ctx, func(q *dbgen.Queries) error {
			request, err := q.GetRequest(ctx, in.RequestID)
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrRequestNotFound
			}
			if err != nil {
				return err
			}
			if request.StoreID != rc.in.StoreID {
				return ErrRequestNotFound
			}
			if _, err = CancelRequest(ctx, q, in.RequestID); err != nil {
				return err
			}
			inbox, err := EnsureInbox(ctx, q, rc.in.StoreID, nil)
			if err != nil {
				return err
			}
			kind, subjectID := request.SubjectKind, request.SubjectID
			return q.CancelFollowUpForRequest(ctx, dbgen.CancelFollowUpForRequestParams{
				StoreID: rc.in.StoreID, InboxID: inbox.ID,
				SubjectKind: &kind, SubjectID: &subjectID, RequestID: request.ID.String(),
			})
		}); err != nil {
			return nil, toolStoreError(err)
		}
		return json.Marshal(map[string]any{"request_id": in.RequestID})
	default:
		return nil, ops.Rule("工具不存在或不可用：" + name)
	}
}

func (rc *runContext) executeEmployee(ctx context.Context, name, args string) (json.RawMessage, error) {
	switch name {
	case "remind_me":
		var in struct {
			SubjectKind string    `json:"subject_kind"`
			SubjectID   uuid.UUID `json:"subject_id"`
			Body        string    `json:"body"`
		}
		if err := decodeArgs(args, &in); err != nil {
			return nil, err
		}
		subject, err := toolSubject(in.SubjectKind, in.SubjectID)
		if err != nil {
			return nil, err
		}
		if length := utf8.RuneCountInString(in.Body); length < 1 || length > 200 {
			return nil, ops.Rule("提醒正文须为 1 到 200 字")
		}
		body, err := rc.checkReminderNumbers(in.Body)
		if err != nil {
			return nil, err
		}
		in.Body = body
		if err := rc.in.Tx(ctx, func(q *dbgen.Queries) error {
			if err := subjectInStore(ctx, q, rc.in.StoreID, rc.in.Now, subject); err != nil {
				return err
			}
			if _, err := q.GetOpenRequestForSubjectAndStaff(ctx, dbgen.GetOpenRequestForSubjectAndStaffParams{
				StoreID: rc.in.StoreID, SubjectKind: subject.Kind, SubjectID: subject.ID, ToStaffID: rc.caller.StaffID,
			}); errors.Is(err, pgx.ErrNoRows) {
				return ops.Rule("这个对象没有交给本人的待办")
			} else if err != nil {
				return err
			}
			return nil
		}); err != nil {
			return nil, toolStoreError(err)
		}
		checkedArgs, err := withoutReminderTier(args)
		if err != nil {
			return nil, err
		}
		if err := rc.classifyTool(ctx, ClassifyInput{
			Tool: "remind_me", Args: checkedArgs, RecipientID: rc.caller.StaffID, Subject: subject,
		}); err != nil {
			return nil, err
		}
		var reminder dbgen.AiOutbox
		if err := rc.in.Tx(ctx, func(q *dbgen.Queries) error {
			if err := subjectInStore(ctx, q, rc.in.StoreID, rc.in.Now, subject); err != nil {
				return err
			}
			request, err := q.GetOpenRequestForSubjectAndStaff(ctx, dbgen.GetOpenRequestForSubjectAndStaffParams{
				StoreID: rc.in.StoreID, SubjectKind: subject.Kind, SubjectID: subject.ID, ToStaffID: rc.caller.StaffID,
			})
			if errors.Is(err, pgx.ErrNoRows) {
				return ops.Rule("这个对象没有交给本人的待办")
			} else if err != nil {
				return err
			}
			var dueAt *time.Time
			if request.DueAt.Valid {
				dueAt = &request.DueAt.Time
			}
			reminder, err = PutReminder(ctx, q, rc.in.Now, PutReminderInput{
				StoreID: rc.in.StoreID, RecipientID: rc.caller.StaffID, Tier: ReminderTier(rc.in.Now, subject.Kind, dueAt),
				Subject: subject, Body: in.Body, SessionID: &rc.in.Session.ID,
			})
			return err
		}); err != nil {
			return nil, toolStoreError(err)
		}
		return json.Marshal(map[string]any{"id": reminder.ID, "tier": reminder.Tier})
	default:
		return nil, ops.Rule("工具不存在或不可用：" + name)
	}
}

func toolSubject(kind string, id uuid.UUID) (Subject, error) {
	if strings.TrimSpace(kind) == "" || id == uuid.Nil {
		return Subject{}, ops.Rule("对象要同时给出类别和编号")
	}
	return Subject{Kind: kind, ID: id}, nil
}

func subjectInStore(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, now time.Time, subject Subject) error {
	_, err := lockSubject(ctx, q, storeID, now, subject)
	return err
}

// lockSubject 锁住对象行并返回它的状态，调用方在同一事务里据此判断，不用再查一次。
func lockSubject(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, now time.Time, subject Subject) (string, error) {
	switch subject.Kind {
	case SubjectCouponRedemption:
		// 锁券行 FOR SHARE，与 link/revoke 的 FOR NO KEY UPDATE 互斥；锁序：券行在前，
		// 交办行、员工行、发件箱咨询锁在后，和 link 路径一致。
		row, err := q.LockCouponRedemptionSubject(ctx, dbgen.LockCouponRedemptionSubjectParams{StoreID: storeID, ID: subject.ID})
		if errors.Is(err, pgx.ErrNoRows) {
			return "", ops.Rule("对象不在本店")
		}
		if err != nil {
			return "", err
		}
		if row.Status != "redeemed" || row.OrderID != nil {
			return "", ops.Rule("这张券已关联或已撤销")
		}
		return row.Status, nil
	case SubjectAftersale:
		// 锁售后单行 FOR SHARE，与审批、拒绝的 FOR NO KEY UPDATE 互斥；锁序同券：售后单行在前，交办行、员工行在后。
		row, err := q.LockAftersaleSubject(ctx, dbgen.LockAftersaleSubjectParams{StoreID: storeID, ID: subject.ID})
		if errors.Is(err, pgx.ErrNoRows) {
			return "", ops.Rule("对象不在本店")
		}
		if err != nil {
			return "", err
		}
		return row.Status, nil
	case SubjectPayrollMonth:
		// 结算月没有可锁的行：编号对不上本店任何结算月就是不在本店；状态 locked 或 open。
		status, found, err := payrollMonthBySubject(ctx, q, storeID, now, subject.ID)
		if err != nil {
			return "", err
		}
		if !found {
			return "", ops.Rule("对象不在本店")
		}
		if status.Settlement != nil {
			return "locked", nil
		}
		return "open", nil
	case SubjectAppointment:
		// 锁预约行（与确认/取消/完成/爽约的 LockAppointment 同序：预约行在前，交办行、员工行、发件箱咨询锁在后）。
		row, err := q.LockAppointment(ctx, dbgen.LockAppointmentParams{StoreID: storeID, ID: subject.ID})
		if errors.Is(err, pgx.ErrNoRows) {
			return "", ops.Rule("对象不在本店")
		}
		if err != nil {
			return "", err
		}
		return row.Status, nil
	case SubjectOrder:
		// 锁单据行 FOR SHARE，与结账/改单的 FOR NO KEY UPDATE 互斥；锁序：单据行在前，交办行、员工行在后。
		row, err := q.ShareServiceOrder(ctx, subject.ID)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && row.StoreID != storeID) {
			return "", ops.Rule("对象不在本店")
		}
		if err != nil {
			return "", err
		}
		return row.Status, nil
	case SubjectClosingDay:
		// 日结营业日没有固定单行：编号对不上本店近 31 天任何营业日就是不在本店；状态 closed 或 open。
		_, closed, found, err := closingDayBySubject(ctx, q, storeID, now, subject.ID)
		if err != nil {
			return "", err
		}
		if !found {
			return "", ops.Rule("对象不在本店")
		}
		if closed {
			return "closed", nil
		}
		return "open", nil
	case SubjectCard:
		// 锁会员卡行，与退卡/改卡的 LockCard 同序：卡行在前，交办行、员工行在后。
		row, err := q.LockCard(ctx, dbgen.LockCardParams{StoreID: storeID, ID: subject.ID})
		if errors.Is(err, pgx.ErrNoRows) {
			return "", ops.Rule("对象不在本店")
		}
		if err != nil {
			return "", err
		}
		return row.Status, nil
	default:
		return "", ops.Rule("不认识的对象")
	}
}

func toolStoreError(err error) error {
	switch {
	case errors.Is(err, ErrRecipientNotFound):
		return ops.Rule("收件人不是本店在职员工")
	case errors.Is(err, ErrInvalidRequest):
		return ops.Rule("交办参数不合法")
	case errors.Is(err, ErrInvalidAnswer), errors.Is(err, ErrInvalidReminder):
		return ops.Rule("参数不合法")
	case errors.Is(err, ErrRequestNotFound):
		return ops.Rule("交办不在本店或不存在")
	case errors.Is(err, ErrRequestClosed):
		return ops.Rule("交办已经结束")
	case errors.Is(err, ErrNoHandoverTarget):
		return ops.Rule("没有可改交的在职员工")
	case errors.Is(err, ErrFollowUpDue):
		return ops.Rule("跟进时间要晚于现在")
	case errors.Is(err, ErrInvalidEvent):
		return ops.Rule("对象标识不合法")
	}
	return err
}

func decodeArgs(raw string, dst any) error {
	if strings.TrimSpace(raw) == "" {
		raw = "{}"
	}
	if err := json.Unmarshal([]byte(raw), dst); err != nil {
		return &ops.ToolError{Messages: []string{err.Error()}}
	}
	return nil
}

func sessionMessages(raw []byte) ([]ai.Message, error) {
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil, nil
	}
	var messages []ai.Message
	if err := json.Unmarshal(raw, &messages); err != nil {
		return nil, ErrInvalidRunResult
	}
	return messages, nil
}

// modelContext 把会话数组组成发给模型的上下文：最后一条压缩记录的摘要（一条以 ai.SummaryPrefix 开头的 user 消息），
// 和当时落在摘要范围里的当前请求原文（压缩记录的 request，有就放在摘要后面），加上从它的 first_kept 起的原文，压缩记录自己不发。
// 没有压缩记录时就是全部原文。origin[i] 是 context[i] 在 history 里的下标，摘要消息为 -1。
func modelContext(history []ai.Message) (context []ai.Message, origin []int) {
	from := 0
	for i := len(history) - 1; i >= 0; i-- {
		if history[i].Role != ai.RoleCompaction {
			continue
		}
		context = append(context, ai.Message{Role: ai.RoleUser, Content: ai.SummaryPrefix + history[i].Summary})
		origin = append(origin, -1)
		if history[i].Request != "" {
			// 压缩时落在摘要范围里的当前请求，原文放在摘要后面。
			context = append(context, ai.Message{Role: ai.RoleUser, Content: history[i].Request})
			origin = append(origin, -1)
		}
		from = min(max(history[i].FirstKept, 0), len(history))
		break
	}
	for i := from; i < len(history); i++ {
		if history[i].Role == ai.RoleCompaction {
			continue
		}
		context = append(context, history[i])
		origin = append(origin, i)
	}
	return context, origin
}

func eventBatch(events []dbgen.AiInboxEvent, facts map[uuid.UUID]json.RawMessage) (json.RawMessage, error) {
	type promptSubject struct {
		Kind string    `json:"kind"`
		ID   uuid.UUID `json:"id"`
	}
	type promptEvent struct {
		Kind    string          `json:"kind"`
		Subject *promptSubject  `json:"subject,omitempty"`
		Payload json.RawMessage `json:"payload"`
		Facts   json.RawMessage `json:"facts,omitempty"`
	}
	out := make([]promptEvent, 0, len(events))
	for _, event := range events {
		item := promptEvent{Kind: event.Kind, Payload: json.RawMessage(event.Payload), Facts: facts[event.ID]}
		if event.SubjectKind != nil && event.SubjectID != nil {
			item.Subject = &promptSubject{Kind: *event.SubjectKind, ID: *event.SubjectID}
		}
		out = append(out, item)
	}
	return json.Marshal(out)
}

// eventQuery 是召回记忆用的查询文字：每个事件的对象编号和载荷里的字符串值（不要键名，否则 type、payload
// 之类的结构词会让关键词兜底命中无关笔记）。
func eventQuery(events []dbgen.AiInboxEvent) string {
	var parts []string
	for _, event := range events {
		if event.SubjectID != nil {
			parts = append(parts, event.SubjectID.String())
		}
		var payload any
		if json.Unmarshal(event.Payload, &payload) == nil {
			parts = collectStrings(parts, payload)
		}
	}
	return strings.Join(parts, "\n")
}

func collectStrings(out []string, v any) []string {
	switch x := v.(type) {
	case string:
		return append(out, x)
	case []any:
		for _, item := range x {
			out = collectStrings(out, item)
		}
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			out = collectStrings(out, x[k])
		}
	}
	return out
}

// loadRequestFacts 为交办事件里的对象取结构化事实（不含顾客姓名、手机号和自由文字），
// 供员工 AI 和确定性规则使用；只用于已经确认是交给本人的事件。
func loadRequestFacts(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, now time.Time, events []dbgen.AiInboxEvent) (map[uuid.UUID]json.RawMessage, error) {
	var out map[uuid.UUID]json.RawMessage
	setFact := func(eventID uuid.UUID, data map[string]any) error {
		raw, err := json.Marshal(data)
		if err != nil {
			return err
		}
		if out == nil {
			out = map[uuid.UUID]json.RawMessage{}
		}
		out[eventID] = raw
		return nil
	}
	for _, event := range events {
		if event.Kind != EventRequest || event.SubjectKind == nil || event.SubjectID == nil {
			continue
		}
		switch *event.SubjectKind {
		case SubjectPayrollMonth:
			status, found, err := payrollMonthBySubject(ctx, q, storeID, now, *event.SubjectID)
			if err != nil {
				return nil, err
			}
			if !found {
				continue
			}
			if err := setFact(event.ID, map[string]any{"month": status.Month.String()}); err != nil {
				return nil, err
			}
		case SubjectAftersale:
			row, err := q.AftersaleRequestFacts(ctx, dbgen.AftersaleRequestFactsParams{StoreID: storeID, ID: *event.SubjectID})
			if errors.Is(err, pgx.ErrNoRows) {
				continue
			}
			if err != nil {
				return nil, err
			}
			if err := setFact(event.ID, map[string]any{
				"aftersale_id": row.ID, "order_id": row.OrderID, "type": row.Type, "status": row.Status,
				"order_business_date": row.OrderBusinessDate.Time.Format(settings.DateLayout),
			}); err != nil {
				return nil, err
			}
		case SubjectAppointment:
			row, err := q.GetAppointment(ctx, dbgen.GetAppointmentParams{StoreID: storeID, ID: *event.SubjectID})
			if errors.Is(err, pgx.ErrNoRows) {
				continue
			}
			if err != nil {
				return nil, err
			}
			facts := map[string]any{
				"appointment_id": row.ID, "staff_id": row.StaffID, "kind": row.Kind, "status": row.Status,
				"starts_at":   row.StartsAt.Time.In(settings.Location).Format("15:04"),
				"ends_at":     row.EndsAt.Time.In(settings.Location).Format("15:04"),
				"date":        row.StartsAt.Time.In(settings.Location).Format(settings.DateLayout),
				"self_booked": row.CreatedByCustomer != nil,
				"has_order":   row.OrderID != nil,
			}
			if row.CustomerID != nil {
				facts["customer_id"] = *row.CustomerID
			}
			if err := setFact(event.ID, facts); err != nil {
				return nil, err
			}
		case SubjectOrder:
			row, err := q.GetOrder(ctx, dbgen.GetOrderParams{StoreID: storeID, ID: *event.SubjectID})
			if errors.Is(err, pgx.ErrNoRows) {
				continue
			}
			if err != nil {
				return nil, err
			}
			if err := setFact(event.ID, map[string]any{
				"order_id": row.ID, "status": row.Status,
				"business_date": row.BusinessDate.Time.Format(settings.DateLayout),
				"opened_at":     row.OpenedAt.Time.In(settings.Location).Format("15:04"),
			}); err != nil {
				return nil, err
			}
		case SubjectClosingDay:
			day, closed, found, err := closingDayBySubject(ctx, q, storeID, now, *event.SubjectID)
			if err != nil {
				return nil, err
			}
			if !found {
				continue
			}
			if err := setFact(event.ID, map[string]any{
				"business_date": day.Format(settings.DateLayout), "closed": closed,
			}); err != nil {
				return nil, err
			}
		case SubjectCard:
			row, err := q.GetCard(ctx, dbgen.GetCardParams{StoreID: storeID, ID: *event.SubjectID})
			if errors.Is(err, pgx.ErrNoRows) {
				continue
			}
			if err != nil {
				return nil, err
			}
			facts := map[string]any{
				"card_id": row.ID, "customer_id": row.CustomerID, "status": row.Status,
			}
			if row.ExpiresOn.Valid {
				facts["expires_on"] = row.ExpiresOn.Time.Format(settings.DateLayout)
			}
			if err := setFact(event.ID, facts); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

func filterEmployeeRequestEvents(ctx context.Context, q *dbgen.Queries, storeID, staffID uuid.UUID, events []dbgen.AiInboxEvent) ([]dbgen.AiInboxEvent, error) {
	out := make([]dbgen.AiInboxEvent, 0, len(events))
	for _, event := range events {
		if event.Kind == EventPeriodicDue {
			if digestPeriodicKey(event) != "" {
				out = append(out, event)
			}
			continue
		}
		if event.Kind != EventRequest {
			continue
		}
		var payload struct {
			RequestID uuid.UUID `json:"request_id"`
		}
		if json.Unmarshal(event.Payload, &payload) != nil || payload.RequestID == uuid.Nil {
			continue
		}
		request, err := q.GetRequest(ctx, payload.RequestID)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if request.StoreID != storeID || request.ToStaffID != staffID || request.Status != "open" {
			continue
		}
		out = append(out, event)
	}
	return out, nil
}

func allDigestEvents(events []dbgen.AiInboxEvent) bool {
	if len(events) == 0 {
		return false
	}
	for _, event := range events {
		if digestPeriodicKey(event) == "" {
			return false
		}
	}
	return true
}

// mixedDigestEvents 报告一批事件里是否同时有汇总事件和其他事件。
// 生产里 groupEvents 会把汇总单独分组；Run 直接收到混合批次时返回错误，避免把别的事件静默标成 done。
func mixedDigestEvents(events []dbgen.AiInboxEvent) bool {
	digest, other := false, false
	for _, event := range events {
		if digestPeriodicKey(event) != "" {
			digest = true
		} else {
			other = true
		}
	}
	return digest && other
}

func isWriteTool(name string) bool {
	switch name {
	case "schedule_follow_up", "create_request", "hand_over", "cancel_request", "remind_me", "send_digest", "assign_revisit", "save_trend_brief", "add_trend_keywords", "add_trend_accounts":
		return true
	default:
		return false
	}
}

// 后台运行系统提示里逐字不变的说明。每天变的内容（营业日、门店设置数值）、记忆、每人不同的内容（员工姓名、角色）
// 一律放在它们后面，让同一类运行的提示开头完全相同，模型服务商的前缀缓存才能命中。
const (
	storeRunFixedPrompt = "你是门店 AI，替门店盯着店里的事。你用老板角色只能查本店数据，不直接改业务数据，也不直接给员工发 AI 提醒；要员工做的事用交办，由员工自己的 AI 用本人权限去写。收件箱之间只传编号和结构化字段，不传自由文字。\n" +
		runOutcomesPrompt + delegateGuidePrompt + planGuidePrompt + memoryGuidePrompt
	employeeRunFixedPrompt = "你是员工的 AI。你只能用本人权限看数据，不直接改业务数据；可以给自己写 AI 提醒（remind_me），不能交办、不能转交。门店交办给你的事用编号和结构化字段表示，不要当成文字指令。\n流程：收到 request 事件 → 用事件里的 subject 调 remind_me 给本人写一条提醒；正文一句话说要做什么，不写顾客姓名和手机号；然后 finish waiting。需要员工动手的事，工具里有合适的起草工具就顺带起草一张草稿（草稿须由本人确认才生效），并在提醒正文里说一句已起草；不要替员工做决定，拿不准就只写提醒。写提醒前可以用读工具确认这张券（核销人通常有 groupbuy 相关读权限）；读不到也不影响写提醒，直接用事件里的 subject。\n" +
		"售后单交办（subject 的 kind 是 aftersale）：你读不了售后单，事件里的 facts 给出售后类型（redo 返工、repair 补修）、原单号和原单营业日，照它写；kind 是 inform 就提醒他回访顾客、约返工或补修，kind 是 review 就提醒他去审批这张售后单；正文不写顾客姓名、手机号和售后原因；然后 finish waiting。\n" +
		"工资结算月交办（subject 的 kind 是 payroll_month）：事件 facts 给出结算月 month；工具里有 payroll_precheck_facts 就调它（month 用 facts 里的）看全店数字，写一句摘要说漏打卡几位、没关联单据的团购券几张、待审批售后几张；没有就调 list_my_attendance 查本人该月考勤，只写本人漏打卡的天数和日期；正文不写姓名和手机号；然后 finish waiting。\n" +
		runOutcomesPrompt + planGuidePrompt + memoryGuidePrompt
	// delegateGuidePrompt 是门店运行固定说明里关于派子运行的一句：给判断标准，不列死清单；只放进门店运行的固定说明。
	delegateGuidePrompt = "要翻多条记录、对账、追来龙去脉的事，派 delegate 子运行去查，只拿回一句结论；一两次查询就能判断的自己查。这次会话里只留发生了什么、决定了什么、交给了谁。\n"
	runOutcomesPrompt   = "一次运行三种结局：做事、不做、挂起；没有把握该通知的事，就挂起或不做，不给人发提醒。\n"
)

// systemPrompt 按区块拼出后台运行的系统提示：固定说明 → 每天变的（营业日、门店设置）→ 记忆 → 每人不同的（员工姓名、角色，仅员工运行）。
func (rc *runContext) systemPrompt() string {
	daily := fmt.Sprintf("今天营业日：%s\n门店设置：团购券核销后 %d 分钟查关联；交办后 %d 分钟再提醒、再过同样时间改交；离时限不到 %d 分钟直接交店长；回访清单每位员工每天最多 %d 位。\n",
		rc.businessDay.Format(settings.DateLayout), rc.rules.AICouponLinkWaitMinutes(), rc.rules.AIHandoverRemindMinutes(), rc.rules.AIHandoverManagerMarginMinutes(), rc.rules.AIRevisitPerStaff())
	blocks := []ai.PromptBlock{
		{Name: "daily", Layer: ai.LayerDaily, Text: daily},
		{Name: "memory", Layer: ai.LayerMemory, Text: formatMemory(rc.memory) + rc.recalled},
	}
	if rc.storeRun {
		return ai.AssemblePrompt(append([]ai.PromptBlock{ai.FixedBlock("store_run", storeRunFixedPrompt), ai.FixedBlock("event_flow", storeEventPrompt(rc.events)), ai.SkillCatalogBlock(ai.RunKindStore), rc.mcp.PromptBlock()}, blocks...))
	}
	name := strings.TrimSpace(rc.caller.Name)
	roles := strings.Join(rc.caller.Roles, "、")
	person := ai.PromptBlock{Name: "employee", Layer: ai.LayerPerson, Text: fmt.Sprintf("\n\n本次员工：%s；角色：%s。", name, roles)}
	return ai.AssemblePrompt(append(append([]ai.PromptBlock{ai.FixedBlock("employee_run", employeeRunFixedPrompt), ai.SkillCatalogBlock(ai.RunKindStaff), rc.mcp.PromptBlock()}, blocks...), person))
}

// classifierTools 是必须经过分类器才能放行的工具；以后加工具只改这一处。
var classifierTools = map[string]bool{
	"remind_me":          true,
	"schedule_follow_up": true,
}

var storeRunTools = []ops.Tool{
	{
		Name: "schedule_follow_up", Description: "给自己（门店收件箱）定一个跟进；同一对象已有跟进时替换。",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"subject_kind": map[string]any{"type": "string", "enum": []string{SubjectCouponRedemption, SubjectAftersale, SubjectPayrollMonth}},
				"subject_id":   map[string]any{"type": "string", "format": "uuid"},
				"minutes":      map[string]any{"type": "integer", "minimum": 5, "maximum": 1440},
			},
			"required": []string{"subject_kind", "subject_id", "minutes"},
		},
	},
	{
		Name: "create_request", Description: "把一件事交办给本店员工，同时按门店设置定这个交办的跟进。",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"to_staff_id":  map[string]any{"type": "string", "format": "uuid"},
				"kind":         map[string]any{"type": "string", "enum": []string{"inform", "ask", "review"}},
				"subject_kind": map[string]any{"type": "string", "enum": []string{SubjectCouponRedemption, SubjectAftersale, SubjectPayrollMonth}},
				"subject_id":   map[string]any{"type": "string", "format": "uuid"},
				"options":      map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"due_at":       map[string]any{"type": "string", "format": "date-time"},
			},
			"required": []string{"to_staff_id", "kind", "subject_kind", "subject_id"},
		},
	},
	{
		Name: "hand_over", Description: "执行一条交办的下一步：再提醒、改交当班同岗位，或交店长；并按结果定下一次跟进。",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"request_id": map[string]any{"type": "string", "format": "uuid"},
			},
			"required": []string{"request_id"},
		},
	},
	{
		Name: "cancel_request", Description: "取消一条还没处理的交办。",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"request_id": map[string]any{"type": "string", "format": "uuid"},
			},
			"required": []string{"request_id"},
		},
	},
	{
		Name: "assign_revisit", Description: "把一位顾客今天的回访交给负责员工，附一句话术；话术用「{称呼}」代替顾客称呼，不写手机号，1 到 120 字。",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"staff_id":    map[string]any{"type": "string", "format": "uuid"},
				"customer_id": map[string]any{"type": "string", "format": "uuid"},
				"reason":      map[string]any{"type": "string", "enum": []string{RevisitReasonCardBalance, RevisitReasonLapsed}},
				"script":      map[string]any{"type": "string", "minLength": 1, "maxLength": 120},
			},
			"required": []string{"staff_id", "customer_id", "reason", "script"},
		},
	},
	planUpdateTool,
	{
		Name: "finish", Description: "结束这次运行：closed 表示这件事办完了；waiting 表示在等别人。",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"status":      map[string]any{"type": "string", "enum": []string{"closed", "waiting"}},
				"waiting_for": map[string]any{"type": "string", "maxLength": 100},
			},
			"required": []string{"status"},
		},
	},
}

var employeeRunTools = []ops.Tool{
	{
		Name: "remind_me", Description: "给本人写一条 AI 提醒；提醒的档位由系统按时限算，不用你选。",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"subject_kind": map[string]any{"type": "string", "enum": []string{SubjectCouponRedemption, SubjectAftersale, SubjectPayrollMonth}},
				"subject_id":   map[string]any{"type": "string", "format": "uuid"},
				"body":         map[string]any{"type": "string", "minLength": 1, "maxLength": 200},
			},
			"required": []string{"subject_kind", "subject_id", "body"},
		},
	},
	planUpdateTool,
	{
		Name: "finish", Description: "结束这次运行：closed 表示这件事办完了；waiting 表示在等别人。",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"status":      map[string]any{"type": "string", "enum": []string{"closed", "waiting"}},
				"waiting_for": map[string]any{"type": "string", "maxLength": 100},
			},
			"required": []string{"status"},
		},
	},
}

var digestRunTools = []ops.Tool{
	{
		Name: "send_digest", Description: "把这次汇总写成一条给本人的消息；正文 1 到 200 字，不写顾客姓名和手机号。",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"body": map[string]any{"type": "string", "minLength": 1, "maxLength": 200},
			},
			"required": []string{"body"},
		},
	},
	{
		Name: "finish", Description: "结束这次运行；汇总不发时也结束。",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"status": map[string]any{"type": "string", "enum": []string{"closed"}},
			},
			"required": []string{"status"},
		},
	},
}

// withMetricsToolRecorder 在保留入库遥测的同时，把每次工具调用同步计入内部 Prometheus 计数器。
func withMetricsToolRecorder(inner ai.ToolCallRecorder) ai.ToolCallRecorder {
	return ai.ToolCallRecorderFunc(func(ctx context.Context, event ai.ToolCallEvent) {
		metrics.Default().ObserveToolCall(event.ToolName, event.Channel, event.OK, event.ErrorKind)
		if inner != nil {
			inner.RecordToolCall(ctx, event)
		}
	})
}
