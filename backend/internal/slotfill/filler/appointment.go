package filler

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wzhlinhai/salon/backend/internal/booking"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/settings"
	"github.com/wzhlinhai/salon/backend/internal/slotfill"
)

// apptFill 是一次预约填槽位的进行中状态：解析好的编号写回 slots，要点选的和缺的记在 outcome。
type apptFill struct {
	outcome
	slots slotfill.AppointmentSlots

	customer   *dbgen.Customer
	appt       *dbgen.Appointment // 改约时要改的那个预约
	itemIDs    []uuid.UUID
	itemLabels []string
	staffID    uuid.UUID
	staffName  string
}

// maxUpcoming 是改约时最多看这位顾客多少个预约（还没到的排在前面）。
const maxUpcoming = 50

// rescheduleAsk 是改约没说改成什么时的问话。
const rescheduleAsk = "改到什么时候？"

// cloneAppointmentSlots 深拷贝槽位：解析时把编号写进拷贝，不动调用方的输入。
func cloneAppointmentSlots(in slotfill.AppointmentSlots) slotfill.AppointmentSlots {
	out := in
	out.Appointment = clonePtr(in.Appointment)
	out.Customer = clonePtr(in.Customer)
	out.NewCustomer = clonePtr(in.NewCustomer)
	out.Staff = clonePtr(in.Staff)
	out.Items = slices.Clone(in.Items)
	return out
}

// fillAppointment 解析预约槽位：action 为 cancel 是取消预约；否则填了 appointment 是改约，没填是新建预约。
// 新建和改约先查员工那段时间有没有被占，被占返回 conflict（一句后端拼好的话，模型照问），
// 没被占时在员工对话里交由直接执行器处理（ADR-0014），否则起草；取消预约一律起草 cancel_appointment。
// onCard 为真时是员工在卡片上点选后提交：没说约哪位员工时做成卡片上的点选，不在对话里问。
func fillAppointment(ctx context.Context, env ops.Env, registry *ops.Registry, in slotfill.AppointmentSlots, state *fillRun[slotfill.AppointmentSlots]) (*FillResult, error) {
	action := in.Action
	if action == "" {
		if in.Appointment != nil {
			action = "reschedule"
		} else {
			action = "create"
		}
	}
	customer, err := oneCustomer(in.Customer, in.NewCustomer, action == "create")
	if err != nil {
		return nil, err
	}
	in.Customer = customer
	if action == "reschedule" && (in.NewCustomer != nil || len(in.Items) > 0 || in.Note != "") {
		return nil, &ops.ToolError{Messages: []string{"改约只能改时间和员工：填了 appointment 就不填 new_customer、items 和 note"}}
	}
	if action == "cancel" && (in.NewCustomer != nil || len(in.Items) > 0 || in.StartsAt != nil || in.EndsAt != nil || in.Staff != nil) {
		return nil, &ops.ToolError{Messages: []string{"取消预约只需指明顾客/预约和取消原因，不填 new_customer、items、staff 和时间"}}
	}
	f := &apptFill{slots: cloneAppointmentSlots(in)}
	state.final = &f.slots
	onCard := state.card != nil
	switch action {
	case "cancel":
		return f.cancel(ctx, env, registry)
	case "reschedule":
		if f.slots.Appointment == nil {
			f.slots.Appointment = &slotfill.AppointmentRef{Text: "预约"}
		}
		return f.reschedule(ctx, env, registry)
	default:
		return f.create(ctx, env, registry, onCard)
	}
}

