package filler

import (
	"context"
	"errors"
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

type blockFill struct {
	outcome
	slots slotfill.BlockSlots

	staffID   uuid.UUID
	staffName string
	block     *dbgen.Appointment
}

func cloneBlockSlots(in slotfill.BlockSlots) slotfill.BlockSlots {
	out := in
	if in.Staff != nil {
		s := *in.Staff
		out.Staff = &s
	}
	if in.Block != nil {
		b := *in.Block
		out.Block = &b
	}
	return out
}

func (f *blockFill) card() slotfill.FillCard {
	slots := f.slots
	return slotfill.FillCard{Op: slotfill.OpFillBlock, Block: &slots}
}

// fillBlock 解析私约占位登记和取消槽位：登记前检查时段冲突，全部确定后在员工对话里交由直接执行器（ADR-0014），否则起草。
func fillBlock(ctx context.Context, env ops.Env, registry *ops.Registry, in slotfill.BlockSlots) (*FillResult, error) {
	action := in.Action
	if action == "" {
		if in.Block != nil {
			action = "cancel"
		} else {
			action = "create"
		}
	}
	f := &blockFill{slots: cloneBlockSlots(in)}
	f.slots.Action = action
	switch action {
	case "create":
		return f.create(ctx, env, registry)
	case "cancel":
		return f.cancel(ctx, env, registry)
	default:
		return nil, &ops.ToolError{Messages: []string{"action 只能是 create 或 cancel"}}
	}
}

func (f *blockFill) create(ctx context.Context, env ops.Env, registry *ops.Registry) (*FillResult, error) {
	if f.slots.Staff == nil {
		f.miss("staff", "给哪位员工登记私约占位？")
	} else {
		got, err := f.staffSlot(ctx, env, f.slots.Staff, "staff")
		if err != nil {
			return nil, err
		}
		if got != nil {
			f.staffID, f.staffName = got.id, got.label
		}
	}
	if f.slots.StartsAt == nil {
		f.miss("starts_at", "占位从几点开始？")
	}
	if f.slots.EndsAt == nil {
		f.miss("ends_at", "占位到几点结束？")
	}
	if out := f.unresolved(f.card()); out != nil {
		return out, nil
	}
	startsAt, endsAt := *f.slots.StartsAt, *f.slots.EndsAt
	if booking.InStaffScope(env, f.staffID) {
		c, err := booking.FindSlotConflict(ctx, env, f.staffID, uuid.Nil, startsAt, endsAt, nil)
		if err != nil {
			return nil, err
		}
		if c != nil {
			var detail string
			switch c.Kind {
			case booking.ConflictWalkin:
				detail = f.staffName + "那时在服务到店顾客，预计 " + c.EndsAt.In(settings.Location).Format("15:04") + " 结束"
			case booking.KindBlock:
				detail = f.staffName + " " + span(c.StartsAt, c.EndsAt) + " 已有私约占位"
			default:
				detail = f.staffName + " " + span(c.StartsAt, c.EndsAt) + " 已有预约"
			}
			return &FillResult{Status: StatusConflict, Fields: []string{"starts_at", "ends_at", "staff"}, Detail: detail, Ask: detail + "，换个时间吗？"}, nil
		}
	}
	params := booking.CreateBlockInput{StaffID: f.staffID, StartsAt: startsAt, EndsAt: endsAt}
	if note := strings.TrimSpace(f.slots.Note); note != "" {
		params.Note = &note
	}
	summary := "私约占位：" + f.staffName + " " + span(startsAt, endsAt)
	if f.slots.Summary != "" {
		summary = f.slots.Summary
	}
	return finishDraftOrDirect(ctx, env, registry, "create_block", params, f.slots.Utterance, summary)
}

func (f *blockFill) cancel(ctx context.Context, env ops.Env, registry *ops.Registry) (*FillResult, error) {
	if f.slots.Block == nil {
		f.slots.Block = &slotfill.AppointmentRef{Text: "私约占位"}
	}
	if err := f.resolveBlock(ctx, env); err != nil {
		return nil, err
	}
	if out := f.unresolved(f.card()); out != nil {
		return out, nil
	}
	if f.staffName == "" {
		rows, err := env.Q.ListSlotStaff(ctx, dbgen.ListSlotStaffParams{StoreID: env.Caller.StoreID, Ids: []uuid.UUID{f.block.StaffID}})
		if err != nil {
			return nil, err
		}
		if len(rows) > 0 {
			f.staffName = rows[0].Name
		}
	}
	params := booking.CancelBlockInput{ID: f.block.ID}
	summary := "取消私约占位：" + f.staffName + " " + span(f.block.StartsAt.Time, f.block.EndsAt.Time)
	if f.slots.Summary != "" {
		summary = f.slots.Summary
	}
	return finishDraftOrDirect(ctx, env, registry, "cancel_block", params, f.slots.Utterance, summary)
}

func (f *blockFill) resolveBlock(ctx context.Context, env ops.Env) error {
	ref := f.slots.Block
	if ref.ID != nil {
		row, err := env.Q.GetAppointment(ctx, dbgen.GetAppointmentParams{StoreID: env.Caller.StoreID, ID: *ref.ID})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if err != nil || row.Kind != booking.KindBlock || row.Status != booking.StatusConfirmed || !booking.InStaffScope(env, row.StaffID) {
			return &ops.ToolError{Messages: []string{"block.id 不是本店能取消的私约占位；不确定就不要填编号，填员工和日期"}}
		}
		f.block = &row
		return nil
	}
	if f.slots.Staff == nil {
		f.miss("staff", "取消哪位员工的私约占位？")
		return nil
	}
	got, err := f.staffSlot(ctx, env, f.slots.Staff, "staff")
	if err != nil || got == nil {
		return err
	}
	f.staffID, f.staffName = got.id, got.label
	fromAt := env.Now.Add(-24 * time.Hour)
	toAt := env.Now.AddDate(0, 0, 31)
	rows, err := env.Q.ListAppointments(ctx, dbgen.ListAppointmentsParams{
		StoreID: env.Caller.StoreID,
		FromAt:  pgtype.Timestamptz{Time: fromAt, Valid: true},
		ToAt:    pgtype.Timestamptz{Time: toAt, Valid: true},
		StaffID: &f.staffID,
	})
	if err != nil {
		return err
	}
	var days []time.Time
	if ref.On != nil && len(rows) > 0 {
		starts := make([]time.Time, len(rows))
		for i, row := range rows {
			starts[i] = row.StartsAt.Time
		}
		if days, err = settings.BusinessDates(ctx, env.Q, env.Caller.StoreID, starts); err != nil {
			return err
		}
	}
	var found []dbgen.Appointment
	for i, row := range rows {
		if row.Kind != booking.KindBlock || row.Status != booking.StatusConfirmed || !booking.InStaffScope(env, row.StaffID) {
			continue
		}
		if row.EndsAt.Time.Before(env.Now) && ref.On == nil {
			continue
		}
		if ref.On != nil && days[i].Format(settings.DateLayout) != *ref.On {
			continue
		}
		found = append(found, row)
	}
	switch len(found) {
	case 0:
		when := "还没结束的私约占位"
		if ref.On != nil {
			when = *ref.On + "的私约占位"
		}
		f.miss("block", "没找到"+f.staffName+when+"，是哪一天的？")
	case 1:
		f.block = &found[0]
		ref.ID = idPtr(found[0].ID)
	default:
		cands := make([]candidate, len(found))
		for i, row := range found {
			hint := ""
			if row.Note != nil {
				hint = *row.Note
			}
			cands[i] = candidate{id: row.ID, label: span(row.StartsAt.Time, row.EndsAt.Time) + " " + f.staffName, hint: hint}
		}
		field := cardField("block", ref.Text, cands)
		field.Question = "取消哪一个私约占位？"
		f.fields = append(f.fields, field)
	}
	return nil
}
