// Package aidirect 是 AI 直接执行低风险操作（ADR-0014）：员工在自己的对话里让 AI 改数据，
// 名单里的操作经分类器核对授权原话后直接办，办完留一条记录并能撤回；其他情况一律起草。
//
// 它只管直接执行的这一步：操作名单、反向操作和原值由操作注册表里的 LowRisk 声明提供，
// 分类器由调用方（storeai）注入，所以本包不依赖 ai 和 storeai。
package aidirect

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wzhlinhai/salon/backend/internal/audit"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// 审计日志里的两个动作名。
const (
	AuditExecute = "ai_direct_execute"
	AuditUndo    = "ai_direct_undo"
)

type chatDirectKey struct{}

// WithChatDirect 在员工对话里标记当前调用允许填槽位工具交由直接执行器处理低风险目标操作；
// 门店后台运行（storeai）和 HTTP 卡片提交不设置该标记，确保绝不绕过草稿路径直接执行。
func WithChatDirect(ctx context.Context) context.Context {
	return context.WithValue(ctx, chatDirectKey{}, true)
}

// IsChatDirect 报告当前上下文是否处于允许低风险填槽位直办的员工对话中。
func IsChatDirect(ctx context.Context) bool {
	v, _ := ctx.Value(chatDirectKey{}).(bool)
	return v
}

// ActionView 是对话里给人看的一次直接执行：员工据此看到「已改：…」和撤回按钮。
type ActionView struct {
	ID        uuid.UUID `json:"id"`
	Operation string    `json:"operation" doc:"被直接执行的操作名，例如 rest_staff"`
	Summary   string    `json:"summary" doc:"一句话说明改了什么，例如「已改：小王休息 20 分钟（剪发牌）」；不含手机号"`
	Undoable  bool      `json:"undoable" doc:"现在能不能撤回：没撤回过、还在当天营业日内、本人有反向操作的权限"`
	Undone    bool      `json:"undone"`
	// UndoDeadline 是撤回的截止时刻：执行当天营业日结束的时刻，过了不能再撤回。
	UndoDeadline time.Time `json:"undo_deadline"`
	Changes      []string  `json:"changes" enum:"orders,appointments,customers,cards,rotation,attendance,payroll,closing,catalog,staff,settings" doc:"这次执行（和撤回）改动的数据域（工单 #616）：前端第一次看到这条记录、或撤回成功后，让订阅这些数据域的页面重新取数"`
}

// Verdict 是分类器对一次直接执行的判断。
type Verdict struct {
	Allowed bool `json:"allowed"`
	// Reason 在没放行时是给模型和员工看的原因；放行时可以为空。
	Reason string `json:"reason,omitempty"`
	// Quote 是放行时分类器引用的员工原话。
	Quote string `json:"quote,omitempty"`
	// Source 是判断来自模型（model）还是代码规则（rule）。
	Source string `json:"source,omitempty"`
}

// ClassifyRequest 是交给分类器的一次直接执行请求。
type ClassifyRequest struct {
	Operation string
	Arguments json.RawMessage
	// Target 是执行前一句中文说明（用名字，不含手机号），分类器据它核对对象和员工原话是否一致。
	Target string
	// StaffWords 是员工本轮自己说的话，每句一条。
	StaffWords []string
}

// Classifier 判断一次直接执行有没有得到员工本轮原话的授权。出错时调用方按没放行处理。
type Classifier func(ctx context.Context, req ClassifyRequest) (Verdict, error)

// Call 是模型的一次工具调用。
type Call struct {
	Name       string
	Arguments  json.RawMessage
	StaffWords []string
}

// Result 是一次尝试的结果：Executed 为 true 时数据已经改了，Result 是给模型的结果，Action 是给人看的；
// 为 false 时没有改任何数据，调用方照常起草，Note 是要告诉模型的原因（可为空，例如参数本身就不对时让起草去报错）。
type Result struct {
	Executed bool
	Result   json.RawMessage
	Action   *ActionView
	Note     string
}

