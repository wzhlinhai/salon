package aftersales_test

import "testing"

func TestCommissionLinePriceAfterPaidItemStaffChanges(t *testing.T) {
	for _, tc := range []struct {
		name, base  string
		preassigned bool
	}{
		{"initial", "line_price", true},
		{"late performance", "performance", false},
		{"late line price", "line_price", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := open(t)
			f.now("2026-10-08", 12)
			f.call("save_commission_scheme", map[string]any{"effective_from": f.today(), "scheme": map[string]any{
				"rules":     []any{map[string]any{"source": "item", "base": tc.base, "by_position": false, "by_designated": false, "by_member": false, "cells": []any{map[string]any{"percent": "10.00"}}}},
				"overrides": []any{}, "excluded_staff": []any{}}}, 200)
			item := f.pricedItem("补派项目", "100.00", 100)
			assigned := []any{map[string]any{"slot": 1, "staff_id": f.employee}}
			staff := []any{}
			if tc.preassigned {
				staff = assigned
			}
			o := f.call("open_order", map[string]any{"customer_id": f.customer, "gender": "female", "designated": true, "items": []any{map[string]any{"item_id": item, "staff": staff}}}, 200)
			f.checkout(o, payment("cash", "100.00"))
			setStaff := func(staff []any) {
				t.Helper()
				f.call("set_paid_item_staff", map[string]any{"order_id": o["id"], "order_item_id": o["items"].([]any)[0].(map[string]any)["id"], "staff": staff}, 200)
			}
			if !tc.preassigned {
				setStaff(assigned)
			}
			check := func(want string, n int) {
				t.Helper()
				total := f.commissionTotalBoth("2026-10-08", "2026-10-08")
				rows := total["entries"].([]any)
				if total["total"] != want || len(rows) != n {
					t.Fatalf("got %v, want %s (%d entries)", total, want, n)
				}
				for _, r := range rows {
					base := r.(map[string]any)["explanation"].(map[string]any)["base"].(map[string]any)
					if base["amount"] != "100.00" || (tc.base == "line_price" && base["line_paid"] != "100.00") {
						t.Fatal(base)
					}
				}
			}
			check("10.00", 1)
			setStaff([]any{})
			check("0.00", 2)
			setStaff(assigned)
			check("10.00", 3)
		})
	}
}