func (f *apptFill) create(ctx context.Context, env ops.Env, registry *ops.Registry, onCard bool) (*FillResult, error) {
	switch {
	case f.slots.Customer != nil:
		customer, err := f.customerSlot(ctx, env, f.slots.Customer, newCustomerHint)
		if err != nil {
			return nil, err
		}
		f.customer = customer
	case f.slots.NewCustomer == nil:
		f.miss("customer", "给哪位顾客约？")
	}
	f.itemIDs = make([]uuid.UUID, 0, len(f.slots.Items))
	for i := range f.slots.Items {
		ref := &f.slots.Items[i]
		got, err := f.itemSlot(ctx, env, ref, apptItemPath(i))
		if err != nil {
			return nil, err
		}
		if got != nil {
			f.itemIDs = append(f.itemIDs, got.id)
			f.itemLabels = append(f.itemLabels, got.label)
		}
	}
	if err := f.resolveStaff(ctx, env, onCard); err != nil {
		return nil, err
	}
	if f.slots.StartsAt == nil {
		f.miss("starts_at", "约几点？")
	}
	if out, err := f.unresolved(slotfill.OpFillAppointment, f.slots); out != nil || err != nil {
		return out, err
	}
	startsAt := *f.slots.StartsAt
	endsAt, err := booking.PlannedEnd(ctx, env, startsAt, f.itemIDs, f.slots.EndsAt)
	if err != nil {
		return nil, err
	}
	var customerID uuid.UUID
	if f.customer != nil {
		customerID = f.customer.ID
	}
	if out, err := f.conflict(ctx, env, customerID, startsAt, endsAt, nil); out != nil || err != nil {
		return out, err
	}
	overtime, err := booking.IsOvertime(ctx, env, startsAt, endsAt)
	if err != nil {
		return nil, err
	}
	params := booking.CreateAppointmentInput{StaffID: f.staffID, StartsAt: startsAt, EndsAt: f.slots.EndsAt, Overtime: overtime}
	if f.customer != nil {
		params.CustomerID = idPtr(f.customer.ID)
	} else {
		name := f.slots.NewCustomer.Name
		params.CustomerName = &name
		if phone := f.slots.NewCustomer.Phone; phone != "" {
			params.CustomerPhone = &phone
		}
	}
	for _, id := range f.itemIDs {
		params.Items = append(params.Items, booking.AppointmentItemInput{ItemID: id})
	}
	if note := strings.TrimSpace(f.slots.Note); note != "" {
		params.Note = &note
	}
	summary := "预约：" + f.customerName() + "，" + clock(startsAt) + "，" + f.staffName
	if len(f.itemLabels) > 0 {
		summary += "，" + strings.Join(f.itemLabels, "、")
	}
	return f.draft(ctx, env, registry, "create_appointment", params, summary+overtimeMark(overtime))
}

// resolveStaff 解析约哪位员工。没说时在对话里问；员工在卡片上点过（onCard）就在卡片上列出在职员工点选，
// 免得对话里补的那句话让模型从原话重填槽位，卡片上点过的编号带不过去。
func (f *apptFill) resolveStaff(ctx context.Context, env ops.Env, onCard bool) error {
	if f.slots.Staff != nil {
		got, err := f.staffSlot(ctx, env, f.slots.Staff, "staff")
		if err != nil || got == nil {
			return err
		}
		f.staffID, f.staffName = got.id, got.label
		return nil
	}
	if !onCard {
		f.miss("staff", "约哪位员工？")
		return nil
	}
	active, err := f.activeStaff(ctx, env)
	if err != nil {
		return err
	}
	var cands []candidate
	for _, row := range active {
		if booking.InStaffScope(env, row.ID) {
			cands = append(cands, candidate{id: row.ID, label: row.Name, hint: row.PositionName})
		}
	}
	if len(cands) == 0 {
		f.miss("staff", "店里没有能约的在职员工。")
		return nil
	}
	f.slots.Staff = &slotfill.FillRef{Text: "员工"}
	field := cardFieldUpTo("staff", "员工", cands, len(cands))
	field.Question = "约哪位员工？"
	f.fields = append(f.fields, field)
	return nil
}