// Executor 是一个员工对话里的直接执行入口。线上和评测都用同一个构造，只换分类器和事务。
type Executor struct {
	Registry *ops.Registry
	Rules    settings.Rules
	Classify Classifier
	// ConversationID 和 RunID 把记录挂到对话和这一轮运行；RunID 为 nil（评测）时存库后不能按轮挂到回答上。
	ConversationID uuid.UUID
	RunID          *uuid.UUID
	// Now 是当前时刻（按业务日算重放记录的撤回是否仍可点）；nil 时用注册表的时钟。
	Now func() time.Time
	// Publish 在执行提交之后把这一步推给对话的流；可以为 nil。
	Publish func(ActionView)
}

// Handles 报告 name 是不是名单里的低风险操作。
func (e *Executor) Handles(name string) bool { return e.Registry.IsLowRisk(name) }

// Execute 尝试直接执行一次工具调用。只有员工自己的对话才该调它：门店 AI 的运行和员工后台运行不构造 Executor，一律起草。
// 返回的 error 是执行本身失败（规则不符等），由调用方当工具错误交给模型；不能直接办的情况用 Result.Executed=false 表达。
func (e *Executor) Execute(ctx context.Context, caller ops.Caller, call Call) (Result, error) {
	if !e.Rules.AIDirect(call.Name) {
		return Result{Note: "店里把这项操作设成了需要人确认，已改为起草"}, nil
	}
	if e.Classify == nil || len(call.StaffWords) == 0 {
		return Result{Note: "没有员工本轮的话可以当作授权，已改为起草"}, nil
	}
	// #727 幂等：同一轮运行（RunID）已经成功直接执行过同一操作、同样参数，重放（崩溃/丢租约后重新认领）直接返回已有结果，
	// 不再执行业务写入；分类器也不必再问一次（结果早已确定）。先用只做权限/参数规范化、不读业务状态的 DirectArgs 查已有记录——
	// 因为执行后业务状态可能已变（如小王已经在休息），不能让 PrepareDirect 的 describe/业务校验把重放挡掉。
	runID := e.RunID
	if runID == nil {
		if fromCtx := RunIDFromContext(ctx); fromCtx != uuid.Nil {
			runID = &fromCtx
		}
	}
	if runID != nil {
		normalized, err := e.Registry.DirectArgs(caller, call.Name, call.Arguments)
		if err != nil {
			// 与 PrepareDirect 失败同一处理：权限/参数问题让起草那条路去报。
			return Result{}, nil
		}
		existing, cachedResult, found, err := e.findExecuted(ctx, caller, *runID, call.Name, normalized)
		if err != nil {
			return Result{}, err
		}
		if found {
			return Result{Executed: true, Result: cachedResult, Action: existing}, nil
		}
	}
	prepared, err := e.Registry.PrepareDirect(ctx, caller, call.Name, call.Arguments)
	if err != nil {
		// 权限、参数、规则的问题让起草那条路去报：错误文字和以前完全一样。
		return Result{}, nil
	}
	verdict, err := e.Classify(ctx, ClassifyRequest{Operation: call.Name, Arguments: prepared.Args, Target: prepared.Summary, StaffWords: call.StaffWords})
	if err != nil {
		slog.Warn("direct execution classifier failed", "operation", call.Name, "err", err)
		return Result{Note: "分类器暂时不可用，已改为起草"}, nil
	}
	if !verdict.Allowed {
		reason := verdict.Reason
		if reason == "" {
			reason = "分类器没有放行"
		}
		return Result{Note: "不能直接办，已改为起草：" + reason}, nil
	}
	verdictJSON, err := json.Marshal(verdict)
	if err != nil {
		return Result{}, err
	}
	var action *ActionView
	out, err := e.Registry.ExecuteDirect(ctx, caller, call.Name, prepared.Args, func(ctx context.Context, env ops.Env, run ops.DirectRun) error {
		view, err := e.record(ctx, env, run, verdictJSON)
		action = view
		return err
	})
	if errors.Is(err, ops.ErrNotRevertible) {
		return Result{Note: "这次的数据撤回不了，不能直接办，已改为起草：" + err.Error()}, nil
	}
	if err != nil {
		// 并发的重放（同一运行）已经先写入了记录：唯一索引挡住第二次业务写入（整个事务回滚），这里读回先写的那条结果。
		if runID != nil && isUniqueViolation(err) {
			if normalized, nerr := e.Registry.DirectArgs(caller, call.Name, call.Arguments); nerr == nil {
				if existing, cachedResult, found, lookupErr := e.findExecuted(ctx, caller, *runID, call.Name, normalized); lookupErr == nil && found {
					return Result{Executed: true, Result: cachedResult, Action: existing}, nil
				}
			}
		}
		return Result{}, err
	}
	if e.Publish != nil {
		e.Publish(*action)
	}
	body, err := json.Marshal(struct {
		Executed bool            `json:"executed"`
		Note     string          `json:"note"`
		ActionID uuid.UUID       `json:"action_id"`
		Summary  string          `json:"summary"`
		Result   json.RawMessage `json:"result"`
	}{true, "这一步已经直接办好了，不是草稿。请告诉员工改了什么，并说明他可以在当天营业日内撤回。", action.ID, action.Summary, out})
	if err != nil {
		return Result{}, err
	}
	return Result{Executed: true, Result: body, Action: action}, nil
}

