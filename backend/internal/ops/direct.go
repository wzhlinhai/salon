package ops

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"reflect"
	"sort"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
)

// lowRiskEntry 是低风险声明去掉参数类型之后的样子。
type lowRiskEntry struct {
	inverse  string
	describe func(ctx context.Context, env Env, args []byte) (string, error)
	capture  func(ctx context.Context, env Env, args []byte) (json.RawMessage, error)
	undo     func(args []byte, out any, before json.RawMessage) (json.RawMessage, error)
	// state 和 lapsed 的 out 是执行结果的 JSON（记录里存的那份）；lapsed 可为空。
	state  func(ctx context.Context, env Env, args []byte, out []byte, before json.RawMessage) (json.RawMessage, error)
	lapsed func(ctx context.Context, env Env, args []byte, out []byte, before, after json.RawMessage) (bool, error)
}

func (l *lowRiskEntry) inverseName() string {
	if l == nil {
		return ""
	}
	return l.inverse
}

func newLowRiskEntry[I, O any](name string, lr *LowRisk[I, O]) *lowRiskEntry {
	l := &lowRiskEntry{
		inverse: lr.Inverse,
		describe: func(ctx context.Context, env Env, args []byte) (string, error) {
			in, err := decodeArgs[I](name, args)
			if err != nil {
				return "", err
			}
			return lr.Describe(ctx, env, in)
		},
		undo: func(args []byte, out any, before json.RawMessage) (json.RawMessage, error) {
			in, err := decodeArgs[I](name, args)
			if err != nil {
				return nil, err
			}
			typed, _ := out.(*O)
			params, err := lr.Undo(in, typed, before)
			if err != nil {
				return nil, err
			}
			return json.Marshal(params)
		},
	}
	l.state = func(ctx context.Context, env Env, args []byte, out []byte, before json.RawMessage) (json.RawMessage, error) {
		in, err := decodeArgs[I](name, args)
		if err != nil {
			return nil, err
		}
		var typed O
		if len(out) > 0 {
			if err := json.Unmarshal(out, &typed); err != nil {
				return nil, err
			}
		}
		state, err := lr.State(ctx, env, in, &typed, before)
		if err != nil {
			return nil, err
		}
		return json.Marshal(state)
	}
	if lr.Lapsed != nil {
		l.lapsed = func(ctx context.Context, env Env, args []byte, out []byte, before, after json.RawMessage) (bool, error) {
			in, err := decodeArgs[I](name, args)
			if err != nil {
				return false, err
			}
			var typed O
			if len(out) > 0 {
				if err := json.Unmarshal(out, &typed); err != nil {
					return false, err
				}
			}
			return lr.Lapsed(ctx, env, in, &typed, before, after)
		}
	}
	if lr.Capture != nil {
		l.capture = func(ctx context.Context, env Env, args []byte) (json.RawMessage, error) {
			in, err := decodeArgs[I](name, args)
			if err != nil {
				return nil, err
			}
			return lr.Capture(ctx, env, in)
		}
	}
	return l
}

// validateLowRisk 检查低风险标记：只能在 AIDraft 的写操作上，不能同时是高风险，也不能是草稿组；反向操作、说明和还原办法都要有。
func validateLowRisk(name string, kind Kind, ai AIMode, highRisk, complete bool) error {
	switch {
	case ai != AIDraft || kind != Write:
		return errors.New("low risk is only allowed on AIDraft write operations (ADR-0014)")
	case highRisk:
		return errors.New("a high-risk operation cannot also be low risk (ADR-0014)")
	case name == ComposeDraft:
		return errors.New("compose_draft cannot be low risk")
	case !complete:
		return errors.New("low risk needs Inverse, Describe and Undo (ADR-0014)")
	}
	return nil
}

// LowRiskInfo 是一个低风险操作和它的反向操作。
type LowRiskInfo struct {
	Name    string
	Inverse string
}