func (f *apptFill) reschedule(ctx context.Context, env ops.Env, registry *ops.Registry) (*FillResult, error) {
	if err := f.resolveAppointment(ctx, env); err != nil {
		return nil, err
	}
	if f.slots.Staff != nil {
		got, err := f.staffSlot(ctx, env, f.slots.Staff, "staff")
		if err != nil {
			return nil, err
		}
		if got != nil {
			f.staffID, f.staffName = got.id, got.label
		}
	}
	if f.slots.StartsAt == nil && f.slots.EndsAt == nil && f.slots.Staff == nil {
		f.miss("starts_at", rescheduleAsk)
	}
	if out, err := f.unresolved(slotfill.OpFillAppointment, f.slots); out != nil || err != nil {
		return out, err
	}
	appt := f.appt
	if f.staffID == uuid.Nil {
		name, err := staffNameByID(ctx, env, appt.StaffID)
		if err != nil {
			return nil, err
		}
		f.staffName = name
	}
	startsAt, endsAt := appt.StartsAt.Time, appt.EndsAt.Time
	if f.slots.StartsAt != nil {
		startsAt = *f.slots.StartsAt
		endsAt = startsAt.Add(appt.EndsAt.Time.Sub(appt.StartsAt.Time))
	}
	if f.slots.EndsAt != nil {
		endsAt = *f.slots.EndsAt
	}
	// 模型会把原来的员工、时间照抄进槽位：填了但和原预约逐项相同，仍算没说改成什么。
	if (f.staffID == uuid.Nil || f.staffID == appt.StaffID) && startsAt.Equal(appt.StartsAt.Time) && endsAt.Equal(appt.EndsAt.Time) {
		f.miss("starts_at", rescheduleAsk)
		return f.unresolved(slotfill.OpFillAppointment, f.slots)
	}
	if out, err := f.conflict(ctx, env, *appt.CustomerID, startsAt, endsAt, &appt.ID); out != nil || err != nil {
		return out, err
	}
	overtime := false
	if f.slots.StartsAt != nil || f.slots.EndsAt != nil {
		var err error
		if overtime, err = booking.IsOvertime(ctx, env, startsAt, endsAt); err != nil {
			return nil, err
		}
	}
	params := booking.RescheduleAppointmentInput{ID: appt.ID, StartsAt: f.slots.StartsAt, EndsAt: f.slots.EndsAt, Overtime: overtime}
	if f.staffID != uuid.Nil {
		params.StaffID = idPtr(f.staffID)
	}
	if reason := strings.TrimSpace(f.slots.Reason); reason != "" {
		params.Reason = &reason
	}
	summary := "改约：" + f.customerName() + " " + clock(appt.StartsAt.Time) + " 改到 " + clock(startsAt) + "（" + f.staffName + "）"
	return f.draft(ctx, env, registry, "reschedule_appointment", params, summary+overtimeMark(overtime))
}

