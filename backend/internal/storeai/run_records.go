package storeai

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/aiusage"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/perm"
	"github.com/wzhlinhai/salon/backend/internal/privacy"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

const (
	// defaultRunListLimit 是 list_ai_runs 不给 limit 时一页的条数。
	defaultRunListLimit = 50

	// 运行记录里一步（AIRunStep）的角色。
	runStepUser      = "user"
	runStepAssistant = "assistant"
	runStepTool      = "tool"
	// runStepNotice 是运行自己追加的提醒和收尾核对的打回，不是要办的事。
	runStepNotice = "notice"
)

// RegisterRuns 声明后台看 AI 运行记录的四个只读操作、技能使用统计（ai_skill_stats）和员工对话每一轮的调用过程（两个只读操作，chat_trace_ops.go）；都不向 AI 开放。prices 是按模型配的单价，用来估算每次运行的花费。
func RegisterRuns(r *ops.Registry, prices aiusage.Prices) {
	registerSkillStats(r)
	registerChatTrace(r)
	ops.Register(r, ops.Operation[ListAIRunsInput, AIRunList]{
		Name: "list_ai_runs", Summary: "列出一个收件箱里的 AI 运行（会话），最近更新的在前：状态、事件摘要、失败原因、结束原因、计划进度、模型调用次数 token 和估算花费", Kind: ops.Read,
		Permission: ops.LoggedIn, AI: ops.AINone,
		Handle: func(ctx context.Context, env ops.Env, in *ListAIRunsInput) (*AIRunList, error) {
			return listAIRuns(ctx, env, in, prices)
		},
	})
	ops.Register(r, ops.Operation[GetAIRunInput, AIRunDetail]{
		Name: "get_ai_run", Summary: "取一次 AI 运行的详情：事件、计划清单、按顺序的消息和工具调用、子运行结论、收尾核对、模型调用次数 token 和估算花费", Kind: ops.Read,
		Permission: ops.LoggedIn, AI: ops.AINone,
		Handle: func(ctx context.Context, env ops.Env, in *GetAIRunInput) (*AIRunDetail, error) {
			return getAIRun(ctx, env, in, prices)
		},
	})
	ops.Register(r, ops.Operation[AIRunEndSummaryInput, AIRunEndSummary]{
		Name: "ai_run_end_summary", Summary: "最近 7 个营业日里 AI 运行按结束原因（自然结束、软收尾、撞期限、失败）每天的个数", Kind: ops.Read,
		Permission: ops.LoggedIn, AI: ops.AINone, Handle: aiRunEndSummary,
	})
	ops.Register(r, ops.Operation[GetAIRunToolResultInput, AIRunToolResult]{
		Name: "get_ai_run_tool_result", Summary: "取一次 AI 运行里某次工具调用存档的完整结果", Kind: ops.Read,
		Permission: ops.LoggedIn, AI: ops.AINone, Handle: getAIRunToolResult,
	})
}

// ListAIRunsInput 选一个收件箱，按更新时间倒序翻页：游标是上一页最后一条的 updated_at 和 id，两个要一起给。
type ListAIRunsInput struct {
	Scope           string     `json:"scope" enum:"store,me" doc:"store 是门店收件箱的运行（老板）；me 是本人收件箱的运行"`
	BeforeUpdatedAt *time.Time `json:"before_updated_at,omitempty" doc:"上一页最后一条的 updated_at；和 before_id 一起给"`
	BeforeID        *uuid.UUID `json:"before_id,omitempty" doc:"上一页最后一条的 id；和 before_updated_at 一起给"`
	Limit           int32      `json:"limit,omitempty" minimum:"0" maximum:"200" doc:"一页几条，默认 50"`
}

// AIRunList 是一页 AI 运行，最近更新的在前。
type AIRunList struct {
	Runs    []AIRun `json:"runs"`
	HasMore bool    `json:"has_more" doc:"后面还有更早的运行"`
}

// AIRunSubject 是一次运行围绕的业务对象。
type AIRunSubject struct {
	Kind string    `json:"kind"`
	ID   uuid.UUID `json:"id"`
}

// AIRunEvents 是一次运行接进来的事件摘要。
type AIRunEvents struct {
	Count   int        `json:"count"`
	Kinds   []string   `json:"kinds" doc:"按 kind 去重，保持首次出现的顺序"`
	FirstAt *time.Time `json:"first_at" doc:"最早一条事件的创建时间；没有事件为空"`
}

