package storeaieval

import (
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/storeai"
	"github.com/wzhlinhai/salon/backend/internal/storeobs"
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

	if err := applyAgentSetup(t, f, []string{storeobs.SetupRejectFixtureAftersale}); err != nil {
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

// revisit-list-assigns 的前提：回访候选里有陈女士，负责员工是阿峰、原因是卡里有余量；
// 夹具和用例脱节（候选为空）时，模型查清单为空就收尾，用例永远判不中。
func TestRevisitCaseFixtureHasCandidate(t *testing.T) {
	f := seedAgent(t)
	body := f.Shop.Call(t, f.Shop.Owner, "list_revisit_candidates", map[string]any{}, 200).Body
	items, ok := body["items"].([]any)
	if !ok {
		t.Fatalf("候选的 items 不是数组：%v", body)
	}
	for _, raw := range items {
		item, ok := raw.(map[string]any)
		if !ok {
			t.Fatalf("候选行不是对象：%v", raw)
		}
		if item["customer_id"] != f.Refs["customer:陈女士"] {
			continue
		}
		if item["staff_id"] != f.Refs["staff:阿峰"] || item["reason"] != storeai.RevisitReasonCardBalance {
			t.Fatalf("陈女士的候选应是阿峰、card_balance：%v", item)
		}
		return
	}
	t.Fatalf("回访候选里没有陈女士：%v", body)
}
