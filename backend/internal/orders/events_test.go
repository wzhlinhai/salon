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

func TestSetOrderItemStaffAndMergeOrdersEmitBookingClashesAndResolveMergedReminders(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	s.SetNow(time.Date(2026, 6, 12, 14, 0, 0, 0, settings.Location))

	stylistB, _ := s.Hire("发型师B", "003", "stylistb")
	s.call("update_staff", map[string]any{"staff_id": stylistB, "name": "发型师B", "number": "003", "level_id": s.level, "position_id": nil}, 200)
	other := id(s.call("create_customer", map[string]any{"name": "顾客乙", "phone": "13800000002"}, 200)["customer"].(map[string]any)["id"])
	item60 := s.walkinItem(60)
	at := func(clock string) time.Time {
		parsed, err := time.ParseInLocation(settings.DateLayout+" 15:04", "2026-06-12 "+clock, settings.Location)
		if err != nil {
			t.Fatal(err)
		}
		return parsed
	}

	hasClashFor := func(apptID uuid.UUID) bool {
		t.Helper()
		found := false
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
					found = true
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return found
	}

	// 1) 挂单原本给 s.employee（无预约冲突），改派给 14:30 有预约的 stylistB 后必须发出 booking_clash_detected。
	apptB := id(s.call("create_appointment", map[string]any{
		"customer_id": other, "staff_id": stylistB, "starts_at": at("14:30"), "ends_at": at("15:00"),
	}, 200)["id"])
	orderA := s.walkinOrder(s.customer, s.employee, item60)
	if hasClashFor(apptB) {
		t.Fatal("unexpected booking clash before switching stylist")
	}
	orderAItemID := id(orderA["items"].([]any)[0].(map[string]any)["id"])
	s.call("set_order_item_staff", map[string]any{
		"order_id":      orderA["id"],
		"order_item_id": orderAItemID,
		"staff":         []any{map[string]any{"slot": 1, "staff_id": stylistB}},
	}, 200)
	if !hasClashFor(apptB) {
		t.Fatalf("expected booking_clash_detected after set_order_item_staff for appointment %s", apptB)
	}

	// 2) 两张各自 60 分钟的挂单（14:00-15:00）都不与 15:30 预约冲突，合并后总时长延至 16:00 产生冲突并应发出事件；
	//    同时并入单上原有的未处理提醒应随合并自动撤回。
	apptMerge := id(s.call("create_appointment", map[string]any{
		"customer_id": other, "staff_id": s.employee, "starts_at": at("15:30"), "ends_at": at("16:00"),
	}, 200)["id"])
	kept := s.walkinOrder(s.customer, s.employee, item60)
	merged := s.walkinOrder(s.customer, s.employee, item60)
	mergedID := id(merged["id"])
	if hasClashFor(apptMerge) {
		t.Fatal("unexpected booking clash before merge_orders")
	}

	var mergedRemID uuid.UUID
	if err := db.InTenant(ctx, s.Pool, s.Res.TenantID, func(q *dbgen.Queries) error {
		rem, err := storeai.PutReminder(ctx, q, s.Now(), storeai.PutReminderInput{
			StoreID: s.Res.StoreID, RecipientID: s.Res.OwnerID, Tier: "now",
			Subject: storeai.Subject{Kind: storeai.SubjectOrder, ID: mergedID}, Body: "待合并挂单提醒",
		})
		if err != nil {
			return err
		}
		mergedRemID = rem.ID
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	s.call("merge_orders", map[string]any{
		"order_id":         kept["id"],
		"merged_order_ids": []any{mergedID},
	}, 200)

	if !hasClashFor(apptMerge) {
		t.Fatalf("expected booking_clash_detected after merge_orders for appointment %s", apptMerge)
	}
	var mergedRemStatus string
	if err := db.InTenant(ctx, s.Pool, s.Res.TenantID, func(q *dbgen.Queries) error {
		row, err := q.GetOutboxByID(ctx, dbgen.GetOutboxByIDParams{StoreID: s.Res.StoreID, ID: mergedRemID})
		if err != nil {
			return err
		}
		mergedRemStatus = row.Status
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if mergedRemStatus != "withdrawn" {
		t.Fatalf("after merge_orders, merged order reminder status = %q, want withdrawn", mergedRemStatus)
	}
}