// AIRunPlanProgress 是计划清单的进度：步骤总数和已完成数，没有清单都是 0。
type AIRunPlanProgress struct {
	Total int `json:"total"`
	Done  int `json:"done"`
}

// AIRun 是一次 AI 运行（一个会话）的概览；员工对话的会话不算运行。
type AIRun struct {
	ID         uuid.UUID            `json:"id"`
	CreatedAt  time.Time            `json:"created_at"`
	UpdatedAt  time.Time            `json:"updated_at"`
	Subject    *AIRunSubject        `json:"subject"`
	Status     string               `json:"status" enum:"active,waiting,closed"`
	WaitingFor *string              `json:"waiting_for"`
	Events     AIRunEvents          `json:"events"`
	LastError  *string              `json:"last_error" doc:"会话里最近一条失败事件的失败原因；没有为空"`
	EndReason  *string              `json:"end_reason" enum:"natural,wrap_up_time,wrap_up_loop,wrap_up_budget,deadline,failed" doc:"最近一次运行的结束原因：自然结束、进软收尾后结束（时间、循环、预算）、撞上运行期限、其他失败；没记的旧运行为空"`
	Plan       AIRunPlanProgress    `json:"plan"`
	Usage      aiusage.UsageFigures `json:"usage" doc:"这次运行（会话）下全部模型调用的用量，含子运行、压缩的调用；记忆提取不挂会话，不计入（只在用量页 memory 类别）；estimated_cost 为空表示用到的模型没配单价或没有已知 token，是未估算，不是 0"`
}

// GetAIRunInput 选一个收件箱里的一次运行。
type GetAIRunInput struct {
	Scope string    `json:"scope" enum:"store,me" doc:"store 是门店收件箱的运行（老板）；me 是本人收件箱的运行"`
	ID    uuid.UUID `json:"id"`
}

// AIRunEvent 是一次运行接进来的一条事件。
type AIRunEvent struct {
	ID        uuid.UUID       `json:"id"`
	Kind      string          `json:"kind"`
	Status    string          `json:"status" enum:"pending,running,done,failed"`
	Attempts  int32           `json:"attempts"`
	CreatedAt time.Time       `json:"created_at"`
	DoneAt    *time.Time      `json:"done_at"`
	LastError *string         `json:"last_error"`
	Payload   json.RawMessage `json:"payload" doc:"事件载荷原文（JSON 对象）"`
}

// AIRunPlanStep 是计划清单的一步。
type AIRunPlanStep struct {
	Step   string `json:"step"`
	Status string `json:"status" enum:"pending,in_progress,done"`
}

// AIRunToolCall 是模型发起的一次工具调用。
type AIRunToolCall struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments" doc:"参数原文"`
}

// AIRunStep 是一次运行里按顺序的一步：要办的事（user）、模型的话和工具调用（assistant）、工具结果（tool）、运行自己的提醒或打回（notice）。
type AIRunStep struct {
	Role       string          `json:"role" enum:"user,assistant,tool,notice"`
	Text       string          `json:"text"`
	ToolCalls  []AIRunToolCall `json:"tool_calls" doc:"只有 assistant 步骤有"`
	ToolCallID string          `json:"tool_call_id" doc:"只有 tool 步骤有：它回答的那次调用"`
	Archived   bool            `json:"archived" doc:"tool 步骤的结果超长，text 只是预览，完整结果用 get_ai_run_tool_result 取"`
}

// AIRunToolOutcome 是一次工具调用的结果摘要：按调用顺序，失败的带错误文字（就是模型看到的，5xx 已是固定文字），成功的不带结果正文。
type AIRunToolOutcome struct {
	ToolCallID string `json:"tool_call_id"`
	Name       string `json:"name"`
	Failed     bool   `json:"failed"`
	Error      string `json:"error" doc:"只有失败的调用有：模型看到的错误文字"`
}

// AIRunSubRun 是这次运行里 delegate 开的一个子运行，只给任务和结论。
type AIRunSubRun struct {
	ParentToolCallID string    `json:"parent_tool_call_id"`
	Task             string    `json:"task"`
	Status           string    `json:"status" enum:"running,done,failed"`
	Conclusion       string    `json:"conclusion"`
	CreatedAt        time.Time `json:"created_at"`
	UpdatedAt        time.Time `json:"updated_at"`
}

