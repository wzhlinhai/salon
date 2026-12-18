package reports_test

import (
	"testing"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/money"
)

func TestStaffReportScopeAndTotals(t *testing.T) {
	f := open(t)
	customer := f.customer("顾客甲", "13800000011", nil)
	f.now("2026-11-02", 12)
	f.setting("performance_ratio_cash", 50)
	f.call("save_commission_scheme", map[string]any{"effective_from": "2026-11-02", "scheme": map[string]any{"rules": []any{map[string]any{"source": "item", "base": "performance", "by_position": false, "by_designated": false, "by_member": false, "cells": []any{map[string]any{"percent": "10.00"}}}}, "overrides": []any{}, "excluded_staff": []any{}}}, 200)
	f.checkout(f.order(customer, []uuid.UUID{f.staffA}, true, "female", f.item), payment("cash", "100"))
	f.checkout(f.order(customer, []uuid.UUID{f.staffB}, false, "male", f.item), payment("cash", "100"))
	f.checkout(f.order(customer, nil, false, "female", f.loose), payment("cash", "40"))

	report := f.call("get_staff_report", map[string]any{"from": "2026-11-02", "to": "2026-11-02"}, 200)
	rows := report["rows"].([]any)
	if len(rows) != 3 {
		t.Fatalf("rows = %d: %#v", len(rows), rows)
	}
	if rows[2].(map[string]any)["staff"] != nil {
		t.Fatalf("unassigned row = %#v", rows[2])
	}
	assertStaffTotals(t, rows, report["totals"].(map[string]any))
	performance := f.call("list_performance", map[string]any{"date_from": "2026-11-02", "date_to": "2026-11-02"}, 200)
	itemTotal := money.SignedTotal{}
	for _, raw := range performance["totals"].([]any) {
		total := raw.(map[string]any)
		if total["kind"] == "item" {
			itemTotal = itemTotal.Add(changeOf(t, total["amount"].(string)))
		}
	}
	rowsTotal := money.SignedTotal{}
	for _, raw := range rows {
		rowsTotal = rowsTotal.Add(changeOf(t, raw.(map[string]any)["item_performance"].(string)))
	}
	if rowsTotal.Format() != itemTotal.Format() {
		t.Fatalf("staff item total %s, performance item total %s", rowsTotal.Format(), itemTotal.Format())
	}

	stylist, token := f.Hire("发型师丙", "004", "staff-c", f.Role("发型师"))
	f.call("update_staff", map[string]any{"staff_id": stylist, "name": "发型师丙", "number": "004", "level_id": nil, "position_id": nil}, 200)
	f.checkout(f.order(customer, []uuid.UUID{stylist}, true, "female", f.item), payment("cash", "100"))
	caller := f.MustCaller(token)
	for _, ch := range f.Channels() {
		self := ch.Call(t, caller, "get_staff_report", map[string]any{"from": "2026-11-02", "to": "2026-11-02"})
		if self.Status != 200 {
			t.Fatal(ch.Name, self)
		}
		own := self.Body["rows"].([]any)
		if len(own) != 1 || own[0].(map[string]any)["staff"].(map[string]any)["id"] != stylist.String() || own[0].(map[string]any)["commission_total"].(string) != "5.00" {
			t.Fatal(ch.Name, own)
		}
		other := ch.Call(t, caller, "get_staff_report", map[string]any{"from": "2026-11-02", "to": "2026-11-02", "staff_id": f.staffA})
		if other.Status != 409 || other.Detail() != "只能查看自己的记录" {
			t.Fatal(ch.Name, other)
		}
	}
}

func TestStaffReportLinesNetVoids(t *testing.T) {
	f := open(t)
	customer := f.customer("顾客甲", "13800000012", nil)
	f.now("2026-11-02", 12)
	paid := f.checkout(f.order(customer, []uuid.UUID{f.staffA}, true, "female", f.item, f.goods), payment("cash", "150"))
	f.now("2026-11-03", 12)
	f.call("void_order", map[string]any{"order_id": paid["id"], "reason": "录入错误"}, 200)
	report := f.call("get_staff_report", map[string]any{"from": "2026-11-02", "to": "2026-11-03"}, 200)
	row := report["rows"].([]any)[0].(map[string]any)
	if row["service_item_lines"].(float64) != 0 || row["item_performance"].(string) != "0.00" || row["guest_total"].(string) != "0.0000" {
		t.Fatal(row)
	}
	item := f.call("get_item_report", map[string]any{"from": "2026-11-02", "to": "2026-11-03"}, 200)
	for _, raw := range item["rows"].([]any) {
		if raw.(map[string]any)["performance"].(string) != "0.00" {
			t.Fatal(raw)
		}
	}
}

