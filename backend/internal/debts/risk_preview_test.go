package debts_test

import "testing"

func (s *fixture) preview(op string, params any) (map[string]any, any) {
	s.t.Helper()
	d := s.call("create_draft", map[string]any{"operation": op, "params": params, "summary": "", "utterance": ""}, 200)
	got := s.call("get_draft", map[string]any{"id": d["id"]}, 200)
	p, _ := got["preview"].(map[string]any)
	return p, got["preview_error"]
}

func rowValue(p map[string]any, label string) string {
	for _, raw := range p["rows"].([]any) {
		r := raw.(map[string]any)
		if r["label"] == label {
			return r["value"].(string)
		}
	}
	return ""
}

func TestRepayDebtPreview(t *testing.T) {
	s := open(t)
	d := s.historical("100")
	s.historical("50")
	p, perr := s.preview("repay_debt", repay(d, "40"))
	if perr != nil || p["title"] != "顾客 欠款顾客 还款 ¥40.00（现金）" || rowValue(p, "这笔欠款未还") != "¥100.00 → ¥60.00" || rowValue(p, "该顾客欠款合计") != "¥150.00 → ¥110.00" {
		t.Fatal(p, perr)
	}
	if p, perr = s.preview("repay_debt", repay(d, "100.01")); p != nil || perr != "还款超过未还金额" {
		t.Fatal(p, perr)
	}
}

func TestRegisterHistoricalDebtPreview(t *testing.T) {
	s := open(t)
	s.historical("50")
	in := map[string]any{"customer_id": s.customer, "amount": "30", "incurred_on": "2020-01-02", "note": "迁移"}
	p, perr := s.preview("register_historical_debt", in)
	if perr != nil || p["title"] != "给顾客 欠款顾客 登记 2020-01-02 的历史欠款 ¥30.00" || rowValue(p, "该顾客欠款合计") != "¥50.00 → ¥80.00" || rowValue(p, "备注") != "迁移" {
		t.Fatal(p, perr)
	}
	in["incurred_on"] = "2999-01-01"
	if p, perr = s.preview("register_historical_debt", in); p != nil || perr == nil {
		t.Fatal(p, perr)
	}
}