// AIRunVerify 是收尾核对的结果：把 finish(closed) 打回过几次，和最近一次打回的原因。
type AIRunVerify struct {
	Rejects    int    `json:"rejects"`
	LastReason string `json:"last_reason"`
}

// AIRunDetail 是一次 AI 运行的详情。
type AIRunDetail struct {
	Run     AIRun              `json:"run"`
	Events  []AIRunEvent       `json:"events"`
	Plan    []AIRunPlanStep    `json:"plan"`
	Steps   []AIRunStep        `json:"steps"`
	Tools   []AIRunToolOutcome `json:"tool_calls"`
	SubRuns []AIRunSubRun      `json:"subruns"`
	Verify  AIRunVerify        `json:"verify"`
}

// GetAIRunToolResultInput 选一次运行里的一次工具调用。
type GetAIRunToolResultInput struct {
	Scope      string    `json:"scope" enum:"store,me" doc:"store 是门店收件箱的运行（老板）；me 是本人收件箱的运行"`
	RunID      uuid.UUID `json:"run_id"`
	ToolCallID string    `json:"tool_call_id" minLength:"1"`
}

// AIRunToolResult 是一次工具调用存档的完整结果。
type AIRunToolResult struct {
	ToolCallID string `json:"tool_call_id"`
	Content    string `json:"content"`
}

// runEvent 是算运行概览要用的事件字段；列表只取这几列，详情从完整事件里取。
type runEvent struct {
	kind      string
	status    string
	lastError *string
	createdAt time.Time
}

// phoneMasker 返回遮手机号的函数：调用者有完整手机号权限就原样返回，否则遮掉文字里的手机号。
// 运行记录里的消息、参数、结果、事件载荷都是自由文字，可能带顾客手机号。
func phoneMasker(env ops.Env) func(string) string {
	if env.Caller.Has(perm.CustomerFullPhone) {
		return func(text string) string { return text }
	}
	return privacy.MaskPhonesInText
}

// maskJSON 遮掉一段 JSON 里的手机号；遮完不再是合法 JSON（手机号是裸数字）时，退回成一个字符串。
func maskJSON(mask func(string) string, raw json.RawMessage) json.RawMessage {
	masked := mask(string(raw))
	if json.Valid([]byte(masked)) {
		return json.RawMessage(masked)
	}
	quoted, _ := json.Marshal(masked)
	return quoted
}

// runSession 取调用者在这个范围能看到的一次运行：范围规则和 AI 记忆一样（memoryInbox）；
// 收件箱不存在、或编号不在这个收件箱里（别人的、门店的、员工对话的）一律 ErrNotFound，不区分「不存在」和「没权限」。
func runSession(ctx context.Context, env ops.Env, scope string, id uuid.UUID) (dbgen.ListAIRunSessionsRow, uuid.UUID, error) {
	inboxID, ok, err := memoryInbox(ctx, env, scope, false)
	if err != nil {
		return dbgen.ListAIRunSessionsRow{}, uuid.Nil, err
	}
	if !ok {
		return dbgen.ListAIRunSessionsRow{}, uuid.Nil, ops.ErrNotFound
	}
	row, err := env.Q.GetAIRunSession(ctx, dbgen.GetAIRunSessionParams{StoreID: env.Caller.StoreID, InboxID: inboxID, ID: id})
	if errors.Is(err, pgx.ErrNoRows) {
		return dbgen.ListAIRunSessionsRow{}, uuid.Nil, ops.ErrNotFound
	}
	return dbgen.ListAIRunSessionsRow(row), inboxID, err
}

