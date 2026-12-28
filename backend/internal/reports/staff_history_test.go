package reports_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/perm"
)

// served 在某天 10 点开单，过 minutes 分钟结账；staff 第一个是主做，其余是协助。
func (f *fixture) served(customer uuid.UUID, day string, minutes int, designated bool, staff []uuid.UUID, items ...uuid.UUID) map[string]any {
	f.t.Helper()
	f.SetNow(usageAt(day, 10, 0))
	order := f.order(customer, staff, designated, "female", items...)
	f.SetNow(usageAt(day, 10, 0).Add(time.Duration(minutes) * time.Minute))
	return f.checkout(order, f.fullPayment(order))
}

func (f *fixture) fullPayment(order map[string]any) map[string]any {
	total := 0
	for i := range order["items"].([]any) {
		var yuan int
		if _, err := fmt.Sscanf(f.line(order, i)["price"].(string), "%d", &yuan); err != nil {
			f.t.Fatal(err)
		}
		total += yuan
	}
	return payment("cash", fmt.Sprintf("%d.00", total))
}

func (f *fixture) history(staff uuid.UUID) map[string]any {
	f.t.Helper()
	return f.call("get_staff_history", map[string]any{"staff_id": staff}, 200)
}

func historyItem(t *testing.T, body map[string]any, item uuid.UUID) map[string]any {
	t.Helper()
	for _, raw := range body["items"].([]any) {
		if row := raw.(map[string]any); row["item_id"] == item.String() {
			return row
		}
	}
	t.Fatalf("item %s missing: %v", item, body["items"])
	return nil
}

func assertTiming(t *testing.T, row map[string]any, want map[string]any) {
	t.Helper()
	timing := row["timing"].(map[string]any)
	for key, value := range want {
		if timing[key] != value {
			t.Fatalf("%s = %v, want %v (%v)", key, timing[key], value, timing)
		}
	}
}

// 用时代表现在的水平：先慢后快的人按最近 30 单算，往前的单只作对比，也不拖累全店数。
func TestStaffHistoryTimingFollowsRecentOrders(t *testing.T) {
	f := open(t)
	customer := f.customer("用时顾客", "13800000071", nil)
	third, _ := f.Hire("员工丙", "004", "staff-c")
	repeat := func(n int, day string, minutes int, staff uuid.UUID) {
		for range n {
			f.served(customer, day, minutes, false, []uuid.UUID{staff}, f.item)
		}
	}
	repeat(19, "2026-11-02", 60, f.staffA)
	assertTiming(t, historyItem(t, f.history(f.staffA), f.item), map[string]any{"samples": 19.0, "minutes": nil, "previous_minutes": nil, "store_minutes": nil})
	repeat(1, "2026-11-02", 60, f.staffA)
	assertTiming(t, historyItem(t, f.history(f.staffA), f.item), map[string]any{"samples": 20.0, "minutes": 60.0, "previous_minutes": nil, "store_minutes": nil})

	repeat(30, "2026-11-03", 40, f.staffA)
	repeat(20, "2026-11-03", 30, f.staffB)
	// 只有两个人做过：给出全店数就等于告诉一个人另一个人的用时。
	assertTiming(t, historyItem(t, f.history(f.staffA), f.item), map[string]any{"samples": 30.0, "minutes": 40.0, "previous_minutes": 60.0, "store_minutes": nil})
	repeat(20, "2026-11-04", 30, third)
	row := historyItem(t, f.history(f.staffA), f.item)
	assertTiming(t, row, map[string]any{"minutes": 40.0, "previous_minutes": 60.0, "store_minutes": 30.0})
	if row["lead_count"] != 50.0 {
		t.Fatal(row)
	}

	// 半年前的单不再代表现在，次数仍然累计。
	f.now("2027-06-01", 12)
	row = historyItem(t, f.history(f.staffA), f.item)
	assertTiming(t, row, map[string]any{"samples": 0.0, "minutes": nil, "previous_minutes": nil, "store_minutes": nil})
	if row["lead_count"] != 50.0 {
		t.Fatal(row)
	}
}

