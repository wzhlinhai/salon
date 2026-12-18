package aftersales_test

import (
	"testing"
)

// 业绩冲回的累计分子只算勾选扣业绩的已批退款：不扣业绩的退款只减少可退金额，永远不影响业绩；提成只按扣提成的反向记录参与。
func TestAftersalePerformanceCountsOnlyDeductedRefunds(t *testing.T) {
	for _, tc := range []struct {
		name     string
		first    bool
		amount1  string
		second   bool
		amount2  string
		afterOne string
		afterTwo string
	}{
		{"先不扣后扣", false, "30", true, "20", "100.00", "80.00"},
		{"先扣后不扣", true, "20", false, "30", "80.00", "80.00"},
		{"全扣", true, "20", true, "30", "80.00", "50.00"},
		{"全不扣", false, "20", false, "30", "100.00", "100.00"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := open(t)
			f.now("2026-10-01", 12)
			f.commissionScheme()
			order := f.order(1)
			f.checkout(order, payment("cash", "100"))
			f.now("2026-10-02", 12)
			first := f.create(id(order["id"]), "partial_refund", "第一次退款", payment("cash", tc.amount1))
			out := f.approve(id(first["id"]), map[string]any{"deduct_performance": tc.first, "deduct_commission": tc.first})
			if out["deduct_performance"] != tc.first {
				t.Fatal(out)
			}
			if got := f.performanceTotals("2026-10-01", "2026-10-02")["item"]; got != tc.afterOne {
				t.Fatalf("after first reverse: item = %s want %s", got, tc.afterOne)
			}
			// 不扣业绩的退款不冲提成；扣业绩也扣提成的才冲。提成应与业绩口径一致：只在扣的笔上按累计扣业绩金额冲。
			second := f.create(id(order["id"]), "partial_refund", "第二次退款", payment("cash", tc.amount2))
			out = f.approve(id(second["id"]), map[string]any{"deduct_performance": tc.second, "deduct_commission": tc.second})
			if out["deduct_performance"] != tc.second {
				t.Fatal(out)
			}
			if got := f.performanceTotals("2026-10-01", "2026-10-02")["item"]; got != tc.afterTwo {
				t.Fatalf("after second reverse: item = %s want %s", got, tc.afterTwo)
			}
			// 可退余额仍按全部已批退款扣减：只退了 50，还能再退 50。
			refundable := f.call("get_order_refundable", map[string]any{"order_id": order["id"]}, 200)
			if refundable["refundable"] != "50.00" || refundable["approved_refunded"] != "50.00" {
				t.Fatalf("refundable base changed: %v", refundable)
			}
		})
	}
}
