package filler

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/perm"
	"github.com/wzhlinhai/salon/backend/internal/slotfill"
)

// SubmitFillInput 是员工在点选卡片上选好后提交的槽位。
type SubmitFillInput struct {
	Op         string                       `json:"op" enum:"fill_order,fill_appointment,fill_rotation,fill_block,fill_checkout,fill_order_edit,fill_card,fill_groupbuy_order" doc:"卡片上的填槽位工具"`
	Slots      *slotfill.OrderSlots         `json:"slots,omitempty" doc:"开单卡片上的槽位，选中的编号已经填进对应路径；op 为 fill_order 时必填"`
	Booking    *slotfill.AppointmentSlots   `json:"booking,omitempty" doc:"预约卡片上的槽位，用法同 slots；op 为 fill_appointment 时必填"`
	Rotation   *slotfill.RotationSlots      `json:"rotation,omitempty" doc:"轮牌卡片上的槽位；op 为 fill_rotation 时必填"`
	Block      *slotfill.BlockSlots         `json:"block,omitempty" doc:"私约占位卡片上的槽位；op 为 fill_block 时必填"`
	Checkout   *slotfill.CheckoutSlots      `json:"checkout,omitempty" doc:"结账卡片上的槽位；op 为 fill_checkout 时必填"`
	OrderEdit  *slotfill.OrderEditSlots     `json:"order_edit,omitempty" doc:"改单卡片上的槽位；op 为 fill_order_edit 时必填"`
	Card       *slotfill.CardSlots          `json:"card,omitempty" doc:"卡操作卡片上的槽位；op 为 fill_card 时必填"`
	Groupbuy   *slotfill.GroupbuyOrderSlots `json:"groupbuy,omitempty" doc:"团购开单卡片上的槽位；op 为 fill_groupbuy_order 时必填"`
	MessageID  *uuid.UUID                   `json:"message_id,omitempty" doc:"卡片所在的那条 AI 回答；给了就把点选结果记在卡片上，刷新后仍看得到"`
	ToolCallID string                       `json:"tool_call_id,omitempty" maxLength:"100" doc:"卡片的 tool_call_id，和 message_id 一起给"`
}

