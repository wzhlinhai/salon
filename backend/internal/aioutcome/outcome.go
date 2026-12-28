// Package aioutcome 是 AI 写操作结局模块（#714）：
// 把「员工一句话之后数据到底改没改」收在一处——直接执行、退回起草、点选、缺项、冲突
// 都以有类型的 Outcome 表达；ctx 直办标记、JSON 状态常量、以及两份「失败退回起草」都归到本包。
package aioutcome

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/aidirect"
	"github.com/wzhlinhai/salon/backend/internal/drafts"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/slotfill"
)

// Kind 是 AI 写操作结局的种类。
type Kind string

const (
	// KindExecuted 表示已直接执行，Action 带撤回所需信息，Result 是给模型的结果 JSON。
	KindExecuted Kind = "executed"
	// KindDrafted 表示已创建待确认草稿（高风险只起草、非对话只起草、或直办未放行/失败退回起草）。
	KindDrafted Kind = "drafted"
	// KindDirect 表示填槽位工具已解析出低风险目标操作，交由员工对话的直办执行器决定执行或退回起草。
	KindDirect Kind = "direct"
	// KindChoose 表示需要员工在点选卡片上选择。
	KindChoose Kind = "choose"
	// KindMissing 表示缺少必填信息，Ask 是拼好的问话。
	KindMissing Kind = "missing"
	// KindConflict 表示时段冲突等业务冲突，Detail 说明冲突，Ask 是换时间/换人问话。
	KindConflict Kind = "conflict"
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

// Target 是已解析好的待写目标操作。
type Target struct {
	Operation string
	Params    json.RawMessage
	Summary   string
	Utterance string
}

// DirectExecutor 是直接执行接口，由 *aidirect.Executor 和测试替身实现。
type DirectExecutor interface {
	Handles(name string) bool
	Execute(ctx context.Context, caller ops.Caller, call aidirect.Call) (aidirect.Result, error)
}

// DraftCreator 创建待确认草稿；nil 时使用 Registry.RunCommitted + drafts.Create。
type DraftCreator func(ctx context.Context, caller ops.Caller, now time.Time, target Target) (*drafts.Draft, error)

// FallbackCaller 在非填槽位直办未执行、退回起草时调用原聊天工具；nil 时使用 Registry.CallChatTool。
type FallbackCaller func(ctx context.Context, caller ops.Caller, name string, args json.RawMessage) (json.RawMessage, error)

// Outcome 是一次 AI 写操作的有类型结局。
type Outcome struct {
	Kind    Kind
	Draft   *drafts.Draft
	Action  *aidirect.ActionView
	Target  Target
	Result  json.RawMessage
	Note    string
	Fields  []string
	Ask     string
	Detail  string
	Choices *slotfill.StoredFillCard
	Card    *slotfill.FillCard
}

// Resolver 把「先尝试直接执行，未放行/关闭直办/不可撤回时退回起草」收在一处。
type Resolver struct {
	Registry     *ops.Registry
	Direct       DirectExecutor
	CreateDraft  DraftCreator
	FallbackCall FallbackCaller
}

// ResolveTarget 处理填槽位工具解析出的低风险目标操作：
// Direct 能处理时尝试直办；成功返回 KindExecuted（Result 带 status="direct"），
// 未放行、设置关闭、不可撤回或无 Direct 时退回起草，保留员工原话 Utterance 与原因 Note。
func (r Resolver) ResolveTarget(ctx context.Context, caller ops.Caller, now time.Time, target Target, staffWords []string) (Outcome, error) {
	var fallbackNote string
	if r.Direct != nil && r.Direct.Handles(target.Operation) {
		res, err := r.Direct.Execute(ctx, caller, aidirect.Call{
			Name:       target.Operation,
			Arguments:  target.Params,
			StaffWords: staffWords,
		})
		if err != nil {
			return Outcome{}, err
		}
		if res.Executed {
			return Outcome{
				Kind:   KindExecuted,
				Action: res.Action,
				Result: withStatus(res.Result, string(KindDirect)),
			}, nil
		}
		fallbackNote = res.Note
	}
	d, err := r.createDraft(ctx, caller, now, target)
	if err != nil {
		return Outcome{}, err
	}
	out := Outcome{
		Kind:  KindDrafted,
		Draft: d,
		Note:  fallbackNote,
	}
	raw, err := ModelJSON(out)
	if err != nil {
		return Outcome{}, err
	}
	out.Result = raw
	return out, nil
}

// ResolveDirect 处理非填槽位的低风险写操作：
// Direct 执行成功返回 KindExecuted；未执行时退回起草（CallChatTool），并把原因 Note 附到结果上。
func (r Resolver) ResolveDirect(ctx context.Context, caller ops.Caller, name string, args json.RawMessage, staffWords []string) (Outcome, error) {
	res, err := r.Direct.Execute(ctx, caller, aidirect.Call{
		Name:       name,
		Arguments:  args,
		StaffWords: staffWords,
	})
	if err != nil {
		return Outcome{}, err
	}
	if res.Executed {
		return Outcome{
			Kind:   KindExecuted,
			Action: res.Action,
			Result: res.Result,
		}, nil
	}
	fallback := r.FallbackCall
	if fallback == nil {
		fallback = func(ctx context.Context, caller ops.Caller, name string, args json.RawMessage) (json.RawMessage, error) {
			return r.Registry.CallChatTool(ctx, caller, name, args)
		}
	}
	raw, err := fallback(ctx, caller, name, args)
	if err != nil {
		return Outcome{}, err
	}
	var d *drafts.Draft
	if parsed, ok := ExtractDraft(raw); ok {
		d = &parsed
	}
	return Outcome{
		Kind:   KindDrafted,
		Draft:  d,
		Note:   res.Note,
		Result: withNote(raw, res.Note),
	}, nil
}

func (r Resolver) createDraft(ctx context.Context, caller ops.Caller, now time.Time, target Target) (*drafts.Draft, error) {
	if r.CreateDraft != nil {
		return r.CreateDraft(ctx, caller, now, target)
	}
	var d *drafts.Draft
	err := r.Registry.RunCommitted(ctx, caller, now, func(txCtx context.Context, env ops.Env) error {
		var err error
		d, err = drafts.Create(txCtx, r.Registry, env, target.Operation, target.Params, target.Utterance, target.Summary)
		return err
	})
	return d, err
}

// DecodeFillResult 把填槽位工具的 JSON 结果解析成有类型的 Outcome。
// 点选结果会去掉给模型的结果里的 choices 字段，并在入库卡片和公共卡片上写入 callID。
func DecodeFillResult(raw json.RawMessage, callID string) (Outcome, bool) {
	var top map[string]json.RawMessage
	if json.Unmarshal(raw, &top) != nil || top == nil {
		return Outcome{}, false
	}
	var status string
	if sRaw, ok := top["status"]; ok {
		_ = json.Unmarshal(sRaw, &status)
	}
	switch Kind(status) {
	case KindDirect:
		tRaw, ok := top["direct_target"]
		if !ok {
			return Outcome{}, false
		}
		var target slotfill.DirectTarget
		if json.Unmarshal(tRaw, &target) != nil || target.Operation == "" {
			return Outcome{}, false
		}
		return Outcome{
			Kind: KindDirect,
			Target: Target{
				Operation: target.Operation,
				Params:    target.Params,
				Summary:   target.Summary,
				Utterance: target.Utterance,
			},
		}, true
	case KindDrafted:
		var d drafts.Draft
		if dRaw, ok := top["draft"]; ok {
			_ = json.Unmarshal(dRaw, &d)
		}
		var note string
		if nRaw, ok := top["note"]; ok {
			_ = json.Unmarshal(nRaw, &note)
		}
		var dp *drafts.Draft
		if d.ID != uuid.Nil {
			dp = &d
		}
		return Outcome{Kind: KindDrafted, Draft: dp, Note: note, Result: raw}, true
	case KindChoose:
		cardRaw, hasChoices := top["choices"]
		stripped := raw
		if hasChoices {
			delete(top, "choices")
			if out, err := json.Marshal(top); err == nil {
				stripped = out
			}
		}
		out := Outcome{Kind: KindChoose, Result: stripped}
		var meta struct {
			Fields []string `json:"fields"`
			Note   string   `json:"note"`
		}
		_ = json.Unmarshal(stripped, &meta)
		out.Fields = meta.Fields
		out.Note = meta.Note
		if hasChoices {
			var stored slotfill.StoredFillCard
			if json.Unmarshal(cardRaw, &stored) == nil && stored.Op != "" {
				stored.ToolCallID = callID
				pub := stored.FillCard
				out.Choices = &stored
				out.Card = &pub
			}
		}
		return out, true
	case KindMissing:
		var meta struct {
			Fields []string `json:"fields"`
			Ask    string   `json:"ask"`
		}
		_ = json.Unmarshal(raw, &meta)
		return Outcome{Kind: KindMissing, Fields: meta.Fields, Ask: meta.Ask, Result: raw}, true
	case KindConflict:
		var meta struct {
			Fields []string `json:"fields"`
			Detail string   `json:"detail"`
			Ask    string   `json:"ask"`
		}
		_ = json.Unmarshal(raw, &meta)
		return Outcome{Kind: KindConflict, Fields: meta.Fields, Detail: meta.Detail, Ask: meta.Ask, Result: raw}, true
	default:
		return Outcome{Result: raw}, false
	}
}

// ModelJSON 把结局翻译成给模型看的 JSON（保持原有字段结构不变）。
func ModelJSON(out Outcome) (json.RawMessage, error) {
	if out.Kind == KindDrafted && out.Draft != nil {
		return json.Marshal(struct {
			Status string        `json:"status"`
			Draft  *drafts.Draft `json:"draft"`
			Note   string        `json:"note,omitempty"`
		}{Status: string(KindDrafted), Draft: out.Draft, Note: out.Note})
	}
	return out.Result, nil
}

// ExtractDraft 从工具结果 JSON 里取出草稿；兼容填槽位包装（{"status":"drafted","draft":{...}}）和顶层草稿两种格式。
func ExtractDraft(raw json.RawMessage) (drafts.Draft, bool) {
	var wrapped struct {
		Draft *drafts.Draft `json:"draft"`
	}
	if json.Unmarshal(raw, &wrapped) == nil && wrapped.Draft != nil && wrapped.Draft.ID != uuid.Nil {
		return *wrapped.Draft, true
	}
	var d drafts.Draft
	if json.Unmarshal(raw, &d) == nil && d.ID != uuid.Nil {
		return d, true
	}
	return drafts.Draft{}, false
}

// withStatus 给直接执行返回的对象补上 status 字段，供填槽位遥测识别为 outcome="direct"。
func withStatus(raw json.RawMessage, status string) json.RawMessage {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return raw
	}
	fields["status"], _ = json.Marshal(status)
	out, err := json.Marshal(fields)
	if err != nil {
		return raw
	}
	return out
}

// withNote 在起草结果里补上 note（直办退回原因）。结果不是 JSON 对象或 note 为空时原样返回。
func withNote(raw json.RawMessage, note string) json.RawMessage {
	if note == "" {
		return raw
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return raw
	}
	encoded, err := json.Marshal(note)
	if err != nil {
		return raw
	}
	fields["note"] = encoded
	out, err := json.Marshal(fields)
	if err != nil {
		return raw
	}
	return out
}
