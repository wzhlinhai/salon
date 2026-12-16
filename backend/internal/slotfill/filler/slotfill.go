package filler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/perm"
	"github.com/wzhlinhai/salon/backend/internal/slotfill"
)

// SubmitFillInput 是员工对本人助手消息里一张卡片的选择。
type SubmitFillInput struct {
	MessageID  uuid.UUID  `json:"message_id"`
	ToolCallID string     `json:"tool_call_id" minLength:"1" maxLength:"100"`
	Selections selections `json:"selections" doc:"当前每个待选路径对应的候选编号"`
}

// encoding/json 默认保留同名键的最后一个值。重复路径记作无效选择，交给锁内的卡片校验统一拒绝。
type selections map[string]string

func (p *selections) UnmarshalJSON(raw []byte) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if first, err := dec.Token(); err != nil || first != json.Delim('{') {
		*p = nil
		return err
	}
	picks := selections{}
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return err
		}
		path, ok := key.(string)
		if !ok {
			return errors.New("选择路径必须是字符串")
		}
		if _, dup := picks[path]; dup {
			*p = nil
			return nil
		}
		var value string
		if err := dec.Decode(&value); err != nil {
			return err
		}
		picks[path] = value
	}
	*p = picks
	return nil
}

// fillRun 记录来源卡和工具实际修改的槽位，缺项或冲突时也能保存解析结果。
type fillRun[T any] struct {
	card  *slotfill.StoredFillCard
	final *T
}

type cardHandler func(context.Context, ops.Env, *slotfill.StoredFillCard) (*FillResult, error)

type registration func(*ops.Registry, map[string]cardHandler)

// defineFill 在包初始化时声明工具。解释器、操作输入和重跑共用 T 和 op.Name，
// 解码器只登记一次，每个业务注册表另建带自身权限和事务环境的处理器。
func defineFill[T any](decl ops.Operation[T, FillResult], legacy string, bind func(*T, *slotfill.Targets), run func(context.Context, ops.Env, *ops.Registry, T, *fillRun[T]) (*FillResult, error)) registration {
	slotfill.RegisterCard(decl.Name, legacy, bind)
	return func(r *ops.Registry, handlers map[string]cardHandler) {
		op := decl
		op.Handle = func(ctx context.Context, env ops.Env, in *T) (*FillResult, error) {
			out, err := run(ctx, env, r, *in, &fillRun[T]{})
			if env.Caller.Channel == ops.ChannelHTTP && out != nil && out.Choices != nil {
				out.Choices.Payload = nil
			}
			return out, err
		}
		ops.Register(r, op)
		handlers[op.Name] = func(ctx context.Context, env ops.Env, card *slotfill.StoredFillCard) (*FillResult, error) {
			if err := r.Authorize(env.Caller, op.Name); err != nil {
				return nil, err
			}
			env.Grant = env.Caller.Grant(op.Permission)
			var slots T
			if err := json.Unmarshal(card.Payload, &slots); err != nil {
				return nil, err
			}
			state := &fillRun[T]{card: card}
			out, err := run(ctx, env, r, slots, state)
			if err == nil && out.Status != StatusChoose {
				card.Payload, err = json.Marshal(state.final)
			}
			return out, err
		}
	}
}

