package orders_test

import (
	"testing"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/orders"
)

func paidStaffChanges(items ...orders.SetPaidItemStaffChange) []orders.SetPaidItemStaffChange {
	return items
}

func TestSetPaidItemsStaffSuccess(t *testing.T) {
	s := open(t)
	d1, d2 := dayAt("2026-10-01"), dayAt("2026-10-02")
	s.SetNow(d1)
	o := s.paid(s.customerOrder(s.line(1, 2, 3), s.line(1, 2, 3)), payment("cash", "300"))
	newA, _ := s.Hire("一次改人甲", "052", "paid-batch-a")
	newB, _ := s.Hire("一次改人乙", "053", "paid-batch-b")
	s.SetNow(d2)
	items := lines(o)
	in := orders.SetPaidItemsStaffInput{OrderID: id(o["id"]), Items: paidStaffChanges(
		orders.SetPaidItemStaffChange{OrderItemID: id(items[0].(map[string]any)["id"]), Staff: []orders.OrderItemStaffInput{{Slot: 1, StaffID: newA}, {Slot: 2, StaffID: s.employee}, {Slot: 3, StaffID: s.employee}}},
		orders.SetPaidItemStaffChange{OrderItemID: id(items[1].(map[string]any)["id"]), Staff: []orders.OrderItemStaffInput{{Slot: 1, StaffID: newB}, {Slot: 2, StaffID: s.employee}, {Slot: 3, StaffID: s.employee}}},
	)}
	after := s.call("set_paid_items_staff", in, 200)
	if len(after["staff_changes"].([]any)) != 2 || after["receivable"] != o["receivable"] {
		t.Fatal(after)
	}
	for i, want := range []uuid.UUID{newA, newB} {
		positions := lines(after)[i].(map[string]any)["positions"].([]any)
		if len(positions) != 3 || positions[0].(map[string]any)["staff_id"] != want.String() {
			t.Fatal(positions)
		}
	}
	entries := withoutSale(s.listPerformance("2026-10-01", "2026-10-02")["entries"].([]any))
	for _, want := range []uuid.UUID{newA, newB} {
		found := false
		for _, raw := range entries {
			e := raw.(map[string]any)
			if e["kind"] == "item" && e["reversal"] == false && e["staff"] != nil && e["staff"].(map[string]any)["id"] == want.String() {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("missing new performance for %s: %v", want, entries)
		}
	}
}

func TestSetPaidItemsStaffAllOrNothing(t *testing.T) {
	s := open(t)
	d1, d2 := dayAt("2026-10-01"), dayAt("2026-10-02")
	s.SetNow(d1)
	o := s.customerOrder(s.line(1, 2, 3), s.line(1, 2, 3))
	items := lines(o)
	s.edit("remove_order_item", map[string]any{"order_id": o["id"], "order_item_id": items[1].(map[string]any)["id"]}, 200)
	paid := s.paid(o, payment("cash", "150"))
	newStaff, _ := s.Hire("整批不改", "054", "paid-batch-rollback")
	s.SetNow(d2)
	in := orders.SetPaidItemsStaffInput{OrderID: id(paid["id"]), Items: paidStaffChanges(
		orders.SetPaidItemStaffChange{OrderItemID: id(items[0].(map[string]any)["id"]), Staff: []orders.OrderItemStaffInput{{Slot: 1, StaffID: newStaff}, {Slot: 2, StaffID: s.employee}, {Slot: 3, StaffID: s.employee}}},
		orders.SetPaidItemStaffChange{OrderItemID: id(items[1].(map[string]any)["id"]), Staff: []orders.OrderItemStaffInput{{Slot: 1, StaffID: newStaff}}},
	)}
	before := s.settledStaffSnapshot()
	r := s.HTTPWithToken(t, s.Owner, "set_paid_items_staff", in)
	if r.Status != 409 || r.Detail() != "项目已去掉" || before != s.settledStaffSnapshot() {
		t.Fatal("the valid first line must not be written when a later line is refused", r)
	}

	r = s.HTTPWithToken(t, s.Owner, "set_paid_items_staff", orders.SetPaidItemsStaffInput{OrderID: id(paid["id"]), Items: []orders.SetPaidItemStaffChange{}})
	if r.Status != 409 || r.Detail() != "请选择要改的项目" || before != s.settledStaffSnapshot() {
		t.Fatal(r)
	}
	r = s.HTTPWithToken(t, s.Owner, "set_paid_items_staff", orders.SetPaidItemsStaffInput{OrderID: id(paid["id"]), Items: paidStaffChanges(in.Items[0], in.Items[0])})
	if r.Status != 409 || r.Detail() != "同一个项目只能改一次" || before != s.settledStaffSnapshot() {
		t.Fatal(r)
	}
}

// 本人范围的改单员工原来只能在还涉及自己的单上改：一次改多行时，第一行换掉自己后，
// 分开调用会让下一行因“单不再涉及本人”被拒；整批只检查一次改前状态，应该成功。
func TestSetPaidItemsStaffSelfScopeCheckedBeforeAnyRow(t *testing.T) {
	s := open(t)
	d1, d2 := dayAt("2026-10-01"), dayAt("2026-10-02")
	role := s.call("create_role", map[string]any{"name": "一次本人改人", "permissions": []any{map[string]any{"permission": "order.edit", "scope": "self"}}}, 200)
	me, token := s.Hire("一次本人员工", "055", "paid-batch-self", id(role["id"]))
	mine := orders.OrderItemInput{ItemID: s.item, Staff: []orders.OrderItemStaffInput{{Slot: 1, StaffID: me}, {Slot: 2, StaffID: s.employee}, {Slot: 3, StaffID: s.employee}}}
	other := orders.OrderItemInput{ItemID: s.item, Staff: []orders.OrderItemStaffInput{{Slot: 1, StaffID: s.employee}, {Slot: 2, StaffID: s.employee}, {Slot: 3, StaffID: s.employee}}}
	s.SetNow(d1)
	o := s.paid(s.customerOrder(mine, other), payment("cash", "250"))
	newStaff, _ := s.Hire("一次本人接替", "056", "paid-batch-self-new")
	s.SetNow(d2)
	items := lines(o)
	in := orders.SetPaidItemsStaffInput{OrderID: id(o["id"]), Items: paidStaffChanges(
		orders.SetPaidItemStaffChange{OrderItemID: id(items[0].(map[string]any)["id"]), Staff: []orders.OrderItemStaffInput{{Slot: 1, StaffID: newStaff}, {Slot: 2, StaffID: s.employee}, {Slot: 3, StaffID: s.employee}}},
		orders.SetPaidItemStaffChange{OrderItemID: id(items[1].(map[string]any)["id"]), Staff: []orders.OrderItemStaffInput{{Slot: 1, StaffID: newStaff}, {Slot: 2, StaffID: s.employee}, {Slot: 3, StaffID: s.employee}}},
	)}
	caller := s.MustCaller(token)
	r := s.HTTP(t, &caller, "set_paid_items_staff", in)
	if r.Status != 200 || len(r.Body["staff_changes"].([]any)) != 2 {
		t.Fatal("the whole batch should be allowed from the pre-change scope", r)
	}
}
