package filler

import (
	"context"
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/wzhlinhai/salon/backend/internal/aidirect"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/drafts"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/slotfill"
)

// outcome 是开单、预约填槽位共用的进行中结果：要员工点选的槽位进 fields，缺的进 missing 和 asks。
type outcome struct {
	fields  []slotfill.FillField
	missing []string
	asks    []string
	active  []dbgen.ListSlotActiveStaffRow // 在职员工，卡片上补选员工时才查，一次填槽位只查一次
}

func (o *outcome) miss(path, ask string) {
	o.missing = append(o.missing, path)
	o.asks = append(o.asks, ask)
}

// unresolved 在有缺项或要点选时返回结果，都确定了返回 nil。缺项优先于点选：有缺的就只返回问话，点选等补齐后再出。
// card 是这张卡片的工具和槽位，fields 由这里填。
func (o *outcome) unresolved(card slotfill.FillCard) *FillResult {
	if len(o.missing) > 0 {
		return &FillResult{Status: StatusMissing, Fields: o.missing, Ask: strings.Join(o.asks, "")}
	}
	if len(o.fields) == 0 {
		return nil
	}
	paths := make([]string, len(o.fields))
	for i, field := range o.fields {
		paths[i] = field.Path
	}
	card.Fields = o.fields
	return &FillResult{Status: StatusChoose, Fields: paths, Note: chooseNote, Choices: &card}
}

// newCustomerHint 是开单、新建预约找不到顾客时问话的后半句；改约不能建新客，不提新客。
const newCustomerHint = "可以说手机号，或者说是新客。"

// customerSlot 解析一个顾客槽位：唯一就把编号写回 ref 并返回，没有记缺项（问话后接 hint），多个出卡片。
func (o *outcome) customerSlot(ctx context.Context, env ops.Env, ref *slotfill.FillRef, hint string) (*dbgen.Customer, error) {
	rows, hints, err := resolveCustomer(ctx, env, *ref)
	if err != nil {
		return nil, err
	}
	switch len(rows) {
	case 0:
		o.miss("customer", "没找到"+quote(ref.Text)+"这位顾客，是哪位？"+hint)
	case 1:
		ref.ID = idPtr(rows[0].ID)
		return &rows[0], nil
	default:
		cands := make([]candidate, len(rows))
		for i, row := range rows {
			cands[i] = candidate{id: row.ID, label: customerLabel(row)}
			if hints != nil {
				cands[i].hint = hints[i]
			}
		}
		o.fields = append(o.fields, cardField("customer", ref.Text, cands))
	}
	return nil, nil
}

// itemSlot 解析一个项目槽位，规则同 customerSlot；path 是它在卡片和结果里的路径。
func (o *outcome) itemSlot(ctx context.Context, env ops.Env, ref *slotfill.FillRef, path string) (*candidate, error) {
	cands, err := resolveItem(ctx, env, *ref)
	if err != nil {
		return nil, err
	}
	return o.pick(ref, path, cands, "没找到项目"+quote(ref.Text)+"，是哪个项目？"), nil
}

// staffSlot 解析一个员工槽位，规则同 customerSlot。
func (o *outcome) staffSlot(ctx context.Context, env ops.Env, ref *slotfill.FillRef, path string) (*candidate, error) {
	cands, err := resolveStaff(ctx, env, *ref)
	if err != nil {
		return nil, err
	}
	return o.pick(ref, path, cands, "没找到员工"+quote(ref.Text)+"，是哪位？"), nil
}

func (o *outcome) pick(ref *slotfill.FillRef, path string, cands []candidate, missAsk string) *candidate {
	switch len(cands) {
	case 0:
		o.miss(path, missAsk)
	case 1:
		ref.ID = idPtr(cands[0].id)
		return &cands[0]
	default:
		o.fields = append(o.fields, cardField(path, ref.Text, cands))
	}
	return nil
}

// activeStaff 是本店在职员工，第一次用时查。
func (o *outcome) activeStaff(ctx context.Context, env ops.Env) ([]dbgen.ListSlotActiveStaffRow, error) {
	if o.active == nil {
		rows, err := env.Q.ListSlotActiveStaff(ctx, env.Caller.StoreID)
		if err != nil {
			return nil, err
		}
		o.active = rows
	}
	return o.active, nil
}

// finishDraftOrDirect 把解析好的目标操作变成结果：
// 只有在员工对话（aidirect.IsChatDirect(ctx)）且目标操作在注册表里声明为低风险（IsLowRisk）时，
// 才返回 StatusDirect + DirectTarget 交由员工对话直接执行器核对授权并执行；
// 门店后台运行、卡片提交（submit_fill）或非低风险操作一律走 drafts.Create 创建待确认草稿。
func finishDraftOrDirect(ctx context.Context, env ops.Env, registry *ops.Registry, operation string, params any, utterance, summary string) (*FillResult, error) {
	if utf8.RuneCountInString(summary) > 200 {
		summary = string([]rune(summary)[:199]) + "…"
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	if aidirect.IsChatDirect(ctx) && registry.IsLowRisk(operation) {
		return &FillResult{
			Status: StatusDirect,
			DirectTarget: &slotfill.DirectTarget{
				Operation: operation,
				Params:    raw,
				Summary:   summary,
				Utterance: utterance,
			},
		}, nil
	}
	d, err := drafts.Create(ctx, registry, env, operation, raw, utterance, summary)
	if err != nil {
		return nil, err
	}
	return &FillResult{Status: StatusDrafted, Draft: d}, nil
}