// resolveAppointment 找要改的那个预约：给了编号只认它；否则在这位顾客还没到的预约里找，员工说了原来那天就只看那天的。
// 只看待确认、已确认的顾客预约，发型师只看自己的。
func (f *apptFill) resolveAppointment(ctx context.Context, env ops.Env) error {
	ref := f.slots.Appointment
	if ref.ID != nil {
		row, err := env.Q.GetAppointment(ctx, dbgen.GetAppointmentParams{StoreID: env.Caller.StoreID, ID: *ref.ID})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if err != nil || !changeable(env, row) {
			return &ops.ToolError{Messages: []string{"appointment.id 不是本店能改约的预约；不确定就不要填编号，填顾客和原来那天"}}
		}
		rows, err := env.Q.GetCustomers(ctx, dbgen.GetCustomersParams{StoreID: env.Caller.StoreID, Ids: []uuid.UUID{*row.CustomerID}})
		if err != nil {
			return err
		}
		if rows = visibleCustomers(env.Caller, rows); len(rows) == 0 {
			return &ops.ToolError{Messages: []string{"appointment.id 不是本店能改约的预约；不确定就不要填编号，填顾客和原来那天"}}
		}
		f.appt, f.customer = &row, &rows[0]
		return nil
	}
	if f.slots.Customer == nil {
		f.miss("customer", "改哪位顾客的预约？")
		return nil
	}
	customer, err := f.customerSlot(ctx, env, f.slots.Customer, "可以说手机号。")
	if err != nil || customer == nil {
		return err
	}
	f.customer = customer
	rows, err := env.Q.ListCustomerAppointments(ctx, dbgen.ListCustomerAppointmentsParams{
		StoreID: env.Caller.StoreID, CustomerID: &customer.ID, Now: pgtype.Timestamptz{Time: env.Now, Valid: true}, RowLimit: maxUpcoming,
	})
	if err != nil {
		return err
	}
	// on 是营业日：营业日过了午夜才结束的店，凌晨的预约算前一天。
	days, err := appointmentBusinessDays(ctx, env, rows, ref.On)
	if err != nil {
		return err
	}
	var found []dbgen.Appointment
	for i, row := range rows {
		if changeable(env, row) && (ref.On == nil || days[i].Format(settings.DateLayout) == *ref.On) {
			found = append(found, row)
		}
	}
	switch len(found) {
	case 0:
		when := "还没到的预约"
		if ref.On != nil {
			when = *ref.On + "的预约"
		}
		f.miss("appointment", "没找到"+f.customerName()+when+"，是哪一天的？")
	case 1:
		f.appt = &found[0]
		ref.ID = idPtr(found[0].ID)
	default:
		cands, err := f.appointmentCandidates(ctx, env, found)
		if err != nil {
			return err
		}
		f.addQuestionField("appointment", ref.Text, "改哪一个预约？", cands)
	}
	return nil
}

// changeable 说这条能不能改约：本店顾客预约、待确认或已确认、在调用者的员工范围里。
func changeable(env ops.Env, row dbgen.Appointment) bool {
	return row.Kind == booking.KindAppointment && row.CustomerID != nil &&
		(row.Status == booking.StatusPending || row.Status == booking.StatusConfirmed) && booking.InStaffScope(env, row.StaffID)
}

// appointmentCandidates 把几个预约做成候选：「12月13日 15:00 阿峰」，补充是项目。
func (f *apptFill) appointmentCandidates(ctx context.Context, env ops.Env, rows []dbgen.Appointment) ([]candidate, error) {
	ids := make([]uuid.UUID, len(rows))
	staffIDs := make([]uuid.UUID, len(rows))
	for i, row := range rows {
		ids[i], staffIDs[i] = row.ID, row.StaffID
	}
	staffRows, err := env.Q.ListSlotStaff(ctx, dbgen.ListSlotStaffParams{StoreID: env.Caller.StoreID, Ids: staffIDs})
	if err != nil {
		return nil, err
	}
	names := map[uuid.UUID]string{}
	for _, row := range staffRows {
		names[row.ID] = row.Name
	}
	itemRows, err := env.Q.ListAppointmentItems(ctx, dbgen.ListAppointmentItemsParams{StoreID: env.Caller.StoreID, AppointmentIds: ids})
	if err != nil {
		return nil, err
	}
	items := map[uuid.UUID][]string{}
	for _, row := range itemRows {
		items[row.AppointmentID] = append(items[row.AppointmentID], row.Name)
	}
	out := make([]candidate, len(rows))
	for i, row := range rows {
		out[i] = candidate{id: row.ID, label: clock(row.StartsAt.Time) + " " + names[row.StaffID], hint: strings.Join(items[row.ID], "、")}
	}
	return out, nil
}

// conflict 查员工那段时间有没有被占，被占返回 conflict 结果。员工不在调用者范围里时不查，起草时按原来的规则报错。
func (f *apptFill) conflict(ctx context.Context, env ops.Env, customerID uuid.UUID, startsAt, endsAt time.Time, exclude *uuid.UUID) (*FillResult, error) {
	staffID := f.staffID
	if staffID == uuid.Nil {
		staffID = f.appt.StaffID
	}
	if !booking.InStaffScope(env, staffID) {
		return nil, nil
	}
	c, err := booking.FindSlotConflict(ctx, env, staffID, customerID, startsAt, endsAt, exclude)
	if err != nil || c == nil {
		return nil, err
	}
	detail := conflictDetail(f.staffName, c)
	return &FillResult{Status: StatusConflict, Fields: []string{"starts_at", "staff"}, Detail: detail, Ask: detail + "，换个时间还是换人？"}, nil
}