// runOverview 由会话行、它的事件和它的消息拼出概览；失败原因取最近一条失败事件的。
func runOverview(row dbgen.ListAIRunSessionsRow, events []runEvent, history []ai.Message, usage aiusage.UsageFigures, mask func(string) string) AIRun {
	run := AIRun{
		ID: row.ID, CreatedAt: row.CreatedAt.Time, UpdatedAt: row.UpdatedAt.Time,
		Status: row.Status, Events: AIRunEvents{Count: len(events), Kinds: []string{}}, Usage: usage,
	}
	if row.WaitingFor != nil {
		waitingFor := mask(*row.WaitingFor)
		run.WaitingFor = &waitingFor
	}
	run.EndReason = row.EndReason
	if row.SubjectKind != nil && row.SubjectID != nil {
		run.Subject = &AIRunSubject{Kind: *row.SubjectKind, ID: *row.SubjectID}
	}
	seen := map[string]bool{}
	for _, event := range events {
		if run.Events.FirstAt == nil {
			first := event.createdAt
			run.Events.FirstAt = &first
		}
		if !seen[event.kind] {
			seen[event.kind] = true
			run.Events.Kinds = append(run.Events.Kinds, event.kind)
		}
		if event.status == "failed" && event.lastError != nil {
			masked := mask(*event.lastError)
			run.LastError = &masked
		}
	}
	plan := planFromHistory(history)
	run.Plan.Total = len(plan)
	run.Plan.Done = len(plan) - len(unfinishedSteps(plan))
	return run
}

// runUsage 一次查询取一批运行各自的用量；没有调用的运行是零值（调用 0 次、花费为空）。
func runUsage(ctx context.Context, env ops.Env, ids []uuid.UUID, prices aiusage.Prices) (map[uuid.UUID]aiusage.UsageFigures, error) {
	rows, err := env.Q.AIUsageBySessions(ctx, dbgen.AIUsageBySessionsParams{StoreID: env.Caller.StoreID, SessionIds: ids})
	if err != nil {
		return nil, err
	}
	return aiusage.SessionFigures(rows, prices), nil
}

func listAIRuns(ctx context.Context, env ops.Env, in *ListAIRunsInput, prices aiusage.Prices) (*AIRunList, error) {
	if (in.BeforeUpdatedAt == nil) != (in.BeforeID == nil) {
		return nil, ops.Rule("翻页要同时给 before_updated_at 和 before_id")
	}
	inboxID, ok, err := memoryInbox(ctx, env, in.Scope, false)
	if err != nil {
		return nil, err
	}
	out := &AIRunList{Runs: []AIRun{}}
	if !ok {
		return out, nil
	}
	limit := in.Limit
	if limit == 0 {
		limit = defaultRunListLimit
	}
	// 多取一条，只为知道后面还有没有。
	rows, err := env.Q.ListAIRunSessions(ctx, dbgen.ListAIRunSessionsParams{
		StoreID: env.Caller.StoreID, InboxID: inboxID, BeforeUpdatedAt: optionalTimestamp(in.BeforeUpdatedAt), BeforeID: in.BeforeID, RowLimit: limit + 1,
	})
	if err != nil {
		return nil, err
	}
	if int32(len(rows)) > limit {
		rows, out.HasMore = rows[:limit], true
	}
	ids := make([]uuid.UUID, len(rows))
	for i, row := range rows {
		ids[i] = row.ID
	}
	summaries, err := env.Q.ListAIRunEventSummaries(ctx, dbgen.ListAIRunEventSummariesParams{StoreID: env.Caller.StoreID, InboxID: inboxID, SessionIds: ids})
	if err != nil {
		return nil, err
	}
	bySession := map[uuid.UUID][]runEvent{}
	for _, summary := range summaries {
		bySession[*summary.SessionID] = append(bySession[*summary.SessionID], runEvent{
			kind: summary.Kind, status: summary.Status, lastError: summary.LastError, createdAt: summary.CreatedAt.Time,
		})
	}
	usage, err := runUsage(ctx, env, ids, prices)
	if err != nil {
		return nil, err
	}
	mask := phoneMasker(env)
	for _, row := range rows {
		history, err := sessionMessages(row.Messages)
		if err != nil {
			return nil, err
		}
		out.Runs = append(out.Runs, runOverview(row, bySession[row.ID], history, usage[row.ID], mask))
	}
	return out, nil
}

