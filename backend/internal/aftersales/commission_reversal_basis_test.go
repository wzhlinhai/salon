package aftersales_test

import (
	"reflect"
	"testing"
)

// 同一笔分两种方式收款时，第二种可能只收了 1 分，第一次部分退款尚未冲到它。
// 按整笔原业绩算固定提成，不能因为查询范围不含原单就漏掉这一分。
func TestFixedCommissionReversalAcrossMonths(t *testing.T) {
	for _, tc := range []struct {
		name, first, last string
		payments          []map[string]any
	}{
		{"single", "-6.00", "-6.00", []map[string]any{payment("cash", "80.01")}},
		{"mixed", "-5.99", "-6.01", []map[string]any{payment("cash", "80.00"), payment("unionpay", "0.01")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := open(t)
			f.now("2026-10-29", 12)
			f.setting("aftersale_window_days", 60)
			f.call("save_commission_scheme", map[string]any{"effective_from": f.today(), "scheme": map[string]any{
				"rules":     []any{map[string]any{"source": "item", "base": "performance", "by_position": false, "by_designated": false, "by_member": false, "cells": []any{map[string]any{"fixed_amount": "12.00"}}}},
				"overrides": []any{}, "excluded_staff": []any{}}}, 200)
			order := f.order(1)
			f.call("reprice_order_item", map[string]any{"order_id": order["id"], "order_item_id": order["items"].([]any)[0].(map[string]any)["id"], "price": "80.01", "reason": "组合支付"}, 200)
			f.checkout(order, tc.payments...)
			deduct := map[string]any{"deduct_performance": true, "deduct_commission": true}
			f.now("2026-11-01", 12)
			a := f.create(id(order["id"]), "partial_refund", "跨月部分退款", payment("cash", "40.01"))
			f.approve(id(a["id"]), deduct)
			first := f.commissionTotalBoth("2026-11-01", "2026-11-30")
			all := f.commissionTotalBoth("2026-10-01", "2026-11-30")
			rows := all["entries"].([]any)
			if len(rows) != 2 || len(first["entries"].([]any)) != 1 || first["total"] != tc.first || !reflect.DeepEqual(first["entries"].([]any)[0], rows[0]) {
				t.Errorf("first reversal not stable: single month %v; both months %v", first, all)
			}
			f.now("2026-12-02", 12)
			a = f.create(id(order["id"]), "full_refund", "退完剩余金额", payment("cash", "40.00"))
			f.approve(id(a["id"]), deduct)
			last := f.commissionTotalBoth("2026-12-02", "2026-12-02")
			all = f.commissionTotalBoth("2026-10-01", "2026-12-02")
			if last["total"] != tc.last || all["total"] != "0.00" {
				t.Fatalf("last refund %v, net %v; want %s and zero", last["total"], all["total"], tc.last)
			}
		})
	}
}

// 固定提成按人计；提成份额为零的岗位也有一笔要冲回。
func TestFullRefundReversesFixedCommissionForEachSlot(t *testing.T) {
	for _, tc := range []struct {
		name, price, split string
		shares             []int
	}{
		{"equal", "100.00", "equal", []int{50, 50}},
		{"zero share", "100.00", "by_position", []int{100, 0}},
		{"rounded to zero", "0.01", "equal", []int{50, 50}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := open(t)
			f.now("2026-10-29", 12)
			f.setting("performance_split", "full")
			f.setting("commission_split", tc.split)
			f.fixedCommissionScheme()
			item := f.pricedItem("双人项目", tc.price, tc.shares...)
			second, _ := f.Hire("员工二", "003", "staff2")
			order := f.call("open_order", map[string]any{
				"customer_id": f.customer, "gender": "female", "designated": true,
				"items": []any{map[string]any{"item_id": item, "staff": []any{
					map[string]any{"slot": 1, "staff_id": f.employee}, map[string]any{"slot": 2, "staff_id": second},
				}}},
			}, 200)
			f.checkout(order, payment("cash", tc.price))
			f.now("2026-10-30", 12)
			a := f.create(id(order["id"]), "full_refund", "全额退款", payment("cash", tc.price))
			f.approve(id(a["id"]), map[string]any{"deduct_performance": true, "deduct_commission": true})
			day := f.commissionTotalBoth("2026-10-30", "2026-10-30")
			both := f.commissionTotalBoth("2026-10-29", "2026-10-30")
			if day["total"] != "-20.00" || both["total"] != "0.00" || len(day["entries"].([]any)) != 2 {
				t.Fatalf("refund day %v, net %v; want -20 and zero", day["total"], both["total"])
			}
			for _, raw := range day["entries"].([]any) {
				if raw.(map[string]any)["amount"] != "-10.00" {
					t.Fatal(raw)
				}
			}
		})
	}
}