// cancel 解析取消预约槽位：找要取消的预约并校验取消原因枚举，起草 cancel_appointment。
func (f *apptFill) cancel(ctx context.Context, env ops.Env, registry *ops.Registry) (*FillResult, error) {
	if f.slots.Appointment == nil {
		f.slots.Appointment = &slotfill.AppointmentRef{Text: "预约"}
	}
	if err := f.resolveAppointment(ctx, env); err != nil {
		return nil, err
	}
	reason := strings.TrimSpace(f.slots.CancelReason)
	if reason == "" {
		reason = strings.TrimSpace(f.slots.Reason)
	}
	switch reason {
	case booking.CancelReasonCustomer, booking.CancelReasonStore, booking.CancelReasonReschedule, booking.CancelReasonOther:
	case "":
		f.miss("cancel_reason", "取消原因是什么（顾客取消、门店取消、改约还是其他）？")
	default:
		return nil, &ops.ToolError{Messages: []string{"取消原因只能是：顾客取消、门店取消、改约、其他"}}
	}
	note := strings.TrimSpace(f.slots.Note)
	if reason == booking.CancelReasonOther && note == "" {
		f.miss("note", "取消原因选了其他，请补充一句说明。")
	}
	if out, err := f.unresolved(slotfill.OpFillAppointment, f.slots); out != nil || err != nil {
		return out, err
	}
	params := booking.CancelAppointmentInput{ID: f.appt.ID, Reason: reason}
	if note != "" {
		params.Note = &note
	}
	summary := "取消预约：" + f.customerName() + " " + clock(f.appt.StartsAt.Time) + "（" + reason + "）"
	return f.draft(ctx, env, registry, "cancel_appointment", params, summary)
}

// overtimeMark 在摘要末尾写明这是加班，店员确认前看得到。
func overtimeMark(overtime bool) string {
	if overtime {
		return "，加班"
	}
	return ""
}

// draft 用解析好的参数起草或交由直接执行器处理；摘要员工给了就用员工的。
func (f *apptFill) draft(ctx context.Context, env ops.Env, registry *ops.Registry, operation string, params any, summary string) (*FillResult, error) {
	return finishDraftOrDirect(ctx, env, registry, operation, params, f.slots.Utterance, pickSummary(f.slots.Summary, summary))
}

// customerName 是摘要和问话里的顾客：新客、档案上的名字，没留名的写「未留名顾客」。
func (f *apptFill) customerName() string {
	switch {
	case f.slots.NewCustomer != nil:
		return "新客" + f.slots.NewCustomer.Name
	case f.customer != nil && f.customer.Name != nil && *f.customer.Name != "":
		return *f.customer.Name
	default:
		return "未留名顾客"
	}
}

// clock 是摘要和候选里的时刻：门店时区的「12月13日 15:00」。
func clock(t time.Time) string { return t.In(settings.Location).Format("1月2日 15:04") }

// span 是「12月13日 15:00–16:00」。
func span(from, to time.Time) string {
	return clock(from) + "–" + to.In(settings.Location).Format("15:04")
}

// apptItemPath 是预约卡片和结果里第 i 个项目的路径。
func apptItemPath(i int) string { return "items[" + strconv.Itoa(i) + "]" }

func bindAppointment(s *slotfill.AppointmentSlots, t *slotfill.Targets) {
	t.Ref("customer", "customer_id", s.Customer)
	t.Ref("staff", "staff_id", s.Staff)
	if s.Appointment != nil {
		t.ID("appointment", "appointment_id", &s.Appointment.ID)
	}
	for i := range s.Items {
		t.Ref(apptItemPath(i), "", &s.Items[i])
	}
}