// 只有能说明单个项目用时的单才算，时间只算给主做的人。
func TestStaffHistoryTimingSkipsUnusableOrders(t *testing.T) {
	f := open(t)
	customer := f.customer("用时顾客", "13800000072", nil)
	create := func(name, kind string, positions int) uuid.UUID {
		slots := []any{}
		for i := range positions {
			slots = append(slots, map[string]any{"position_id": f.position, "required": i == 0})
		}
		return id(f.call("create_item", map[string]any{"name": name, "kind": kind, "price": "100.00", "discountable": true, "labor_fee_amount": nil, "labor_fee_percent": nil, "positions": slots, "level_prices": []any{}}, 200)["id"])
	}
	cut, extra, product := create("洗剪吹", "service", 2), create("护理", "service", 2), create("发蜡", "goods", 1)
	a, both := []uuid.UUID{f.staffA}, []uuid.UUID{f.staffA, f.staffB}
	samples := func(staff uuid.UUID) any {
		return historyItem(t, f.history(staff), cut)["timing"].(map[string]any)["samples"]
	}
	day := "2026-11-02"
	f.served(customer, day, 40, false, both, cut)
	f.served(customer, day, 40, false, a, cut, product)
	f.served(customer, day, 5, false, a, cut)
	f.served(customer, day, 360, false, a, cut)
	if got := samples(f.staffA); got != 4.0 {
		t.Fatalf("usable samples = %v, want 4", got)
	}
	if got := samples(f.staffB); got != 0.0 {
		t.Fatalf("assistant samples = %v, want 0", got)
	}

	f.served(customer, day, 4, false, a, cut)
	f.served(customer, day, 361, false, a, cut)
	f.served(customer, day, 90, false, a, cut, extra)
	f.SetNow(usageAt(day, 10, 0))
	first, second := f.order(customer, a, false, "female", cut), f.order(customer, a, false, "female", cut)
	f.SetNow(usageAt(day, 11, 0))
	f.call("checkout_orders", map[string]any{"orders": []any{
		map[string]any{"order_id": first["id"], "payments": []any{f.fullPayment(first)}},
		map[string]any{"order_id": second["id"], "payments": []any{f.fullPayment(second)}},
	}}, 200)
	f.SetNow(usageAt("2026-11-03", 10, 0))
	backfill := f.backfillOrder(customer, a, false, "female", day, cut)
	f.SetNow(usageAt("2026-11-03", 10, 40))
	f.checkout(backfill, f.fullPayment(backfill))
	if got := samples(f.staffA); got != 4.0 {
		t.Fatalf("samples after unusable orders = %v, want 4", got)
	}

	body := f.history(f.staffA)
	if row := historyItem(t, body, cut); row["lead_count"] != 10.0 || row["assist_count"] != 0.0 {
		t.Fatal(row)
	}
	for _, raw := range body["items"].([]any) {
		if raw.(map[string]any)["item_id"] == product.String() {
			t.Fatal("goods listed as service")
		}
	}
	// 协助过的顾客不算他的；主做过的才算。
	assertCustomers(t, f.history(f.staffB), 0, 0, 0)
	f.served(customer, day, 40, false, both, cut)
	f.served(f.customer("护理顾客", "13800000073", nil), day, 40, false, []uuid.UUID{f.staffB}, extra)
	helper := f.history(f.staffB)
	if top := helper["items"].([]any)[0].(map[string]any); top["item_id"] != cut.String() {
		t.Fatalf("most done item should come first: %v", helper["items"])
	}
	if row := historyItem(t, helper, cut); row["lead_count"] != 0.0 || row["assist_count"] != 2.0 {
		t.Fatal(row)
	}
	assertCustomers(t, helper, 1, 0, 0)
}

// 人数按合并后的顾客算，未识别顾客、撤单和只协助的单不算；常客名单按天数排。
func TestStaffHistoryCustomers(t *testing.T) {
	f := open(t)
	often := f.customer("常客", "13800000081", nil)
	twin := f.customer("常客旧号", "13800000082", nil)
	once := f.customer("来过一次", "13800000083", nil)
	voided := f.customer("撤单顾客", "13800000084", nil)
	anonymous := f.customer("散客", "", nil)
	a := []uuid.UUID{f.staffA}
	f.served(often, "2026-11-02", 40, false, a, f.item)
	f.served(often, "2026-11-02", 40, false, a, f.item)
	f.served(once, "2026-11-02", 40, true, a, f.item)
	f.served(anonymous, "2026-11-02", 40, true, a, f.item)
	paid := f.served(voided, "2026-11-02", 40, true, a, f.item)
	f.call("void_order", map[string]any{"order_id": paid["id"], "reason": "录入错误"}, 200)
	assertCustomers(t, f.history(f.staffA), 2, 1, 0)

	f.served(twin, "2026-11-03", 40, true, a, f.item)
	f.merge(often, twin)
	body := f.history(f.staffA)
	assertCustomers(t, body, 2, 2, 1)
	regulars := body["regulars"].([]any)
	if len(regulars) != 1 {
		t.Fatal(regulars)
	}
	first := regulars[0].(map[string]any)
	if first["customer_id"] != often.String() || first["name"] != "常客" || first["visits"] != 2.0 || first["last_visit"] != "2026-11-03" {
		t.Fatal(first)
	}
	if row := historyItem(t, body, f.item); row["lead_count"] != 5.0 {
		t.Fatal(row)
	}
}

