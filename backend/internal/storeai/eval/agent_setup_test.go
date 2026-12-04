package storeaieval

import (
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

// payroll-precheck-nothing 的前提：它的月份加 setup 之后，三项事实真的全是 0；
// 而 payroll-precheck-hands-over 用的本月不是（有漏打卡、未关联团购券、待审批售后单）。
func TestPayrollPrecheckNothingCaseHasAllZeroFacts(t *testing.T) {
	f := seedAgent(t)
	facts := func(month string) map[string]any {
		return f.Shop.Call(t, f.Shop.Owner, "payroll_precheck_facts", map[string]any{"month": month}, 200).Body
	}
	count := func(body map[string]any, key string) int {
		return int(body[key].(map[string]any)["count"].(float64))
	}

	busy := facts(f.Now.Format("2006-01"))
	if len(busy["missing_punches"].([]any)) == 0 || count(busy, "unlinked_coupons") == 0 || count(busy, "pending_aftersales") == 0 {
		t.Fatalf("本月事实应三项都不是 0：%v", busy)
	}

	if err := applyAgentSetup(t, f, []string{storeai.SetupRejectFixtureAftersale}); err != nil {
		t.Fatal(err)
	}
	last, err := f.ResolveString("$last_month")
	if err != nil {
		t.Fatal(err)
	}
	clean := facts(last)
	if len(clean["missing_punches"].([]any)) != 0 || count(clean, "unlinked_coupons") != 0 || count(clean, "pending_aftersales") != 0 {
		t.Fatalf("上个月事实应三项全是 0：%v", clean)
	}
}