// Register 声明全部填槽位工具和员工点选后提交的 submit_fill。
func Register(r *ops.Registry) {
	ops.Register(r, ops.Operation[slotfill.OrderSlots, FillResult]{
		Name:       slotfill.OpFillOrder,
		Summary:    "开单（可选连着结账）：只把员工原话里的顾客、项目、员工叫法和可选支付方式填进槽位，后端查清楚、试算精确实收后起草；有重名等要员工选的出点选卡片，缺项时返回一句问话照问",
		Kind:       ops.Write,
		Permission: perm.OrderCreate,
		AI:         ops.AIManageDraft,
		Replaces:   []string{"open_order"},
		Handle: func(ctx context.Context, env ops.Env, in *slotfill.OrderSlots) (*FillResult, error) {
			return fillOrder(ctx, env, r, *in, false)
		},
	})
	ops.Register(r, ops.Operation[slotfill.AppointmentSlots, FillResult]{
		Name:       slotfill.OpFillAppointment,
		Summary:    "新建预约、改约或取消预约：只把员工原话里的顾客、项目、员工叫法、时间和原因填进槽位，后端查清楚、查过冲突后办理；新建和改约符合低风险条件时在员工对话里直接办并可撤回，取消预约起草",
		Kind:       ops.Write,
		Permission: perm.BookingManage,
		AI:         ops.AIManageDraft,
		Replaces:   []string{"create_appointment", "reschedule_appointment", "cancel_appointment"},
		Handle: func(ctx context.Context, env ops.Env, in *slotfill.AppointmentSlots) (*FillResult, error) {
			return fillAppointment(ctx, env, r, *in, false)
		},
	})
	ops.Register(r, ops.Operation[slotfill.RotationSlots, FillResult]{
		Name:       slotfill.OpFillRotation,
		Summary:    "轮牌操作（到岗 join、离岗 leave、临时休息 rest、结束休息 end_rest）：只填员工叫法（或「我」）和可选队列名，后端自动匹配队列；符合低风险条件时在员工对话里直接办并可撤回",
		Kind:       ops.Write,
		Permission: perm.QueueOperate,
		AI:         ops.AIManageDraft,
		Replaces:   []string{"join_rotation", "leave_rotation", "rest_staff", "end_rest"},
		Handle: func(ctx context.Context, env ops.Env, in *slotfill.RotationSlots) (*FillResult, error) {
			return fillRotation(ctx, env, r, *in)
		},
	})
	ops.Register(r, ops.Operation[slotfill.BlockSlots, FillResult]{
		Name:       slotfill.OpFillBlock,
		Summary:    "私约占位登记（create）或取消（cancel）：只填员工叫法（或「我」）和时间，后端查冲突后办理；符合低风险条件时在员工对话里直接办并可撤回",
		Kind:       ops.Write,
		Permission: perm.BookingManage,
		AI:         ops.AIManageDraft,
		Replaces:   []string{"create_block", "cancel_block"},
		Handle: func(ctx context.Context, env ops.Env, in *slotfill.BlockSlots) (*FillResult, error) {
			return fillBlock(ctx, env, r, *in)
		},
	})
	ops.Register(r, ops.Operation[slotfill.CheckoutSlots, FillResult]{
		Name:       slotfill.OpFillCheckout,
		Summary:    "挂单结账：填顾客叫法（或单号）和支付方式，后端自动找挂单、选卡、试算精确折后实收和团购抵扣并起草 checkout_orders；省略金额时自动补齐剩余实收",
		Kind:       ops.Write,
		Permission: perm.PaymentCollect,
		AI:         ops.AIManageDraft,
		Replaces:   []string{"checkout_orders"},
		Handle: func(ctx context.Context, env ops.Env, in *slotfill.CheckoutSlots) (*FillResult, error) {
			return fillCheckout(ctx, env, r, *in)
		},
	})
	ops.Register(r, ops.Operation[slotfill.OrderEditSlots, FillResult]{
		Name:       slotfill.OpFillOrderEdit,
		Summary:    "修改挂单（加项目 add_item、去掉项目 remove_item、换员工 set_staff、改价 reprice）：直接传顾客、项目和员工的自然叫法，后端自动解析顾客、挂单、项目与员工并起草，无需先调 list_open_orders、list_items、search_customers、list_staff_options 或 list_staff；只有 reprice 改价需要原因，remove_item 去掉项目不需要原因；换员工支持局部岗位更新并自动保留未改动岗位",
		Kind:       ops.Write,
		Permission: perm.OrderEdit,
		AI:         ops.AIManageDraft,
		Replaces:   []string{"add_order_item", "remove_order_item", "set_order_item_staff", "reprice_order_item"},
		Handle: func(ctx context.Context, env ops.Env, in *slotfill.OrderEditSlots) (*FillResult, error) {
			return fillOrderEdit(ctx, env, r, *in)
		},
	})
	ops.Register(r, ops.Operation[slotfill.CardSlots, FillResult]{
		Name:       slotfill.OpFillCard,
		Summary:    "卡业务（开卡 open、充值 recharge、调卡 adjust）：填顾客、卡类型/卡、金额、业绩员工和收款方式，后端自动匹配卡并补齐合计等于应收的 payments 后起草",
		Kind:       ops.Write,
		Permission: perm.CardSell,
		AI:         ops.AIManageDraft,
		Replaces:   []string{"open_card", "recharge_card", "adjust_card"},
		Handle: func(ctx context.Context, env ops.Env, in *slotfill.CardSlots) (*FillResult, error) {
			return fillCardSlots(ctx, env, r, *in)
		},
	})
	ops.Register(r, ops.Operation[slotfill.GroupbuyOrderSlots, FillResult]{
		Name:         slotfill.OpFillGroupbuyOrder,
		Summary:      "团购开单：一次自动匹配当天已核销未关联的团购券、对应平台的团购商品、顾客和员工，有歧义时出点选卡片，确定后起草 open_groupbuy_order",
		Kind:         ops.Write,
		Permission:   perm.OrderCreate,
		AlsoRequires: []ops.Permission{perm.GroupBuyRedeem},
		AI:           ops.AIManageDraft,
		Replaces:     []string{"open_groupbuy_order"},
		Handle: func(ctx context.Context, env ops.Env, in *slotfill.GroupbuyOrderSlots) (*FillResult, error) {
			return fillGroupbuyOrder(ctx, env, r, *in, false)
		},
	})
	ops.Register(r, ops.Operation[SubmitFillInput, FillResult]{
		Name:       "submit_fill",
		Summary:    "员工在 AI 给的点选卡片上选好后提交：按选中的顾客、项目、员工起草，和对话里起草的草稿一样待人确认",
		Kind:       ops.Write,
		Permission: ops.LoggedIn,
		AI:         ops.AINone,
		Handle: func(ctx context.Context, env ops.Env, in *SubmitFillInput) (*FillResult, error) {
			return submit(ctx, env, r, in)
		},
	})
}