var tools = []registration{
	defineFill(ops.Operation[slotfill.OrderSlots, FillResult]{
		Name:       slotfill.OpFillOrder,
		Summary:    "开单（可选连着结账）：只把员工原话里的顾客、项目、员工叫法和可选支付方式填进槽位，后端查清楚、试算精确实收后起草；有重名等要员工选的出点选卡片，缺项时返回一句问话照问",
		Kind:       ops.Write,
		Permission: perm.OrderCreate,
		AI:         ops.AIManageDraft,
		Replaces:   []string{"open_order"},
	}, "slots", bindOrder, fillOrder),
	defineFill(ops.Operation[slotfill.AppointmentSlots, FillResult]{
		Name:       slotfill.OpFillAppointment,
		Summary:    "新建预约、改约或取消预约：只把员工原话里的顾客、项目、员工叫法、时间和原因填进槽位，后端查清楚、查过冲突后办理；新建和改约符合低风险条件时在员工对话里直接办并可撤回，取消预约起草",
		Kind:       ops.Write,
		Permission: perm.BookingManage,
		AI:         ops.AIManageDraft,
		Replaces:   []string{"create_appointment", "reschedule_appointment", "cancel_appointment"},
	}, "booking", bindAppointment, fillAppointment),
	defineFill(ops.Operation[slotfill.RotationSlots, FillResult]{
		Name:       slotfill.OpFillRotation,
		Summary:    "轮牌操作（到岗 join、离岗 leave、临时休息 rest、结束休息 end_rest）：只填员工叫法（或「我」）和可选队列名，后端自动匹配队列；符合低风险条件时在员工对话里直接办并可撤回",
		Kind:       ops.Write,
		Permission: perm.QueueOperate,
		AI:         ops.AIManageDraft,
		Replaces:   []string{"join_rotation", "leave_rotation", "rest_staff", "end_rest"},
	}, "rotation", bindRotation, fillRotation),
	defineFill(ops.Operation[slotfill.BlockSlots, FillResult]{
		Name:       slotfill.OpFillBlock,
		Summary:    "私约占位登记（create）或取消（cancel）：只填员工叫法（或「我」）和时间，后端查冲突后办理；符合低风险条件时在员工对话里直接办并可撤回",
		Kind:       ops.Write,
		Permission: perm.BookingManage,
		AI:         ops.AIManageDraft,
		Replaces:   []string{"create_block", "cancel_block"},
	}, "block", bindBlock, fillBlock),
	defineFill(ops.Operation[slotfill.CheckoutSlots, FillResult]{
		Name:       slotfill.OpFillCheckout,
		Summary:    "挂单结账：填顾客叫法（或单号）和支付方式，后端自动找挂单、选卡、试算精确折后实收和团购抵扣并起草 checkout_orders；省略金额时自动补齐剩余实收",
		Kind:       ops.Write,
		Permission: perm.PaymentCollect,
		AI:         ops.AIManageDraft,
		Replaces:   []string{"checkout_orders"},
	}, "checkout", bindCheckout, fillCheckout),
	defineFill(ops.Operation[slotfill.OrderEditSlots, FillResult]{
		Name:       slotfill.OpFillOrderEdit,
		Summary:    "修改挂单（加项目 add_item、去掉项目 remove_item、换员工 set_staff、改价 reprice）：直接传顾客、项目和员工的自然叫法，后端自动解析顾客、挂单、项目与员工并起草，无需先调 list_open_orders、list_items、search_customers、list_staff_options 或 list_staff；只有 reprice 改价需要原因，remove_item 去掉项目不需要原因；换员工支持局部岗位更新并自动保留未改动岗位",
		Kind:       ops.Write,
		Permission: perm.OrderEdit,
		AI:         ops.AIManageDraft,
		Replaces:   []string{"add_order_item", "remove_order_item", "set_order_item_staff", "reprice_order_item"},
	}, "order_edit", bindOrderEdit, fillOrderEdit),
	defineFill(ops.Operation[slotfill.CardSlots, FillResult]{
		Name:       slotfill.OpFillCard,
		Summary:    "卡业务（开卡 open、充值 recharge、调卡 adjust）：填顾客、卡类型/卡、金额、业绩员工和收款方式，后端自动匹配卡并补齐合计等于应收的 payments 后起草",
		Kind:       ops.Write,
		Permission: perm.CardSell,
		AI:         ops.AIManageDraft,
		Replaces:   []string{"open_card", "recharge_card", "adjust_card"},
	}, "card", bindCard, fillCardSlots),
	defineFill(ops.Operation[slotfill.GroupbuyOrderSlots, FillResult]{
		Name:         slotfill.OpFillGroupbuyOrder,
		Summary:      "团购开单：一次自动匹配当天已核销未关联的团购券、对应平台的团购商品、顾客和员工，有歧义时出点选卡片，确定后起草 open_groupbuy_order",
		Kind:         ops.Write,
		Permission:   perm.OrderCreate,
		AlsoRequires: []ops.Permission{perm.GroupBuyRedeem},
		AI:           ops.AIManageDraft,
		Replaces:     []string{"open_groupbuy_order"},
	}, "groupbuy", bindGroupbuyOrder, fillGroupbuyOrder),
}

// Register 声明全部填槽位工具和员工点选后提交的 submit_fill。
func Register(r *ops.Registry) {
	handlers := make(map[string]cardHandler)
	for _, register := range tools {
		register(r, handlers)
	}
	ops.Register(r, ops.Operation[SubmitFillInput, SubmitResult]{
		Name:       "submit_fill",
		Summary:    "员工在 AI 给的点选卡片上选好后提交：按选中的顾客、项目、员工起草，和对话里起草的草稿一样待人确认",
		Kind:       ops.Write,
		Permission: ops.LoggedIn,
		AI:         ops.AINone,
		Handle: func(ctx context.Context, env ops.Env, in *SubmitFillInput) (*SubmitResult, error) {
			return submit(ctx, env, r, handlers, in)
		},
	})
}