// LowRiskOperations 返回全部低风险操作，按名字排序。
func (r *Registry) LowRiskOperations() []LowRiskInfo {
	var out []LowRiskInfo
	for _, e := range r.ops {
		if e.lowRisk != nil {
			out = append(out, LowRiskInfo{Name: e.name, Inverse: e.lowRisk.inverse})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// IsLowRisk 报告 name 是不是低风险操作。
func (r *Registry) IsLowRisk(name string) bool {
	e, ok := r.ops[name]
	return ok && e.lowRisk != nil
}

// DirectPrepared 是一次直接执行前的检查结果。
type DirectPrepared struct {
	// Args 是去掉 summary、utterance 之后的操作参数。
	Args json.RawMessage
	// Summary 是执行前的一句中文说明，要改的对象用名字。
	Summary string
}

// PrepareDirect 检查一次低风险操作能不能直接执行：操作是低风险、调用者有权限、参数合规，并在只读事务里算出一句说明。
// 不是低风险操作返回 ErrUnknownOperation。权限、参数、业务规则的错误原样返回，由调用方当工具错误交给模型。
func (r *Registry) PrepareDirect(ctx context.Context, caller Caller, name string, args json.RawMessage) (DirectPrepared, error) {
	e, rest, err := r.normalizeDirectArgs(caller, name, args)
	if err != nil {
		return DirectPrepared{}, err
	}
	var summary string
	err = db.InTenantReadOnly(ctx, r.pool, caller.TenantID, func(q *dbgen.Queries) error {
		var err error
		summary, err = e.lowRisk.describe(ctx, Env{Now: r.now(), Caller: caller, Grant: caller.Grant(e.permission), Q: q}, rest)
		return err
	})
	if err != nil {
		return DirectPrepared{}, err
	}
	return DirectPrepared{Args: rest, Summary: summary}, nil
}

// DirectArgs 只做直接执行的权限与参数校验并返回规范化后的参数（去掉 summary/utterance），不读业务状态、不生成目标说明（#727）：
// 重放同一运行已经执行过的操作时，业务状态已改变（例如小王已经在休息），不能再用 PrepareDirect 去描述/校验业务状态；
// 先用规范化参数查已有记录，命中就直接返回，未命中再走 PrepareDirect 原流程。
func (r *Registry) DirectArgs(caller Caller, name string, args json.RawMessage) (json.RawMessage, error) {
	_, rest, err := r.normalizeDirectArgs(caller, name, args)
	return rest, err
}

// normalizeDirectArgs 检查直接执行的操作、权限和参数，返回登记项与规范化参数。
func (r *Registry) normalizeDirectArgs(caller Caller, name string, args json.RawMessage) (*entry, json.RawMessage, error) {
	e, ok := r.ops[name]
	if !ok || e.lowRisk == nil {
		return nil, nil, ErrUnknownOperation
	}
	caller.Channel = ChannelAI
	if err := checkOperationPermission(caller, e); err != nil {
		return nil, nil, err
	}
	// 草稿要求的查看权限也要有：员工没有它就看不到自己这一步改了什么，不直接办，退回起草由起草那条路报。
	for _, p := range e.draftViewRequires {
		if err := checkPermission(caller, p); err != nil {
			return nil, nil, err
		}
	}
	if len(args) == 0 {
		args = json.RawMessage("{}")
	}
	rest, _, _, err := splitDraftFields(args, e.summary)
	if err != nil {
		return nil, nil, err
	}
	if err := r.validateArgs(e, rest); err != nil {
		return nil, nil, err
	}
	return e, rest, nil
}

// DirectRun 是一次直接执行的全部记录内容，在执行的同一个事务里交给 ExecuteDirect 的 record。
type DirectRun struct {
	Operation string
	Input     json.RawMessage
	// Output 是操作返回的结果（给模型看的那份，手机号已按 AI 通道打码）。
	Output  json.RawMessage
	Summary string
	// Before 是 Capture 存下的原值，没有时为空。
	Before json.RawMessage
	// After 是执行完马上读出的状态指纹（LowRisk.State），撤回前拿它核对。
	After         json.RawMessage
	Inverse       string
	InverseParams json.RawMessage
}

// ExecuteDirect 在调用者本人的权限下，用一个租户事务执行低风险操作：先读原值，再执行，算出撤回参数，
// 最后调 record 写记录（同一事务，record 出错整个回滚）；提交后返回结果 JSON。
// 这次撤不回（Capture 返回 NotRevertible）时什么都不做，错误满足 errors.Is(err, ErrNotRevertible)。
func (r *Registry) ExecuteDirect(ctx context.Context, caller Caller, name string, args json.RawMessage, record func(context.Context, Env, DirectRun) error) (json.RawMessage, error) {
	e, ok := r.ops[name]
	if !ok || e.lowRisk == nil {
		return nil, ErrUnknownOperation
	}
	caller.Channel = ChannelAI
	var result json.RawMessage
	_, err := r.invoke(ctx, caller, e, func(ctx context.Context, env Env) (any, error) {
		summary, err := e.lowRisk.describe(ctx, env, args)
		if err != nil {
			return nil, err
		}
		var before json.RawMessage
		if e.lowRisk.capture != nil {
			if before, err = e.lowRisk.capture(ctx, env, args); err != nil {
				return nil, err
			}
		}
		out, err := e.call(ctx, env, args)
		if err != nil {
			return nil, err
		}
		undo, err := e.lowRisk.undo(args, out, before)
		if err != nil {
			// 算不出撤回办法就不能直接办：整个事务回滚，改为起草。
			slog.Warn("low-risk undo parameters unavailable", "operation", name, "err", err)
			return nil, NotRevertible("算不出撤回的办法")
		}
		if result, err = json.Marshal(out); err != nil {
			return nil, err
		}
		after, err := e.lowRisk.state(ctx, env, args, result, before)
		if err != nil {
			return nil, err
		}
		run := DirectRun{Operation: name, Input: args, Output: result, Summary: summary, Before: before, After: after, Inverse: e.lowRisk.inverse, InverseParams: undo}
		return nil, record(ctx, env, run)
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// RunInverse 在 env 的事务里用 env.Caller 自己的权限执行反向操作，参数不再按 schema 校验（是执行时存下的）。
// 用于撤回：权限不够返回 ErrForbidden，业务规则不符返回规则错误。
func (r *Registry) RunInverse(ctx context.Context, env Env, name string, params json.RawMessage) error {
	e, ok := r.ops[name]
	if !ok || e.kind != Write {
		return ErrUnknownOperation
	}
	if err := checkOperationPermission(env.Caller, e); err != nil {
		return err
	}
	env.Grant = env.Caller.Grant(e.permission)
	_, err := e.call(ctx, env, params)
	return err
}

// InversePermission 返回反向操作需要的主权限，供撤回时判断谁能撤。
func (r *Registry) InversePermission(name string) (Permission, bool) {
	e, ok := r.ops[name]
	if !ok {
		return "", false
	}
	return e.permission, true
}

// UndoCheck 是撤回前对「对象现在的状态」的核对结果。
type UndoCheck int

const (
	// UndoUnchanged：状态和执行完时一致，可以调反向操作撤回。
	UndoUnchanged UndoCheck = iota
	// UndoChanged：执行之后又被改过，撤回会盖掉别人的改动，必须拒绝。
	UndoChanged
	// UndoLapsed：执行的效果已经自己失效（例如休息到点），不用再调反向操作，按撤回成功处理。
	UndoLapsed
)

// CheckUndo 在 env 的事务里核对一条直接执行记录的对象有没有被改过：先问 Lapsed，再把现在的状态指纹和执行完存下的 after 比。
// operation、input、output、before、after 都是记录里存下的值。
func (r *Registry) CheckUndo(ctx context.Context, env Env, operation string, input, output, before, after json.RawMessage) (UndoCheck, error) {
	e, ok := r.ops[operation]
	if !ok || e.lowRisk == nil {
		return UndoChanged, ErrUnknownOperation
	}
	if e.lowRisk.lapsed != nil {
		lapsed, err := e.lowRisk.lapsed(ctx, env, input, output, before, after)
		if err != nil {
			return UndoChanged, err
		}
		if lapsed {
			return UndoLapsed, nil
		}
	}
	now, err := e.lowRisk.state(ctx, env, input, output, before)
	if err != nil {
		return UndoChanged, err
	}
	if !sameJSON(now, after) {
		return UndoChanged, nil
	}
	return UndoUnchanged, nil
}

// sameJSON 按 JSON 值比较，不看键的顺序和空白。
func sameJSON(a, b json.RawMessage) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	return reflect.DeepEqual(x, y)
}

// Now 是注册表的时钟（与写操作的 env.Now 同一来源），给不在写事务里的调用方取当前时刻。
func (r *Registry) Now() time.Time { return r.now() }

// ReadTenant 在调用者租户的只读事务里执行 fn（#727：直接执行重放时用已有记录算视图，不写任何数据）。
func (r *Registry) ReadTenant(ctx context.Context, tenantID uuid.UUID, fn func(*dbgen.Queries) error) error {
	return db.InTenantReadOnly(ctx, r.pool, tenantID, fn)
}