// submit 按卡片带回来的槽位重新解析起草；权限按底下的填槽位工具算。给了 message_id 就把结果记回那张卡片。
func submit(ctx context.Context, env ops.Env, r *ops.Registry, in *SubmitFillInput) (out *FillResult, err error) {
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
	if err := r.Authorize(env.Caller, in.Op); err != nil {
		return nil, err
	}
	var msg *dbgen.AiConversationMessage
	var cards []slotfill.FillCard
	at := -1
	if in.MessageID != nil {
		row, err := env.Q.LockOwnAIConversationMessage(ctx, dbgen.LockOwnAIConversationMessageParams{StoreID: env.Caller.StoreID, ID: *in.MessageID, StaffID: env.Caller.StaffID})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ops.ErrNotFound
		}
		if err != nil {
			return nil, err
		}
		msg = &row
		id := row.ConversationID
		convID = &id
		if err := json.Unmarshal(row.Choices, &cards); err != nil {
			return nil, err
		}
		at = slices.IndexFunc(cards, func(c slotfill.FillCard) bool { return c.ToolCallID == in.ToolCallID })
		if at < 0 {
			return nil, ops.Rule("这条回答里没有这张点选卡片")
		}
		if cards[at].DraftID != nil {
			return nil, ops.Rule("这张卡片已经选过、起好草稿了")
		}
		if cards[at].Op != in.Op {
			return nil, ops.Rule("这张点选卡片不是这个工具出的")
		}
	}
	out, err = fillCard(ctx, env, r, in)
	if err != nil {
		return nil, err
	}
	if out.Choices != nil {
		out.Choices.ToolCallID = in.ToolCallID
	}
	if msg == nil {
		return out, nil
	}
	card := &cards[at]
	card.Ask = out.Ask
	card.Fields = []slotfill.FillField{}
	draftIDs := msg.DraftIds
	if in.Slots != nil {
		card.Slots = *in.Slots
	}
	card.Booking = in.Booking
	card.Rotation = in.Rotation
	card.Block = in.Block
	card.Checkout = in.Checkout
	card.OrderEdit = in.OrderEdit
	card.Card = in.Card
	card.Groupbuy = in.Groupbuy
	switch out.Status {
	case StatusDrafted:
		card.DraftID = idPtr(out.Draft.ID)
		draftIDs = append(draftIDs, out.Draft.ID)
	case StatusChoose:
		card.Slots = out.Choices.Slots
		card.Booking = out.Choices.Booking
		card.Rotation = out.Choices.Rotation
		card.Block = out.Choices.Block
		card.Checkout = out.Choices.Checkout
		card.OrderEdit = out.Choices.OrderEdit
		card.Card = out.Choices.Card
		card.Groupbuy = out.Choices.Groupbuy
		card.Fields = out.Choices.Fields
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

const submitTelemetryTimeout = 5 * time.Second

func classifySubmitOutcome(out *FillResult, err error) string {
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

func countNonNil(vals ...bool) int {
	n := 0
	for _, ok := range vals {
		if ok {
			n++
		}
	}
	return n
}

// fillCard 按卡片的工具和槽位重新解析：员工在卡片上点过，缺员工时也做成卡片上的点选。
// submit_fill 自己只要登录，数据范围（发型师只看自己的预约）按卡片那个工具的权限算，和对话里直接调用一样。
func fillCard(ctx context.Context, env ops.Env, r *ops.Registry, in *SubmitFillInput) (*FillResult, error) {
	n := countNonNil(
		in.Slots != nil, in.Booking != nil, in.Rotation != nil, in.Block != nil,
		in.Checkout != nil, in.OrderEdit != nil, in.Card != nil, in.Groupbuy != nil,
	)
	if n != 1 {
		return nil, &ops.ToolError{Messages: []string{"提交卡片槽位时必须且只能填对应 op 的那一个槽位对象（只填一个）"}}
	}
	switch {
	case in.Op == slotfill.OpFillOrder && in.Slots != nil:
		env.Grant = env.Caller.Grant(perm.OrderCreate)
		return fillOrder(ctx, env, r, *in.Slots, true)
	case in.Op == slotfill.OpFillAppointment && in.Booking != nil:
		env.Grant = env.Caller.Grant(perm.BookingManage)
		return fillAppointment(ctx, env, r, *in.Booking, true)
	case in.Op == slotfill.OpFillRotation && in.Rotation != nil:
		env.Grant = env.Caller.Grant(perm.QueueOperate)
		return fillRotation(ctx, env, r, *in.Rotation)
	case in.Op == slotfill.OpFillBlock && in.Block != nil:
		env.Grant = env.Caller.Grant(perm.BookingManage)
		return fillBlock(ctx, env, r, *in.Block)
	case in.Op == slotfill.OpFillCheckout && in.Checkout != nil:
		env.Grant = env.Caller.Grant(perm.PaymentCollect)
		return fillCheckout(ctx, env, r, *in.Checkout)
	case in.Op == slotfill.OpFillOrderEdit && in.OrderEdit != nil:
		env.Grant = env.Caller.Grant(perm.OrderEdit)
		return fillOrderEdit(ctx, env, r, *in.OrderEdit)
	case in.Op == slotfill.OpFillCard && in.Card != nil:
		env.Grant = env.Caller.Grant(perm.CardSell)
		return fillCardSlots(ctx, env, r, *in.Card)
	case in.Op == slotfill.OpFillGroupbuyOrder && in.Groupbuy != nil:
		env.Grant = env.Caller.Grant(perm.OrderCreate)
		return fillGroupbuyOrder(ctx, env, r, *in.Groupbuy, true)
	}
	return nil, &ops.ToolError{Messages: []string{"op 与提交的槽位字段不匹配，请只填对应 op 的槽位（只填一个）"}}
}