// record 在执行的同一个事务里写记录和审计日志，并算出给人看的视图。
func (e *Executor) record(ctx context.Context, env ops.Env, run ops.DirectRun, verdict json.RawMessage) (*ActionView, error) {
	day, err := settings.BusinessDate(ctx, env.Q, env.Caller.StoreID, env.Now)
	if err != nil {
		return nil, err
	}
	conversationID := e.ConversationID
	params := dbgen.InsertAIDirectActionParams{
		TenantID: env.Caller.TenantID, StoreID: env.Caller.StoreID, StaffID: env.Caller.StaffID,
		Operation: run.Operation, Input: run.Input, Output: run.Output, Before: nullable(run.Before), After: nullable(run.After),
		InverseOperation: run.Inverse, InverseParams: run.InverseParams, Summary: run.Summary,
		RunID: e.RunID, Verdict: verdict, BusinessDay: pgtype.Date{Time: day, Valid: true}, ExecutedAt: pgtype.Timestamptz{Time: env.Now, Valid: true},
	}
	if conversationID != uuid.Nil {
		params.ConversationID = &conversationID
	}
	row, err := env.Q.InsertAIDirectAction(ctx, params)
	if err != nil {
		return nil, err
	}
	after := map[string]any{"operation": run.Operation, "summary": run.Summary, "conversation_id": params.ConversationID}
	if err := audit.Record(ctx, env, AuditExecute, audit.AIDirectActionTarget(row.ID), nil, after); err != nil {
		return nil, err
	}
	end, err := settings.BusinessDayDeadline(ctx, env.Q, env.Caller.StoreID, day)
	if err != nil {
		return nil, err
	}
	view := newView(row, day, end, e.inverseAllowed(env.Caller, row.InverseOperation))
	return &view, nil
}

// isUniqueViolation 报告错误是 PostgreSQL 唯一约束冲突（23505）。#727 并发的同（运行,操作,参数）直接执行：唯一索引挡第二次写入。
func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

