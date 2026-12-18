package aftersales_test

import (
	"slices"
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/aftersales"
	"github.com/wzhlinhai/salon/backend/internal/paymethod"
	"github.com/wzhlinhai/salon/backend/internal/performance"
)

// 可退基数的现场退款方式名单取自 paymethod.OnSite()：当前是现金、银联、微信、支付宝；
// 加一种现场方式（临时改写 paymethod.All 的 OnSite 标记）后，SQL 参数名单随之变化，这是「名单只来自一处」的证明。
// 也不把挂账（debt，属业绩现金组）算成可退的现场收款方式。
func TestRefundableBaseUsesPaymethodOnSite(t *testing.T) {
	onsite := map[paymethod.Code]bool{}
	for _, m := range paymethod.OnSite() {
		onsite[m.Code] = true
	}
	// 参数名单由 OnsiteMethodCodes 导出，检查它和 paymethod.OnSite() 一致。
	codes := aftersales.OnsiteMethodCodes()
	if len(codes) != len(onsite) {
		t.Fatalf("codes = %v paymethod.OnSite = %v", codes, onsite)
	}
	for _, code := range codes {
		if !onsite[paymethod.Code(code)] {
			t.Fatalf("codes contains non-onsite %q", code)
		}
	}
	// 业绩现金组和现场方式不是同一份名单：挂账在现金组里，但不是现场方式，不能被售后当作可退的现场付款。
	cashGroup := performance.MethodsInGroup("cash")
	for _, code := range cashGroup {
		if paymethod.IsOnSite(paymethod.Code(code)) != onsite[paymethod.Code(code)] {
			t.Fatalf("cash group method %q disagrees with paymethod.OnSite", code)
		}
	}
	if paymethod.IsOnSite(paymethod.Debt) || !slices.Contains(cashGroup, "debt") {
		t.Fatal("debt must be in performance cash group but not an on-site payment")
	}
	// 临时加一种现场方式：名单自动跟着多出该代码（不是写死的四项）。
	original := paymethod.All
	t.Cleanup(func() { paymethod.All = original })
	paymethod.All = append(append([]paymethod.Method{}, original...), paymethod.Method{Code: "future_onsite", Label: "新现场", OnSite: true})
	if !paymethod.IsOnSite("future_onsite") {
		t.Fatal("IsOnSite does not follow paymethod.All")
	}
	changed := aftersales.OnsiteMethodCodes()
	if !slices.Contains(changed, "future_onsite") || len(changed) != len(codes)+1 {
		t.Fatalf("codes after adding a method = %v", changed)
	}
	// 业绩分组表不含这个新方式，现金组名单不出现它，证明两张表各自独立维护。
	if slices.Contains(performance.MethodsInGroup("cash"), "future_onsite") {
		t.Fatal("performance group table should not pick up a paymethod-only addition")
	}
	// 用真实操作检查 validateRefundLines：金/alipay/微信/银联都可作为退款方式；不认识的退款方式被拒。
	f := open(t)
	f.now("2026-10-01", 12)
	order := f.paidOrder(payment("cash", "100"))
	for _, method := range []string{"cash", "unionpay", "wechat", "alipay"} {
		f.create(id(order["id"]), "partial_refund", "按方式退", payment(method, "1.00"))
	}
	// 请求 schema 先拒绝不在退款方式枚举里的代码（422）；validateRefundLines 的默认 ToolError 分支由 internal 包测试覆盖（validate_internal_test.go）。
	f.refused(f.MustCaller(f.Owner), "create_aftersale", map[string]any{"order_id": order["id"], "type": "partial_refund", "reason": "未知方式", "refund_lines": []any{payment("groupbuy", "1.00")}}, 422, "validation failed")
	// 把已被 schema 允许的非现场方式 debt 临时标成现场：含挂账支付的订单可退基数随之增加（名单确实取自 paymethod.All/OnSite，不是查询里写死的四项）。
	g := open(t)
	g.now("2026-10-01", 12)
	debtOrder := g.paidOrder(payment("debt", "100"))
	if body := refundableCall(t, g, g.Channels()[0], debtOrder["id"]).Body; body["refundable_base"] != "0.00" {
		t.Fatalf("debt should not be refundable while non-site: %v", body)
	}
	// 临时把 debt 变为现场方式（t.Cleanup 恢复原始表），同名方式在 paymethod.All 只有一个。
	orig := paymethod.All
	t.Cleanup(func() { paymethod.All = orig })
	changedAll := append([]paymethod.Method{}, orig...)
	for i := range changedAll {
		if changedAll[i].Code == paymethod.Debt {
			changedAll[i].OnSite = true
		}
	}
	paymethod.All = changedAll
	if body := refundableCall(t, g, g.Channels()[0], debtOrder["id"]).Body; body["refundable_base"] != "100.00" {
		t.Fatalf("refundable base did not follow paymethod.OnSite after debt became on-site: %v", body)
	}
}
