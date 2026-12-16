package booking

import (
	"context"
	"encoding/json"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/inboxevent"
	"github.com/wzhlinhai/salon/backend/internal/ops"
)

func appointmentSubject(id uuid.UUID) inboxevent.Subject {
	return inboxevent.Subject{Kind: inboxevent.SubjectAppointment, ID: id}
}

// emitAppointmentSelfBooked 在顾客自助预约事务内向门店收件箱写入 appointment_self_booked 事件，
// 仅含结构化编号与时间，不含顾客姓名、手机号或备注原文，提交后叫醒 worker。
func emitAppointmentSelfBooked(ctx context.Context, env ops.Env, row dbgen.Appointment) error {
	inbox, err := inboxevent.EnsureInbox(ctx, env.Q, env.Caller.StoreID, nil)
	if err != nil {
		return err
	}
	payload := map[string]any{
		"appointment_id": row.ID,
		"staff_id":       row.StaffID,
		"starts_at":      row.StartsAt.Time,
		"ends_at":        row.EndsAt.Time,
		"created_at":     env.Now,
	}
	if row.CustomerID != nil {
		payload["customer_id"] = *row.CustomerID
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	emitted, err := inboxevent.Emit(ctx, env.Q, env.Now, inboxevent.EmitInput{
		TenantID:  env.Caller.TenantID,
		StoreID:   env.Caller.StoreID,
		InboxID:   inbox.ID,
		Kind:      inboxevent.EventAppointmentSelfBooked,
		SourceKey: "appointment_self_booked:" + row.ID.String(),
		Subject:   appointmentSubject(row.ID),
		Payload:   body,
	})
	if err != nil {
		return err
	}
	if emitted {
		env.AfterCommit(inboxevent.Wake)
	}
	return nil
}

// resolveAppointmentSubject 在预约确认、取消、完成或爽约时撤回相关未处理提醒、交办和跟进。
func resolveAppointmentSubject(ctx context.Context, env ops.Env, id uuid.UUID) error {
	return inboxevent.ResolveSubject(ctx, env.Q, env.Now, env.Caller.StoreID, appointmentSubject(id))
}