// submit 在同一事务里锁本人消息、重跑工具、更新卡片和草稿编号。
func submit(ctx context.Context, env ops.Env, r *ops.Registry, handlers map[string]cardHandler, in *SubmitFillInput) (out *SubmitResult, err error) {
	elapsed := ai.Stopwatch()
	var convID *uuid.UUID
	defer func() {
		event := ai.ToolCallEvent{
			TenantID:       env.Caller.TenantID,
			StoreID:        env.Caller.StoreID,
			CalledAt:       env.Now,
			RunKind:        ai.RunKindChat,
			ConversationID: convID,
			ToolName:       "submit_fill",
			Channel:        ai.ToolChannelChat,
			OK:             err == nil,
			ErrorKind:      ai.ClassifyToolError(err, false),
			Latency:        elapsed(),
			Outcome:        classifySubmitOutcome(out, err),
		}
		if err == nil {
			env.AfterCommit(func() { recordSubmitTelemetry(ctx, r, env, event) })
			return
		}
		recordSubmitTelemetry(ctx, r, env, event)
	}()
	msg, err := env.Q.LockOwnAIConversationMessage(ctx, dbgen.LockOwnAIConversationMessageParams{StoreID: env.Caller.StoreID, ID: in.MessageID, StaffID: env.Caller.StaffID})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ops.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	convID = &msg.ConversationID
	// 保留同一条回答里其他卡片的原格式。
	var cards []json.RawMessage
	if err := json.Unmarshal(msg.Choices, &cards); err != nil {
		return nil, err
	}
	for i, raw := range cards {
		card, err := slotfill.DecodeCard(raw)
		if err != nil {
			return nil, err
		}
		if card.ToolCallID != in.ToolCallID {
			continue
		}
		if card.DraftID != nil {
			return nil, ops.Rule("这张卡片已经选过、起好草稿了")
		}
		run := handlers[card.Op]
		if run == nil || in.Selections == nil || !card.ApplySelections(in.Selections) {
			return nil, ops.Rule("请按卡片上的选项逐项选择，每项选一个")
		}
		result, err := run(ctx, env, &card)
		if err != nil {
			return nil, err
		}
		card.Ask = result.Ask
		card.Fields = []slotfill.FillField{}
		draftIDs := msg.DraftIds
		out = &SubmitResult{Status: result.Status, Draft: result.Draft, DirectTarget: result.DirectTarget, Fields: result.Fields, Ask: result.Ask, Detail: result.Detail, Note: result.Note}
		switch result.Status {
		case StatusDrafted:
			card.DraftID = idPtr(result.Draft.ID)
			draftIDs = append(draftIDs, result.Draft.ID)
		case StatusChoose:
			card = *result.Choices
			card.ToolCallID = in.ToolCallID
			out.Choices = &card.FillCard
		}
		cards[i], err = json.Marshal(card)
		if err != nil {
			return nil, err
		}
		raw, err := json.Marshal(cards)
		if err != nil {
			return nil, err
		}
		if err := env.Q.SetAIConversationMessageChoices(ctx, dbgen.SetAIConversationMessageChoicesParams{Choices: raw, DraftIds: draftIDs, StoreID: env.Caller.StoreID, ID: msg.ID}); err != nil {
			return nil, err
		}
		return out, nil
	}

	return nil, ops.Rule("这条回答里没有这张点选卡片")
}

const submitTelemetryTimeout = 5 * time.Second

func classifySubmitOutcome(out *SubmitResult, err error) string {
	if err != nil || out == nil {
		return ai.ToolOutcomeError
	}
	if outcome, ok := ai.ClassifySlotfillStatus(out.Status); ok {
		return outcome
	}
	return ai.ToolOutcomeError
}

func recordSubmitTelemetry(ctx context.Context, r *ops.Registry, env ops.Env, event ai.ToolCallEvent) {
	recCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), submitTelemetryTimeout)
	defer cancel()
	if err := r.RunCommitted(recCtx, env.Caller, env.Now, func(txCtx context.Context, txEnv ops.Env) error {
		return ai.InsertToolCall(txCtx, txEnv.Q, event)
	}); err != nil {
		slog.Error("slotfill telemetry: record submit_fill failed", "err", err, "store_id", event.StoreID)
	}
}