func assertCustomers(t *testing.T, body map[string]any, served, designated, repeat float64) {
	t.Helper()
	got := body["customers"].(map[string]any)
	if got["served"] != served || got["designated"] != designated || got["repeat"] != repeat {
		t.Fatalf("customers = %v, want %v/%v/%v", got, served, designated, repeat)
	}
}

// 只看得到本人业绩的人看不了别人；顾客名字按查看顾客的权限和范围给；不向 AI 开放。
func TestStaffHistoryAccess(t *testing.T) {
	f := open(t)
	args := map[string]any{"staff_id": f.staffA}
	mine := f.customer("我负责的", "13800000091", nil)
	other := f.customer("别人负责的", "13800000092", nil)
	f.call("assign_customer_responsible", map[string]any{"customer_ids": []any{mine}, "staff_id": f.staffA}, 200)
	for _, day := range []string{"2026-11-02", "2026-11-03"} {
		f.served(mine, day, 40, false, []uuid.UUID{f.staffA}, f.item)
		f.served(other, day, 40, false, []uuid.UUID{f.staffA}, f.item)
	}
	caller := func(change func(map[ops.Permission]ops.Grant)) ops.Caller {
		c := f.MustCaller(f.Owner)
		c.StaffID = f.staffA
		grants := map[ops.Permission]ops.Grant{}
		for key, grant := range c.Permissions {
			grants[key] = grant
		}
		change(grants)
		c.Permissions = grants
		return c
	}
	self := caller(func(g map[ops.Permission]ops.Grant) { g[perm.PerformanceView] = ops.Grant{Scope: ops.ScopeSelf} })
	if got := f.HTTP(t, &self, "get_staff_history", args); got.Status != 200 {
		t.Fatal(got)
	}
	if got := f.HTTP(t, &self, "get_staff_history", map[string]any{"staff_id": f.staffB}); got.Status != 409 || got.Detail() != "只能查看自己的记录" {
		t.Fatal(got)
	}
	denied := caller(func(g map[ops.Permission]ops.Grant) { delete(g, perm.PerformanceView) })
	if got := f.HTTP(t, &denied, "get_staff_history", args); got.Status != 403 || got.Detail() != "permission denied" {
		t.Fatal(got)
	}
	owner := f.MustCaller(f.Owner)
	if got := f.HTTP(t, &owner, "get_staff_history", map[string]any{"staff_id": uuid.New()}); got.Status != 404 {
		t.Fatal(got)
	}
	for _, tc := range []struct {
		name   string
		caller ops.Caller
		names  int
	}{
		{"store", owner, 2},
		{"own customers", caller(func(g map[ops.Permission]ops.Grant) { g[perm.CustomerView] = ops.Grant{Scope: ops.ScopeSelf} }), 1},
		{"no customers", caller(func(g map[ops.Permission]ops.Grant) { delete(g, perm.CustomerView) }), 0},
	} {
		got := f.HTTP(t, &tc.caller, "get_staff_history", args)
		if got.Status != 200 {
			t.Fatal(tc.name, got)
		}
		assertCustomers(t, got.Body, 2, 0, 2)
		regulars := got.Body["regulars"].([]any)
		if len(regulars) != tc.names || (tc.names == 1 && regulars[0].(map[string]any)["name"] != "我负责的") {
			t.Fatal(tc.name, regulars)
		}
	}
	for _, ch := range f.Channels() {
		if ch.Name == "http" {
			continue
		}
		if got := ch.Call(t, owner, "get_staff_history", args); got.Status != 404 {
			t.Fatalf("%s: %d %v, want not exposed to AI", ch.Name, got.Status, got.Body)
		}
	}
}

func TestStaffHistoryQueryCount(t *testing.T) {
	f := open(t)
	args := map[string]any{"staff_id": f.staffA}
	f.served(f.customer("甲", "13800000095", nil), "2026-11-02", 40, false, []uuid.UUID{f.staffA}, f.item)
	app, counter := optest.CountingApp(t, f.Pool)
	caller := f.MustCaller(f.Owner)
	measure := func(rows int) int64 {
		counter.Reset()
		got := app.HTTP(t, &caller, "get_staff_history", args)
		if got.Status != 200 || len(got.Body["items"].([]any)) != rows {
			t.Fatal(got)
		}
		return counter.Count()
	}
	before := measure(1)
	f.served(f.customer("乙", "13800000096", nil), "2026-11-03", 40, false, []uuid.UUID{f.staffA}, f.item, f.loose)
	if after := measure(2); after != before {
		t.Fatalf("queries grew: %d -> %d", before, after)
	}
}