func getAIRun(ctx context.Context, env ops.Env, in *GetAIRunInput, prices aiusage.Prices) (*AIRunDetail, error) {
	row, inboxID, err := runSession(ctx, env, in.Scope, in.ID)
	if err != nil {
		return nil, err
	}
	history, err := sessionMessages(row.Messages)
	if err != nil {
		return nil, err
	}
	rows, err := env.Q.ListAIRunEvents(ctx, dbgen.ListAIRunEventsParams{StoreID: env.Caller.StoreID, InboxID: inboxID, SessionID: &row.ID})
	if err != nil {
		return nil, err
	}
	subRuns, err := env.Q.ListAIRunSubRuns(ctx, dbgen.ListAIRunSubRunsParams{StoreID: env.Caller.StoreID, SessionID: &row.ID})
	if err != nil {
		return nil, err
	}
	usage, err := runUsage(ctx, env, []uuid.UUID{row.ID}, prices)
	if err != nil {
		return nil, err
	}
	mask := phoneMasker(env)
	events := make([]runEvent, len(rows))
	detail := &AIRunDetail{Events: make([]AIRunEvent, len(rows)), Plan: []AIRunPlanStep{}, SubRuns: make([]AIRunSubRun, len(subRuns))}
	for i, event := range rows {
		events[i] = runEvent{kind: event.Kind, status: event.Status, lastError: event.LastError, createdAt: event.CreatedAt.Time}
		var doneAt *time.Time
		if event.DoneAt.Valid {
			doneAt = &event.DoneAt.Time
		}
		var lastError *string
		if event.LastError != nil {
			masked := mask(*event.LastError)
			lastError = &masked
		}
		detail.Events[i] = AIRunEvent{
			ID: event.ID, Kind: event.Kind, Status: event.Status, Attempts: event.Attempts, CreatedAt: event.CreatedAt.Time,
			DoneAt: doneAt, LastError: lastError, Payload: maskJSON(mask, event.Payload),
		}
	}
	detail.Run = runOverview(row, events, history, usage[row.ID], mask)
	for _, item := range planFromHistory(history) {
		detail.Plan = append(detail.Plan, AIRunPlanStep{Step: mask(item.Step), Status: item.Status})
	}
	detail.Steps = runSteps(history, mask)
	detail.Tools = runToolOutcomes(history, mask)
	detail.Verify = runVerify(history, mask)
	for i, sub := range subRuns {
		detail.SubRuns[i] = AIRunSubRun{
			ParentToolCallID: sub.ParentToolCallID, Task: mask(sub.Task), Status: sub.Status, Conclusion: mask(sub.Conclusion),
			CreatedAt: sub.CreatedAt.Time, UpdatedAt: sub.UpdatedAt.Time,
		}
	}
	return detail, nil
}

// runSteps 把会话消息按顺序列成运行的步骤；压缩记录和系统消息不给。
func runSteps(history []ai.Message, mask func(string) string) []AIRunStep {
	steps := []AIRunStep{}
	for _, message := range history {
		step := AIRunStep{Text: mask(message.Content), ToolCalls: []AIRunToolCall{}}
		switch message.Role {
		case ai.RoleUser:
			step.Role = runStepUser
			if isRunNotice(message) {
				step.Role = runStepNotice
			}
		case ai.RoleAssistant:
			step.Role = runStepAssistant
			for _, call := range message.ToolCalls {
				step.ToolCalls = append(step.ToolCalls, AIRunToolCall{ID: call.ID, Name: call.Name, Arguments: mask(call.Arguments)})
			}
		case ai.RoleTool:
			step.Role = runStepTool
			step.ToolCallID = message.ToolCallID
			step.Archived = message.ArchiveID != nil
		default:
			continue
		}
		steps = append(steps, step)
	}
	return steps
}

// runToolOutcomes 按顺序列出会话里每次工具调用的名字和是否失败；失败的带模型看到的错误文字，成功的不带结果。还没有结果的调用算没失败。
func runToolOutcomes(history []ai.Message, mask func(string) string) []AIRunToolOutcome {
	results := map[string]ai.Message{}
	for _, message := range history {
		if message.Role == ai.RoleTool {
			results[message.ToolCallID] = message
		}
	}
	outcomes := []AIRunToolOutcome{}
	for _, message := range history {
		if message.Role != ai.RoleAssistant {
			continue
		}
		for _, call := range message.ToolCalls {
			outcome := AIRunToolOutcome{ToolCallID: call.ID, Name: call.Name}
			if result, ok := results[call.ID]; ok && result.Failed {
				outcome.Failed, outcome.Error = true, mask(result.Content)
			}
			outcomes = append(outcomes, outcome)
		}
	}
	return outcomes
}