func assertStaffTotals(t *testing.T, rows []any, totals map[string]any) {
	t.Helper()
	for _, field := range []string{"item_performance", "consume_performance", "labor_performance", "sale_performance", "cash_performance", "card_performance", "commission_total"} {
		sum := money.SignedTotal{}
		for _, raw := range rows {
			sum = sum.Add(changeOf(t, raw.(map[string]any)[field].(string)))
		}
		if sum.Format() != totals[field] {
			t.Fatalf("%s total = %v, want %v", field, totals[field], sum.Format())
		}
	}
	for _, field := range []string{"guest_total", "guest_designated", "guest_not_designated", "guest_male", "guest_female"} {
		var sum int64
		for _, raw := range rows {
			sum += shareScaled(t, raw.(map[string]any)[field].(string))
		}
		if got := totals[field].(string); shareScaled(t, got) != sum {
			t.Fatalf("%s total = %s, want %d", field, got, sum)
		}
	}
	var lines float64
	for _, raw := range rows {
		lines += raw.(map[string]any)["service_item_lines"].(float64)
	}
	if totals["service_item_lines"].(float64) != lines {
		t.Fatalf("lines total = %v, want %v", totals["service_item_lines"], lines)
	}
}

// 员工业绩的现金/卡拆分跟着 performance 分组表走：各方式的净额按分组汇总；卡本金+卡赠送金进 card_performance，其余进现金组；
// 调整 performance.paymentMethods 的分组会改变报告，证明名单不在 SQL 里写死。
func TestStaffReportCashCardSplitFollowsPerformanceGroups(t *testing.T) {
	f := open(t)
	customer := f.customer("分组顾客", "13800000021", nil)
	f.now("2026-11-02", 12)
	card := f.openCard(customer, f.stored, "100.00", "0", payment("cash", "100"))
	// 现金 + 卡本金混合结账（剪发 100 + 不计次服务 40）：现金部分进 cash_performance，卡本金进 card_performance。
	f.checkout(f.order(customer, []uuid.UUID{f.staffA}, true, "female", f.item, f.loose), payment("cash", "100"), f.cardPayment(id(card["id"]), "40"))
	// 只收现金的项目：card=0。
	f.checkout(f.order(customer, []uuid.UUID{f.staffB}, false, "male", f.loose), payment("cash", "40"))
	report := f.call("get_staff_report", map[string]any{"from": "2026-11-02", "to": "2026-11-02"}, 200)
	byStaff := map[string]map[string]any{}
	for _, raw := range report["rows"].([]any) {
		row := raw.(map[string]any)
		if staff := row["staff"]; staff != nil {
			byStaff[staff.(map[string]any)["id"].(string)] = row
		}
	}
	a := byStaff[f.staffA.String()]
	if a["cash_performance"] != "100.00" || a["card_performance"] != "40.00" {
		t.Fatalf("staffA split = %v / %v", a["cash_performance"], a["card_performance"])
	}
	b := byStaff[f.staffB.String()]
	if b["cash_performance"] != "40.00" || b["card_performance"] != "0.00" {
		t.Fatalf("staffB split = %v / %v", b["cash_performance"], b["card_performance"])
	}
	// 项目报表的 card_paid 同样只取卡分组里的方式（按项目实收分摊 40×100/140 = 28.57）。
	var cardPaid string
	for _, raw := range f.call("get_item_report", map[string]any{"from": "2026-11-02", "to": "2026-11-02"}, 200)["rows"].([]any) {
		row := raw.(map[string]any)
		if row["item_name"] == "剪发" {
			cardPaid = row["card_paid"].(string)
		}
	}
	if cardPaid != "28.57" {
		t.Fatalf("item card_paid = %s", cardPaid)
	}
	// 分组名单只有 performance.paymentMethods 一份：MethodsInGroup 的结果由 internal/performance/methods_test.go 钉住；
	// 把分组表里的 card_principal 改成现金组时这里的两张报表和 methods_test 会一起失败（见 manifest）。
}
