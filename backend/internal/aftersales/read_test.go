package aftersales_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/optest"
)

func TestAftersaleReads(t *testing.T) {
	f := open(t)
	f.now("2026-10-01", 12)
	firstOrder := f.order(1)
	f.checkout(firstOrder, payment("cash", "100"))
	first := f.create(id(firstOrder["id"]), "repair", "修补")
	secondOrder := f.paidOrder(payment("cash", "100"))
	second := f.create(id(secondOrder["id"]), "partial_refund", "部分退款", payment("cash", "10"))
	f.reject(id(second["id"]), nil)
	opened := f.order(1, 1)
	f.call("remove_order_item", map[string]any{"order_id": opened["id"], "order_item_id": opened["items"].([]any)[1].(map[string]any)["id"]}, 200)
	thirdOrder := f.checkout(opened, payment("cash", "100"))
	third := f.create(id(thirdOrder["id"]), "partial_refund", "通过", payment("cash", "10"))
	f.approve(id(third["id"]), nil)

	caller := f.MustCaller(f.Owner)
	for _, ch := range f.Channels() {
		got := ch.Call(t, caller, "get_aftersale", map[string]any{"id": third["id"]})
		if got.Status != 200 || got.Body["id"] != third["id"] || got.Body["status"] != "approved" || len(got.Body["events"].([]any)) != 2 {
			t.Fatal(ch.Name, got)
		}
		receivable := ch.Call(t, caller, "get_order", map[string]any{"id": thirdOrder["id"]}).Body["receivable"]
		gotOrder, ok := got.Body["order"].(map[string]any)
		if !ok || len(gotOrder) != 3 || gotOrder["business_date"] != "2026-10-01" || gotOrder["customer_id"] != f.customer.String() || gotOrder["receivable"] != receivable || receivable != "100.00" {
			t.Fatal(ch.Name, got.Body["order"], receivable)
		}
		list := ch.Call(t, caller, "list_aftersales", map[string]any{"date_from": "2026-10-01", "date_to": "2026-10-01"})
		if list.Status != 200 || len(list.Body["items"].([]any)) != 3 {
			t.Fatal(ch.Name, list)
		}
		raw, err := json.Marshal(list.Body)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "phone") || strings.Contains(string(raw), "customer_name") {
			t.Fatal(string(raw))
		}
		for _, tc := range []struct {
			args   map[string]any
			length int
		}{
			{map[string]any{"date_from": "2026-10-01", "date_to": "2026-10-01", "status": "approved"}, 1},
			{map[string]any{"date_from": "2026-10-01", "date_to": "2026-10-01", "status": "rejected"}, 1},
			{map[string]any{"date_from": "2026-10-01", "date_to": "2026-10-01", "status": "pending"}, 1},
			{map[string]any{"date_from": "2026-10-01", "date_to": "2026-10-01", "order_id": firstOrder["id"]}, 1},
		} {
			got := ch.Call(t, caller, "list_aftersales", tc.args)
			if got.Status != 200 || len(got.Body["items"].([]any)) != tc.length {
				t.Fatal(ch.Name, tc.args, got)
			}
		}
		for _, tc := range []struct{ from, to, detail string }{
			{"2026-02-01", "2026-01-01", "开始营业日不能晚于结束营业日"},
			{"2026-01-01", "2026-04-04", "查询范围最多 92 天"},
		} {
			got := ch.Call(t, caller, "list_aftersales", map[string]any{"date_from": tc.from, "date_to": tc.to})
			if got.Status != 409 || got.Detail() != tc.detail {
				t.Fatal(ch.Name, got)
			}
		}
	}
	denied := f.MustCaller(f.Owner)
	delete(denied.Permissions, "aftersales.manage")
	for _, ch := range f.Channels() {
		for _, tc := range []struct {
			op   string
			args any
		}{
			{"get_aftersale", map[string]any{"id": first["id"]}},
			{"list_aftersales", map[string]any{"date_from": "2026-10-01", "date_to": "2026-10-01"}},
		} {
			got := ch.Call(t, denied, tc.op, tc.args)
			if got.Status != 403 || got.Detail() != "permission denied" {
				t.Fatal(ch.Name, got)
			}
		}
	}
}

func TestAftersaleAI(t *testing.T) {
	f := open(t)
	f.now("2026-10-01", 12)
	order := f.order(1)
	f.checkout(order, payment("cash", "100"))
	owner := f.MustCaller(f.Owner)
	args := map[string]any{"order_id": order["id"], "type": "partial_refund", "reason": "AI 起草", "refund_lines": []any{payment("cash", "10")}}
	before := f.snapshot()
	optest.RequireDraftCreated(t, f.AI(t, owner, "create_aftersale", args), before == f.snapshot())

	pending := f.create(id(order["id"]), "repair", "待审批")
	before = f.snapshot()
	for _, tc := range []struct {
		op   string
		args any
	}{
		{"approve_aftersale", map[string]any{"id": pending["id"]}},
		{"reject_aftersale", map[string]any{"id": pending["id"]}},
	} {
		got := f.AI(t, owner, tc.op, tc.args)
		if got.Status != 404 || got.Detail() != "unknown operation" || before != f.snapshot() {
			t.Fatal(tc.op, got)
		}
	}
}

func TestAftersaleListQueryCount(t *testing.T) {
	f := open(t)
	f.now("2026-10-01", 12)
	args := map[string]any{"date_from": "2026-10-01", "date_to": "2026-10-01"}
	add := func(n int) {
		for len(f.call("list_aftersales", args, 200)["items"].([]any)) < n {
			order := f.paidOrder(payment("cash", "100"))
			f.create(id(order["id"]), "repair", "修补")
		}
	}
	add(1)
	f.AssertQueryCountStable(t, "list_aftersales", args, func() { add(6) }, func(round int, r optest.Result) {
		if len(r.Body["items"].([]any)) != []int{1, 6}[round] {
			t.Fatal(r)
		}
	})
}