// runVerify 从会话消息里数出收尾核对打回过几次，并取最近一次的原因：打回消息是 user 消息，原因夹在固定的开头和结尾之间。
func runVerify(history []ai.Message, mask func(string) string) AIRunVerify {
	var verify AIRunVerify
	for _, message := range history {
		if message.Role != ai.RoleUser || !strings.HasPrefix(message.Content, verifyRejectPrefix) {
			continue
		}
		verify.Rejects++
		verify.LastReason = mask(strings.TrimSuffix(strings.TrimPrefix(message.Content, verifyRejectPrefix), verifyRejectTail))
	}
	return verify
}

func getAIRunToolResult(ctx context.Context, env ops.Env, in *GetAIRunToolResultInput) (*AIRunToolResult, error) {
	row, _, err := runSession(ctx, env, in.Scope, in.RunID)
	if err != nil {
		return nil, err
	}
	content, err := env.Q.GetAIRunToolResult(ctx, dbgen.GetAIRunToolResultParams{StoreID: env.Caller.StoreID, SessionID: &row.ID, ToolCallID: in.ToolCallID})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ops.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &AIRunToolResult{ToolCallID: in.ToolCallID, Content: phoneMasker(env)(content)}, nil
}

// endSummaryDays 是结束原因日统计看最近几个营业日。
const endSummaryDays = 7

// AIRunEndSummaryInput 选一个收件箱。
type AIRunEndSummaryInput struct {
	Scope string `json:"scope" enum:"store,me" doc:"store 是门店收件箱的运行（老板）；me 是本人收件箱的运行"`
}

// AIRunEndDay 是一个营业日里各结束原因的运行个数；没有的原因不列。
type AIRunEndDay struct {
	Day     string           `json:"day" doc:"营业日，YYYY-MM-DD"`
	Reasons map[string]int64 `json:"reasons" doc:"结束原因 → 运行个数；按运行最后更新时间归日"`
}

// AIRunEndSummary 是最近 7 个营业日（含今天）每天的结束原因个数，最早的在前。
type AIRunEndSummary struct {
	Days []AIRunEndDay `json:"days"`
}

// aiRunEndSummary 按营业日统计运行的结束原因。
func aiRunEndSummary(ctx context.Context, env ops.Env, in *AIRunEndSummaryInput) (*AIRunEndSummary, error) {
	inboxID, ok, err := memoryInbox(ctx, env, in.Scope, false)
	if err != nil {
		return nil, err
	}
	storeID := env.Caller.StoreID
	today, err := settings.BusinessDate(ctx, env.Q, storeID, env.Now)
	if err != nil {
		return nil, err
	}
	// 第 0 项是 7 天前一天，只为取它的结束时刻作第一天的起点。
	bounds := make([]time.Time, endSummaryDays+1)
	for i := range bounds {
		bounds[i] = today.AddDate(0, 0, i-endSummaryDays)
	}
	deadlines, err := settings.BusinessDayDeadlines(ctx, env.Q, storeID, bounds)
	if err != nil {
		return nil, err
	}
	out := &AIRunEndSummary{Days: make([]AIRunEndDay, endSummaryDays)}
	days := make([]pgtype.Date, endSummaryDays)
	starts := make([]pgtype.Timestamptz, endSummaryDays)
	ends := make([]pgtype.Timestamptz, endSummaryDays)
	index := map[string]int{}
	for i := range endSummaryDays {
		day := bounds[i+1]
		days[i] = pgtype.Date{Time: day, Valid: true}
		starts[i] = pgtype.Timestamptz{Time: deadlines[i], Valid: true}
		ends[i] = pgtype.Timestamptz{Time: deadlines[i+1], Valid: true}
		out.Days[i] = AIRunEndDay{Day: day.Format(settings.DateLayout), Reasons: map[string]int64{}}
		index[out.Days[i].Day] = i
	}
	if !ok {
		return out, nil
	}
	rows, err := env.Q.CountAIRunEndReasonsByDay(ctx, dbgen.CountAIRunEndReasonsByDayParams{StoreID: storeID, InboxID: inboxID, Days: days, Starts: starts, Ends: ends})
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		if i, found := index[row.Day.Time.Format(settings.DateLayout)]; found {
			out.Days[i].Reasons[row.EndReason] = row.Runs
		}
	}
	return out, nil
}
