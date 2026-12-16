package orders

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/inboxevent"
	"github.com/wzhlinhai/salon/backend/internal/ops"
)

func orderSubject(id uuid.UUID) inboxevent.Subject {
	return inboxevent.Subject{Kind: inboxevent.SubjectOrder, ID: id}
}

// emitBookingClashes 在挂单产生预约/私约冲突时向门店收件箱写入 booking_clash_detected 事件，
// 仅含结构化编号与时间，提交后叫醒 worker。
func emitBookingClashes(ctx context.Context, env ops.Env, order *Order) error {
	if order == nil || order.Backfill || len(order.BookingConflicts) == 0 {
		return nil
	}
	inbox, err := inboxevent.EnsureInbox(ctx, env.Q, env.Caller.StoreID, nil)
	if err != nil {
		return err
	}
	anyEmitted := false
	for _, c := range order.BookingConflicts {
		body, err := json.Marshal(map[string]any{
			"order_id":       order.ID,
			"appointment_id": c.AppointmentID,
			"kind":           c.Kind,
			"staff_id":       c.Staff.ID,
			"starts_at":      c.StartsAt,
			"ends_at":        c.EndsAt,
			"occupied_until": c.OccupiedUntil,
		})
		if err != nil {
			return err
		}
		emitted, err := inboxevent.Emit(ctx, env.Q, env.Now, inboxevent.EmitInput{
			TenantID:  env.Caller.TenantID,
			StoreID:   env.Caller.StoreID,
			InboxID:   inbox.ID,
			Kind:      inboxevent.EventBookingClashDetected,
			SourceKey: fmt.Sprintf("booking_clash:%s:%s:%d", order.ID, c.AppointmentID, c.OccupiedUntil.Unix()),
			Subject:   inboxevent.Subject{Kind: inboxevent.SubjectAppointment, ID: c.AppointmentID},
			Payload:   body,
		})
		if err != nil {
			return err
		}
		if emitted {
			anyEmitted = true
		}
	}
	if anyEmitted {
		env.AfterCommit(inboxevent.Wake)
	}
	return nil
}

// resolveOrderSubject 在单据结账时撤回该单相关的未处理提醒、交办和跟进。
func resolveOrderSubject(ctx context.Context, env ops.Env, orderID uuid.UUID) error {
	return inboxevent.ResolveSubject(ctx, env.Q, env.Now, env.Caller.StoreID, orderSubject(orderID))
}
