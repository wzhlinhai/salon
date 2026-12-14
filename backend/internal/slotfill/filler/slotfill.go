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
	Op         string                     `json:"op" enum:"fill_order,fill_appointment" doc:"卡片上的填槽位工具"`
	Slots      *slotfill.OrderSlots       `json:"slots,omitempty" doc:"开单卡片上的槽位，选中的编号已经填进对应路径；op 为 fill_order 时必填"`
	Booking    *slotfill.AppointmentSlots `json:"booking,omitempty" doc:"预约卡片上的槽位，用法同 slots；op 为 fill_appointment 时必填"`
	MessageID  *uuid.UUID                 `json:"message_id,omitempty" doc:"卡片所在的那条 AI 回答；给了就把点选结果记在卡片上，刷新后仍看得到"`
	ToolCallID string                     `json:"tool_call_id,omitempty" maxLength:"100" doc:"卡片的 tool_call_id，和 message_id 一起给"`
}

// Register 声明开单的填槽位工具 fill_order、预约的 fill_appointment 和员工点选后提交的 submit_fill。
func Register(r *ops.Registry) {
	ops.Register(r, ops.Operation[slotfill.OrderSlots, FillResult]{
		Name:       slotfill.OpFillOrder,
		Summary:    "开单：只把员工原话里的顾客、项目、员工叫法填进槽位，后端查清楚后起草开单草稿；有重名等要员工选的，后端给员工出点选卡片，缺项时返回一句问话照问",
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
		Summary:    "新建预约或改约：只把员工原话里的顾客、项目、员工叫法和时间填进槽位，后端查清楚、查过员工那段时间有没有被占后起草；有重名等要员工选的出点选卡片，缺项或时段被占时返回一句问话照问",
		Kind:       ops.Write,
		Permission: perm.BookingManage,
		AI:         ops.AIManageDraft,
		Replaces:   []string{"create_appointment", "reschedule_appointment"},
		Handle: func(ctx context.Context, env ops.Env, in *slotfill.AppointmentSlots) (*FillResult, error) {
			return fillAppointment(ctx, env, r, *in, false)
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
	switch out.Status {
	case StatusDrafted:
		card.DraftID = idPtr(out.Draft.ID)
		draftIDs = append(draftIDs, out.Draft.ID)
	case StatusChoose:
		card.Slots = out.Choices.Slots
		card.Booking = out.Choices.Booking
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

// fillCard 按卡片的工具和槽位重新解析：员工在卡片上点过，缺员工时也做成卡片上的点选。
// submit_fill 自己只要登录，数据范围（发型师只看自己的预约）按卡片那个工具的权限算，和对话里直接调用一样。
func fillCard(ctx context.Context, env ops.Env, r *ops.Registry, in *SubmitFillInput) (*FillResult, error) {
	switch {
	case in.Op == slotfill.OpFillOrder && in.Slots != nil && in.Booking == nil:
		env.Grant = env.Caller.Grant(perm.OrderCreate)
		return fillOrder(ctx, env, r, *in.Slots, true)
	case in.Op == slotfill.OpFillAppointment && in.Booking != nil && in.Slots == nil:
		env.Grant = env.Caller.Grant(perm.BookingManage)
		return fillAppointment(ctx, env, r, *in.Booking, true)
	}
	return nil, &ops.ToolError{Messages: []string{"fill_order 填 slots，fill_appointment 填 booking，只填一个"}}
}
