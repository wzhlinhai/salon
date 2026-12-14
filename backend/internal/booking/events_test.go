package booking_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/booking"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

func TestSelfBookingEmitsEventAndLifecycleResolvesSubject(t *testing.T) {
	s := openBooking(t)
	ctx := context.Background()

	// 允许发型师接受顾客自助预约。
	s.call("update_staff", map[string]any{"staff_id": s.staff, "name": "发型师甲", "number": "002", "self_bookable": true}, 200)

	note := "不要剪太短"
	var appt *booking.Appointment
	if err := db.InTenant(ctx, s.Pool, s.Res.TenantID, func(q *dbgen.Queries) error {
		env := ops.Env{
			Q: q, Now: s.Now(),
			Caller: ops.Caller{TenantID: s.Res.TenantID, StoreID: s.Res.StoreID, CustomerID: &s.customer},
		}
		var err error
		appt, err = booking.CreateSelfAppointment(ctx, env, s.customer, s.staff, s.at(0, "14:00"), []uuid.UUID{s.item}, &note)
		return err
	}); err != nil {
		t.Fatalf("CreateSelfAppointment failed: %v", err)
	}

	// 验证门店收件箱写入了 appointment_self_booked 事件且不含备注原文和顾客姓名。
	var kind string
	var payloadRaw []byte
	if err := db.InTenant(ctx, s.Pool, s.Res.TenantID, func(q *dbgen.Queries) error {
		inbox, err := storeai.EnsureInbox(ctx, q, s.Res.StoreID, nil)
		if err != nil {
			return err
		}
		events, err := q.ListInboxEvents(ctx, inbox.ID)
		if err != nil {
			return err
		}
		for _, ev := range events {
			if ev.Kind == storeai.EventAppointmentSelfBooked && ev.SubjectID != nil && *ev.SubjectID == appt.ID {
				kind = ev.Kind
				payloadRaw = ev.Payload
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if kind != storeai.EventAppointmentSelfBooked {
		t.Fatalf("expected appointment_self_booked event for %s, got %q", appt.ID, kind)
	}
	var payload map[string]any
	if err := json.Unmarshal(payloadRaw, &payload); err != nil {
		t.Fatal(err)
	}
	if payload["note"] != nil || payload["customer_name"] != nil || payload["phone"] != nil {
		t.Fatalf("self booking event leaked free-text or PII: %s", string(payloadRaw))
	}

	// 放一条关于此预约的提醒，确认预约时应经 ResolveSubject 自动撤回。
	subject := storeai.Subject{Kind: storeai.SubjectAppointment, ID: appt.ID}
	putReminder := func(sub storeai.Subject) uuid.UUID {
		var remID uuid.UUID
		if err := db.InTenant(ctx, s.Pool, s.Res.TenantID, func(q *dbgen.Queries) error {
			rem, err := storeai.PutReminder(ctx, q, s.Now(), storeai.PutReminderInput{
				StoreID: s.Res.StoreID, RecipientID: s.Res.OwnerID, Tier: "now",
				Subject: sub, Body: "预约待处理提醒",
			})
			if err != nil {
				return err
			}
			remID = rem.ID
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return remID
	}
	assertWithdrawn := func(remID uuid.UUID, opName string) {
		t.Helper()
		var status string
		if err := db.InTenant(ctx, s.Pool, s.Res.TenantID, func(q *dbgen.Queries) error {
			row, err := q.GetOutboxByID(ctx, dbgen.GetOutboxByIDParams{StoreID: s.Res.StoreID, ID: remID})
			if err != nil {
				return err
			}
			status = row.Status
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if status != "withdrawn" {
			t.Fatalf("after %s, reminder status = %q, want withdrawn", opName, status)
		}
	}

	remConfirm := putReminder(subject)
	s.call("confirm_appointment", map[string]any{"id": appt.ID}, 200)
	assertWithdrawn(remConfirm, "confirm_appointment")

	// 完成预约也撤回提醒。
	remComplete := putReminder(subject)
	s.call("complete_appointment", map[string]any{"id": appt.ID}, 200)
	assertWithdrawn(remComplete, "complete_appointment")

	// 取消预约和爽约同样撤回提醒。
	a2 := id(s.booked(map[string]any{"staff_id": s.staff, "starts_at": s.at(0, "15:00"), "ends_at": s.at(0, "15:45")})["id"])
	remCancel := putReminder(storeai.Subject{Kind: storeai.SubjectAppointment, ID: a2})
	s.call("cancel_appointment", map[string]any{"id": a2, "reason": "顾客取消"}, 200)
	assertWithdrawn(remCancel, "cancel_appointment")

	a3 := id(s.booked(map[string]any{"staff_id": s.staff, "starts_at": s.at(0, "16:00"), "ends_at": s.at(0, "16:45")})["id"])
	remNoShow := putReminder(storeai.Subject{Kind: storeai.SubjectAppointment, ID: a3})
	s.SetNow(s.at(0, "16:35"))
	s.call("mark_no_show", map[string]any{"id": a3}, 200)
	assertWithdrawn(remNoShow, "mark_no_show")
}
