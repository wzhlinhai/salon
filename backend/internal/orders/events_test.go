package orders_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/settings"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

func TestWalkinClashEmitsEventAndCheckoutResolvesOrderSubject(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	s.SetNow(time.Date(2026, 6, 12, 14, 0, 0, 0, settings.Location))

	item := s.walkinItem(120)
	other := id(s.call("create_customer", map[string]any{"name": "顾客乙", "phone": "13800000002"}, 200)["customer"].(map[string]any)["id"])
	at := func(clock string) time.Time {
		parsed, err := time.ParseInLocation(settings.DateLayout+" 15:04", "2026-06-12 "+clock, settings.Location)
		if err != nil {
			t.Fatal(err)
		}
		return parsed
	}

	apptID := id(s.call("create_appointment", map[string]any{
		"customer_id": other, "staff_id": s.employee, "starts_at": at("15:00"), "ends_at": at("15:30"),
	}, 200)["id"])

	// 开单服务 120 分钟（14:00-16:00），与 15:00 预约冲突，应自动写入 booking_clash_detected 事件。
	order := s.walkinOrder(s.customer, s.employee, item)
	orderID := id(order["id"])

	foundClash := false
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
			if ev.Kind == storeai.EventBookingClashDetected && ev.SubjectKind != nil && *ev.SubjectKind == storeai.SubjectAppointment && ev.SubjectID != nil && *ev.SubjectID == apptID {
				foundClash = true
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !foundClash {
		t.Fatalf("expected booking_clash_detected event for appointment %s", apptID)
	}

	// 放一条关于该挂单的提醒，结账时应经 ResolveSubject 自动撤回。
	var remID uuid.UUID
	if err := db.InTenant(ctx, s.Pool, s.Res.TenantID, func(q *dbgen.Queries) error {
		rem, err := storeai.PutReminder(ctx, q, s.Now(), storeai.PutReminderInput{
			StoreID: s.Res.StoreID, RecipientID: s.Res.OwnerID, Tier: "now",
			Subject: storeai.Subject{Kind: storeai.SubjectOrder, ID: orderID}, Body: "挂单未结提醒",
		})
		if err != nil {
			return err
		}
		remID = rem.ID
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	s.call("checkout_orders", map[string]any{
		"orders": []map[string]any{{
			"order_id": orderID,
			"payments": []map[string]any{{"method": "cash", "amount": order["net"].(string)}},
		}},
	}, 200)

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
		t.Fatalf("after checkout_orders, order reminder status = %q, want withdrawn", status)
	}
}
