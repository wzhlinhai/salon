package ops

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
)

// SetDraftCreator 接入草稿存储，避免操作层依赖业务包。
func (r *Registry) SetDraftCreator(create func(context.Context, Env, string, json.RawMessage, string, string) (any, error)) {
	r.draftCreator = create
}

// SetDraftEditor 接入草稿修改前检查，避免操作层依赖业务包。
func (r *Registry) SetDraftEditor(check func(context.Context, Env, uuid.UUID) error) {
	r.draftEditor = check
}

// SetDraftResolved 接入草稿有了结果后的通知，避免草稿层依赖业务包。
// 它在确认、拒绝或标过期的同一个事务里被调用，参数是草稿编号、结果（confirmed、rejected 或 expired）和拒绝原因（其余结果为空）。
func (r *Registry) SetDraftResolved(notify func(ctx context.Context, env Env, id uuid.UUID, outcome, reason string) error) {
	r.draftResolved = notify
}

// DraftResolved 在草稿被确认、拒绝或标过期的同一个事务里通知已接入的处理者；没有接入时什么都不做。
func (r *Registry) DraftResolved(ctx context.Context, env Env, id uuid.UUID, outcome, reason string) error {
	if r.draftResolved == nil {
		return nil
	}
	return r.draftResolved(ctx, env, id, outcome, reason)
}

// CheckDraftEdit 在调用者租户的写事务里按修改草稿的锁、可见性和状态规则检查草稿；错误与修改接口一致。
func (r *Registry) CheckDraftEdit(ctx context.Context, caller Caller, now time.Time, id uuid.UUID) error {
	if r.draftEditor == nil {
		return ErrDraftRequired
	}
	var committed error
	err := db.InTenant(ctx, r.pool, caller.TenantID, func(q *dbgen.Queries) error {
		err := r.draftEditor(ctx, Env{Now: now, Caller: caller, Q: q}, id)
		var rule *RuleError
		if errors.As(err, &rule) && rule.commit {
			committed = err
			return nil
		}
		return err
	})
	if err != nil {
		return err
	}
	return committed
}

// CheckPreviewPermission 查调用者现在还有没有预览这个操作的权限；没有就返回预览用的权限提示。
func (r *Registry) CheckPreviewPermission(caller Caller, operation string) error {
	e, ok := r.ops[operation]
	if !ok {
		return ErrUnknownOperation
	}
	if err := checkOperationPermission(caller, e); err != nil {
		return Rule("已无该操作权限，无法预览")
	}
	return nil
}

// PreviewDraft 在现有只读事务或新的只读事务中生成草稿预览；没有预览时返回 nil。
func (r *Registry) PreviewDraft(ctx context.Context, env Env, operation string, params json.RawMessage) (json.RawMessage, error) {
	e, ok := r.ops[operation]
	if !ok {
		return nil, ErrUnknownOperation
	}
	if e.preview == nil {
		return nil, nil
	}
	if err := r.CheckPreviewPermission(env.Caller, operation); err != nil {
		return nil, err
	}
	run := func(env Env) (json.RawMessage, error) {
		env.Grant = env.Caller.Grant(e.permission)
		out, err := e.preview(ctx, env, params)
		if err != nil {
			return nil, err
		}
		raw, err := json.Marshal(out)
		if err != nil {
			return nil, err
		}
		return raw, nil
	}
	if env.Q != nil {
		return run(env)
	}
	env.Now = r.now()
	var out json.RawMessage
	err := db.InTenantReadOnly(ctx, r.pool, env.Caller.TenantID, func(q *dbgen.Queries) error {
		env.Q = q
		var err error
		out, err = run(env)
		return err
	})
	return out, err
}

// HighRisk 报告目标操作是不是高风险（改变应收实收、卡余额次数、欠款、业绩提成）；不是可起草操作时为 false。
func (r *Registry) HighRisk(name string) bool {
	e, ok := r.ops[name]
	return ok && e.ai == AIDraft && e.highRisk
}

// DraftPermission 返回可起草目标操作的主权限。
func (r *Registry) DraftPermission(name string) (Permission, error) {
	e, ok := r.ops[name]
	if !ok || e.ai != AIDraft {
		return "", ErrUnknownOperation
	}
	return e.permission, nil
}

// DraftVisible 报告非发起人能否看到目标操作的草稿：需要该操作的全部权限、主权限和每一项附加权限的数据范围都不是本人，草稿查看权限也不是本人。
func (r *Registry) DraftVisible(c Caller, name string) (bool, error) {
	e, ok := r.ops[name]
	if !ok || e.ai != AIDraft {
		return false, ErrUnknownOperation
	}
	if checkOperationPermission(c, e) != nil {
		return false, nil
	}
	if c.Grant(e.permission).Scope == ScopeSelf {
		return false, nil
	}
	for _, p := range e.alsoRequires {
		if c.Grant(p).Scope == ScopeSelf {
			return false, nil
		}
	}
	for _, p := range e.draftViewRequires {
		if !c.Has(p) {
			return false, nil
		}
		if c.Grant(p).Scope == ScopeSelf {
			return false, nil
		}
	}
	return true, nil
}

