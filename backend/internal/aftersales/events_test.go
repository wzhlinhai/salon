package aftersales_test

import (
	"context"
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

func (f *fixture) storeEvents(kind string) []dbgen.AiInboxEvent {
	f.t.Helper()
	var out []dbgen.AiInboxEvent
	err := db.InTenant(context.Background(), f.Pool, f.Res.TenantID, func(q *dbgen.Queries) error {
		inbox, err := storeai.EnsureInbox(context.Background(), q, f.Res.StoreID, nil)
		if err != nil {
			return err
		}
		events, err := q.ListInboxEvents(context.Background(), inbox.ID)
		for _, event := range events {
			if event.Kind == kind {
				out = append(out, event)
			}
		}
		return err
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return out
}

func eventPayload(t *testing.T, event dbgen.AiInboxEvent) map[string]any {
	t.Helper()
	var payload map[string]any
	if err := json.Unmarshal(event.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	return payload
}

func payloadKeys(payload map[string]any) []string {
	keys := make([]string, 0, len(payload))
	for key := range payload {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// wantAftersaleEvent 断言一条售后单事件的来源键、对象和只含编号与结构化字段的 payload。
func (f *fixture) wantAftersaleEvent(event dbgen.AiInboxEvent, sourcePrefix string, aftersaleID, orderID uuid.UUID, typ, status string) map[string]any {
	f.t.Helper()
	if event.SourceKey != sourcePrefix+aftersaleID.String() || event.SubjectKind == nil || *event.SubjectKind != storeai.SubjectAftersale || event.SubjectID == nil || *event.SubjectID != aftersaleID {
		f.t.Fatalf("event = %+v", event)
	}
	payload := eventPayload(f.t, event)
	want := []string{"aftersale_id", "created_by", "order_business_date", "order_id", "service_staff_ids", "status", "type"}
	if got := payloadKeys(payload); strings.Join(got, ",") != strings.Join(want, ",") {
		f.t.Fatalf("payload keys = %v", got)
	}
	staffIDs, _ := payload["service_staff_ids"].([]any)
	if payload["aftersale_id"] != aftersaleID.String() || payload["order_id"] != orderID.String() || payload["type"] != typ || payload["status"] != status ||
		payload["order_business_date"] != "2026-10-01" || payload["created_by"] != f.Res.OwnerID.String() ||
		len(staffIDs) != 1 || staffIDs[0] != f.employee.String() {
		f.t.Fatalf("payload = %v", payload)
	}
	return payload
}

func TestAftersaleCreatedEmitsStructuredEvent(t *testing.T) {
	f := open(t)
	f.now("2026-10-01", 12)
	order := f.paidOrder(payment("cash", "100"))
	f.now("2026-10-02", 12)
	reason := "顾客说请打 13900001111 约返工"
	created := f.create(id(order["id"]), "redo", reason)
	events := f.storeEvents(storeai.EventAftersaleCreated)
	if len(events) != 1 {
		t.Fatalf("events = %+v", events)
	}
	f.wantAftersaleEvent(events[0], "aftersale_created:", id(created["id"]), id(order["id"]), "redo", "pending")
	raw := string(events[0].Payload)
	for _, secret := range []string{reason, "13900001111", "13800000001", "顾客"} {
		if strings.Contains(raw, secret) {
			t.Fatalf("payload leaks %q: %s", secret, raw)
		}
	}
	// 来源键格式由 wantAftersaleEvent 的断言守住；这里只确认同一来源键再写一次不新增。
	err := db.InTenant(context.Background(), f.Pool, f.Res.TenantID, func(q *dbgen.Queries) error {
		inbox, err := storeai.EnsureInbox(context.Background(), q, f.Res.StoreID, nil)
		if err != nil {
			return err
		}
		fresh, err := storeai.Emit(context.Background(), q, f.Now(), storeai.EmitInput{
			TenantID: f.Res.TenantID, StoreID: f.Res.StoreID, InboxID: inbox.ID, Kind: storeai.EventAftersaleCreated,
			SourceKey: "aftersale_created:" + created["id"].(string), Subject: storeai.Subject{Kind: storeai.SubjectAftersale, ID: id(created["id"])},
			Payload: json.RawMessage(`{}`),
		})
		if fresh {
			t.Fatal("duplicate source_key was written")
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := len(f.storeEvents(storeai.EventAftersaleCreated)); got != 1 {
		t.Fatalf("events = %d", got)
	}
}

func TestAftersaleResolvedEmitsAndCancelsOpenWork(t *testing.T) {
	for _, tc := range []struct {
		name, typ, status string
		resolve           func(f *fixture, aftersaleID uuid.UUID)
	}{
		{"approve", "repair", "approved", func(f *fixture, aftersaleID uuid.UUID) { f.approve(aftersaleID, nil) }},
		{"reject", "redo", "rejected", func(f *fixture, aftersaleID uuid.UUID) { f.reject(aftersaleID, nil) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := open(t)
			f.now("2026-10-01", 12)
			order := f.paidOrder(payment("cash", "100"))
			f.now("2026-10-02", 12)
			created := f.create(id(order["id"]), tc.typ, "原因")
			aftersaleID := id(created["id"])
			subject := storeai.Subject{Kind: storeai.SubjectAftersale, ID: aftersaleID}
			var request dbgen.AiRequest
			ctx := context.Background()
			err := db.InTenant(ctx, f.Pool, f.Res.TenantID, func(q *dbgen.Queries) error {
				inbox, err := storeai.EnsureInbox(ctx, q, f.Res.StoreID, nil)
				if err != nil {
					return err
				}
				if request, err = storeai.CreateRequest(ctx, q, f.Now(), storeai.CreateRequestInput{StoreID: f.Res.StoreID, ToStaffID: f.employee, Kind: "inform", Subject: subject}); err != nil {
					return err
				}
				if _, err = storeai.ScheduleFollowUp(ctx, q, f.Now(), inbox, subject, f.Now().Add(30*time.Minute), json.RawMessage(`{}`)); err != nil {
					return err
				}
				_, err = storeai.PutReminder(ctx, q, f.Now(), storeai.PutReminderInput{StoreID: f.Res.StoreID, RecipientID: f.employee, Tier: "daily", Subject: subject, Body: "测试提醒"})
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			tc.resolve(f, aftersaleID)
			events := f.storeEvents(storeai.EventAftersaleResolved)
			if len(events) != 1 {
				t.Fatalf("events = %+v", events)
			}
			f.wantAftersaleEvent(events[0], "aftersale_resolved:", aftersaleID, id(order["id"]), tc.typ, tc.status)
			err = db.InTenant(ctx, f.Pool, f.Res.TenantID, func(q *dbgen.Queries) error {
				got, err := q.GetRequest(ctx, request.ID)
				if err != nil {
					return err
				}
				if got.Status != "cancelled" {
					t.Fatalf("request = %+v", got)
				}
				inbox, err := storeai.EnsureInbox(ctx, q, f.Res.StoreID, nil)
				if err != nil {
					return err
				}
				timers, err := q.ListTimers(ctx, inbox.ID)
				if err != nil {
					return err
				}
				for _, timer := range timers {
					if timer.SubjectID != nil && *timer.SubjectID == aftersaleID && timer.Status != "cancelled" {
						t.Fatalf("timer = %+v", timer)
					}
				}
				rows, err := q.ListOutboxForRecipient(ctx, dbgen.ListOutboxForRecipientParams{StoreID: f.Res.StoreID, RecipientID: f.employee})
				if err != nil {
					return err
				}
				for _, row := range rows {
					if row.SubjectID == aftersaleID && row.Status != "withdrawn" {
						t.Fatalf("reminder = %+v", row)
					}
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestAftersaleEventsLeaveNothingWhenOperationFails(t *testing.T) {
	f := open(t)
	f.now("2026-10-01", 12)
	order := f.paidOrder(payment("cash", "100"))
	f.now("2026-10-02", 12)
	// 校验失败的创建不写事件。
	f.refused(f.MustCaller(f.Owner), "create_aftersale", map[string]any{"order_id": order["id"], "type": "repair", "reason": "  "}, 409, "请填写售后原因")
	pending := f.create(id(order["id"]), "repair", "先建一张")
	rejected := f.create(id(order["id"]), "redo", "再建一张")
	f.reject(id(rejected["id"]), nil)
	f.refused(f.MustCaller(f.Owner), "approve_aftersale", map[string]any{"id": rejected["id"]}, 409, "售后单已拒绝")
	f.refused(f.MustCaller(f.Owner), "reject_aftersale", map[string]any{"id": rejected["id"]}, 409, "售后单已拒绝")
	if got := len(f.storeEvents(storeai.EventAftersaleResolved)); got != 1 {
		t.Fatalf("resolved events = %d", got)
	}
	if got := len(f.storeEvents(storeai.EventAftersaleCreated)); got != 2 {
		t.Fatalf("created events = %d", got)
	}

	// 事件写入失败时，售后单的创建、审批和拒绝一起回滚：事件和售后单在同一事务里。
	ctx := context.Background()
	if _, err := f.Pool.Exec(ctx, `CREATE OR REPLACE FUNCTION aftersale_fail_event() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.kind LIKE 'aftersale_%' THEN
        RAISE EXCEPTION 'forced aftersale event failure';
    END IF;
    RETURN NEW;
END $$;`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Pool.Exec(ctx, `CREATE TRIGGER aftersale_fail_event BEFORE INSERT ON ai_inbox_events FOR EACH ROW EXECUTE FUNCTION aftersale_fail_event()`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = f.Pool.Exec(context.Background(), `DROP TRIGGER IF EXISTS aftersale_fail_event ON ai_inbox_events`)
		_, _ = f.Pool.Exec(context.Background(), `DROP FUNCTION IF EXISTS aftersale_fail_event()`)
	})
	tables := []string{"aftersales", "aftersale_events", "aftersale_refunds", "performance_entries", "audit_log", "ai_inbox_events"}
	before := dbtest.Snapshot(t, f.Pool, f.Res.TenantID, tables...)
	caller := f.MustCaller(f.Owner)
	for _, call := range []struct {
		op string
		in map[string]any
	}{
		{"create_aftersale", map[string]any{"order_id": order["id"], "type": "repair", "reason": "事件写不进去"}},
		{"approve_aftersale", map[string]any{"id": pending["id"]}},
		{"reject_aftersale", map[string]any{"id": pending["id"]}},
	} {
		if r := f.HTTP(t, &caller, call.op, call.in); r.Status != http.StatusInternalServerError {
			t.Fatalf("%s = %d %v", call.op, r.Status, r.Body)
		}
		if after := dbtest.Snapshot(t, f.Pool, f.Res.TenantID, tables...); after != before {
			t.Fatalf("%s left partial writes", call.op)
		}
	}
}

func TestAftersaleEventsStayInTheirOwnTenant(t *testing.T) {
	f := open(t)
	other := open(t)
	f.now("2026-10-01", 12)
	order := f.paidOrder(payment("cash", "100"))
	f.now("2026-10-02", 12)
	created := f.create(id(order["id"]), "redo", "原因")
	f.reject(id(created["id"]), nil)
	if got := len(f.storeEvents(storeai.EventAftersaleCreated)) + len(f.storeEvents(storeai.EventAftersaleResolved)); got != 2 {
		t.Fatalf("own events = %d", got)
	}
	if got := len(other.storeEvents(storeai.EventAftersaleCreated)) + len(other.storeEvents(storeai.EventAftersaleResolved)); got != 0 {
		t.Fatalf("other tenant sees %d events", got)
	}
	var visible int
	err := db.InTenant(context.Background(), other.Pool, other.Res.TenantID, func(q *dbgen.Queries) error {
		_, err := q.AftersaleRequestFacts(context.Background(), dbgen.AftersaleRequestFactsParams{StoreID: f.Res.StoreID, ID: id(created["id"])})
		if err == nil {
			visible++
		}
		return nil
	})
	if err != nil || visible != 0 {
		t.Fatalf("other tenant reads aftersale facts: %d %v", visible, err)
	}
}

func TestAftersaleServiceStaffSkipsRemovedLinesAndGoods(t *testing.T) {
	f := open(t)
	removedStaff, _ := f.Hire("已删行员工", "003", "removed")
	goodsStaff, _ := f.Hire("商品行员工", "004", "goods")
	goods := id(f.call("create_item", map[string]any{
		"name": "售后商品", "price": "50.00", "discountable": true, "kind": "goods",
		"labor_fee_amount": nil, "labor_fee_percent": nil,
		"positions":    []any{map[string]any{"position_id": f.position, "required": false}},
		"level_prices": []any{},
	}, 200)["id"])
	f.now("2026-10-01", 12)
	line := func(item uuid.UUID, staff uuid.UUID) map[string]any {
		return map[string]any{"item_id": item, "staff": []any{map[string]any{"slot": 1, "staff_id": staff}}}
	}
	order := f.call("open_order", map[string]any{"customer_id": f.customer, "gender": "female", "designated": true,
		"items": []any{line(f.item, f.employee), line(f.item, removedStaff), line(goods, goodsStaff)}}, 200)
	for _, raw := range order["items"].([]any) {
		item := raw.(map[string]any)
		if item["item_name"] == "售后项目" && item["positions"] != nil {
			for _, pos := range item["positions"].([]any) {
				if pos.(map[string]any)["staff_id"] == removedStaff.String() {
					f.call("remove_order_item", map[string]any{"order_id": order["id"], "order_item_id": item["id"]}, 200)
				}
			}
		}
	}
	paid := f.checkout(order, payment("cash", "150"))
	f.now("2026-10-02", 12)
	f.create(id(paid["id"]), "redo", "原因")
	events := f.storeEvents(storeai.EventAftersaleCreated)
	if len(events) != 1 {
		t.Fatalf("events = %+v", events)
	}
	staffIDs, _ := eventPayload(t, events[0])["service_staff_ids"].([]any)
	if len(staffIDs) != 1 || staffIDs[0] != f.employee.String() {
		t.Fatalf("service_staff_ids = %v, want only %s", staffIDs, f.employee)
	}
}