// findExecuted 查同一运行编号、同一操作、同样参数的直接执行记录（#727 重放幂等）；找到时连同样的工具结果 JSON 和视图一起返回。
// 只读事务，不执行任何业务写入，也不调分类器或发布流。
func (e *Executor) findExecuted(ctx context.Context, caller ops.Caller, runID uuid.UUID, name string, args json.RawMessage) (*ActionView, json.RawMessage, bool, error) {
	now := e.Registry.Now()
	if e.Now != nil {
		now = e.Now()
	}
	var row dbgen.AiDirectAction
	var today, deadline time.Time
	err := e.Registry.ReadTenant(ctx, caller.TenantID, func(q *dbgen.Queries) error {
		found, err := q.GetAIDirectActionByRun(ctx, dbgen.GetAIDirectActionByRunParams{StoreID: caller.StoreID, RunID: &runID, Operation: name, Column4: args})
		if err != nil {
			return err
		}
		row = found
		today, err = settings.BusinessDate(ctx, q, caller.StoreID, now)
		if err != nil {
			return err
		}
		deadline, err = settings.BusinessDayDeadline(ctx, q, caller.StoreID, row.BusinessDay.Time)
		return err
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil, false, nil
		}
		return nil, nil, false, err
	}
	view := newView(row, today, deadline, e.inverseAllowed(caller, row.InverseOperation))
	// row.Output 是执行结果 JSON（json.Marshal 已存进 jsonb）；json.RawMessage 嵌进外层会用原始 JSON，输出必须是合法 JSON 文本。
	output := json.RawMessage(row.Output)
	if !json.Valid(output) {
		return nil, nil, false, errors.New("ai direct replay: stored output is not valid JSON")
	}
	result, err := json.Marshal(struct {
		Executed bool            `json:"executed"`
		Note     string          `json:"note"`
		ActionID uuid.UUID       `json:"action_id"`
		Summary  string          `json:"summary"`
		Result   json.RawMessage `json:"result"`
	}{true, "这一步已经直接办好了，不是草稿。请告诉员工改了什么，并说明他可以在当天营业日内撤回。", row.ID, "已改：" + strings.TrimPrefix(row.Summary, "已改："), output})
	if err != nil {
		return nil, nil, false, err
	}
	return &view, result, true, nil
}

func (e *Executor) inverseAllowed(c ops.Caller, inverse string) bool {
	return InverseAllowed(e.Registry, c, inverse)
}

// InverseAllowed 报告 c 有没有反向操作要求的权限：撤回用撤回人自己的权限去调反向操作，没有就撤不了。
func InverseAllowed(r *ops.Registry, c ops.Caller, inverse string) bool {
	p, ok := r.InversePermission(inverse)
	return ok && c.Has(p)
}

func nullable(b json.RawMessage) []byte {
	if len(b) == 0 {
		return nil
	}
	return b
}

// newView 里的 deadline 是这条记录所在营业日结束的时刻，和营业日换算用同一份设置历史（settings.BusinessDayDeadline）。
func newView(row dbgen.AiDirectAction, today, deadline time.Time, allowed bool) ActionView {
	day := row.BusinessDay.Time
	undone := row.UndoneAt.Valid
	return ActionView{
		ID: row.ID, Operation: row.Operation, Summary: "已改：" + strings.TrimPrefix(row.Summary, "已改："),
		Undoable: !undone && day.Equal(today) && allowed, Undone: undone, UndoDeadline: deadline,
		Changes: ops.ChangesOf(row.Operation),
	}
}

// Views 把一批记录换成给 caller 看的视图；now 用来判断还在不在当天营业日内。
func Views(ctx context.Context, q *dbgen.Queries, r *ops.Registry, caller ops.Caller, now time.Time, rows []dbgen.AiDirectAction) ([]ActionView, error) {
	if len(rows) == 0 {
		return []ActionView{}, nil
	}
	today, err := settings.BusinessDate(ctx, q, caller.StoreID, now)
	if err != nil {
		return nil, err
	}
	days := make([]time.Time, len(rows))
	for i, row := range rows {
		days[i] = row.BusinessDay.Time
	}
	deadlines, err := settings.BusinessDayDeadlines(ctx, q, caller.StoreID, days)
	if err != nil {
		return nil, err
	}
	out := make([]ActionView, len(rows))
	for i, row := range rows {
		out[i] = newView(row, today, deadlines[i], InverseAllowed(r, caller, row.InverseOperation))
	}
	return out, nil
}

// AttachToMessage 把本轮（runID）直接执行的记录挂到存库的回答上，回答存库的同一个事务里调。
func AttachToMessage(ctx context.Context, q *dbgen.Queries, storeID, conversationID, runID, messageID uuid.UUID) error {
	_, err := q.AttachAIDirectActions(ctx, dbgen.AttachAIDirectActionsParams{StoreID: storeID, ConversationID: &conversationID, RunID: &runID, MessageID: &messageID})
	return err
}