// ComposeDraft 是把几步写操作排成一组草稿的操作名。组合草稿在 ai_drafts 里用它当 operation，步骤另存。
const ComposeDraft = "compose_draft"

// CheckDraftOperation 校验目标可起草、调用者有该操作的全部权限，不看参数。
// 只有 AIDraft 操作能进草稿组：有外部副作用、回滚不了的操作（调支付通道、团购核销）按 ADR-0013 不向 AI 开放，所以不会是 AIDraft；
// 以后有 AIDraft 操作要接外部平台，必须先改这里（和 README「草稿组」一节）。
func (r *Registry) CheckDraftOperation(c Caller, name string) error {
	e, ok := r.ops[name]
	if !ok || e.ai != AIDraft {
		return ErrUnknownOperation
	}
	return checkOperationPermission(c, e)
}

// CheckDraft 校验目标可起草、调用者权限及与工具相同的参数 schema。
func (r *Registry) CheckDraft(c Caller, name string, params json.RawMessage) error {
	if err := r.CheckDraftOperation(c, name); err != nil {
		return err
	}
	return r.validateArgs(r.ops[name], params)
}

// trialConnWait 是试跑借第二条连接最多等多久。起草时外层事务已占着一条连接，试跑再借一条；
// 并发的起草把连接池占满时，每个调用都占着一条等第二条，会互相等到整个请求超时，还拖住所有别的请求。
// 所以只等一小会儿，借不到就让这次起草失败并提示稍后再试，外层事务照常回滚、释放连接。
const trialConnWait = 5 * time.Second

// errTrialRollback 让试跑的事务回滚；它只在 RunRolledBack 里产生和消化。
var errTrialRollback = errors.New("trial run rolled back")

// RunCommitted 在一个独立的租户事务里执行 fn 并提交：没有登录人的后台任务（例如草稿到期扫描）用它拿到带 AfterCommit 的 Env，
// 事务提交成功后按登记顺序调用 fn 里登记的回调，回滚时不调用。fn 返回错误时回滚并原样返回。
func (r *Registry) RunCommitted(ctx context.Context, caller Caller, now time.Time, fn func(context.Context, Env) error) error {
	var after []func()
	err := db.InTenant(ctx, r.pool, caller.TenantID, func(q *dbgen.Queries) error {
		after = after[:0]
		return fn(ctx, Env{Now: now, Caller: caller, Q: q, afterCommit: &after})
	})
	if err != nil {
		return err
	}
	for _, f := range after {
		f()
	}
	return nil
}

// RunRolledBack 在一个独立的租户事务里执行 fn，事务一律回滚：fn 写进去的行、序号、事件都不会留下，调用者本人的事务不受影响。
// fn 返回错误时原样返回。事务里登记的 AfterCommit 回调随回滚丢弃，一个都不调用。
func (r *Registry) RunRolledBack(ctx context.Context, caller Caller, now time.Time, fn func(context.Context, Env) error) error {
	var discarded []func()
	err := db.InTenantWithin(ctx, r.pool, trialConnWait, caller.TenantID, func(q *dbgen.Queries) error {
		if err := fn(ctx, Env{Now: now, Caller: caller, Q: q, afterCommit: &discarded}); err != nil {
			return err
		}
		return errTrialRollback
	})
	if errors.Is(err, errTrialRollback) {
		return nil
	}
	if errors.Is(err, db.ErrPoolBusy) {
		return Rule("现在系统忙，草稿组没起成，请稍后再试")
	}
	return err
}

// OperationSummary 是操作注册时的中文说明；没有这个操作返回空串。
func (r *Registry) OperationSummary(name string) string {
	if e, ok := r.ops[name]; ok {
		return e.summary
	}
	return ""
}

// PrepareDraft 复检确认人权限及参数，返回在现有事务内执行原 Handle 的函数。
func (r *Registry) PrepareDraft(c Caller, name string, params json.RawMessage) (func(context.Context, Env) (any, error), error) {
	if err := r.CheckDraft(c, name, params); err != nil {
		return nil, err
	}
	e := r.ops[name]
	return func(ctx context.Context, env Env) (any, error) {
		env.Grant = c.Grant(e.permission)
		return e.call(ctx, env, params)
	}, nil
}

func checkPermission(c Caller, p Permission) error {
	if !c.Has(p) {
		return ErrForbidden
	}
	return nil
}

func checkOperationPermission(c Caller, e *entry) error {
	if err := checkPermission(c, e.permission); err != nil {
		return err
	}
	for _, p := range e.alsoRequires {
		if err := checkPermission(c, p); err != nil {
			return err
		}
	}
	return nil
}

func (r *Registry) allowed(c Caller, e *entry) bool {
	return checkOperationPermission(c, e) == nil
}

// ValidateDraftParams 只校验可起草目标及参数，供已有可见性授权的草稿修改使用。
func (r *Registry) ValidateDraftParams(name string, params json.RawMessage) error {
	if _, err := r.DraftPermission(name); err != nil {
		return err
	}
	return r.validateArgs(r.ops[name], params)
}
