package payroll_test

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/optest"
)

func TestSetBaseSalaryPreview(t *testing.T) {
	s := optest.OpenShop(t)
	m := openingMonth(t, s)
	id, _ := s.Hire("员工", "002", "worker")
	p, perr := s.DraftPreview(t, s.Owner, "set_base_salary", salaryArgs(id, m, "base", "3000"))
	if perr != nil || !strings.Contains(p["title"].(string), "员工 从 "+month(m)+" 起的底薪：固定底薪 ¥3000.00") ||
		optest.PreviewRow(p, "底薪") != "未设置 → 固定底薪 ¥3000.00" || optest.PreviewRow(p, "生效月") != month(m) || optest.PreviewRow(p, "员工") != "员工" {
		t.Fatal(p, perr)
	}
	set(t, s, id, m, "base", "3000")
	p, perr = s.DraftPreview(t, s.Owner, "set_base_salary", salaryArgs(id, m, "guarantee", "4500.50"))
	if perr != nil || optest.PreviewRow(p, "底薪") != "固定底薪 ¥3000.00 → 保底 ¥4500.50" {
		t.Fatal(p, perr)
	}
	// 员工不存在：起草时的试跑就拒绝，建不出草稿。
	if r := s.HTTPWithToken(t, s.Owner, "create_draft", map[string]any{"operation": "set_base_salary", "params": salaryArgs(uuid.New(), m, "base", "1"), "summary": "", "utterance": ""}); r.Status != 404 || !strings.Contains(r.Detail(), "试跑没通过：") {
		t.Fatal(r)
	}
}

func TestSetBaseSalaryPreviewRejectsLockedMonth(t *testing.T) {
	s, m := pastShop(t)
	s.Call(t, s.Owner, "lock_payroll_month", map[string]any{"month": month(m)}, 200)
	p, perr := s.DraftPreview(t, s.Owner, "set_base_salary", salaryArgs(s.Res.OwnerID, m, "base", "1"))
	if p != nil || perr == nil || !strings.Contains(perr.(string), month(m)+" 已经锁定，不能再设置底薪") {
		t.Fatal(p, perr)
	}
}

func TestAddPayrollAdjustmentPreview(t *testing.T) {
	s := optest.OpenShop(t)
	m := openingMonth(t, s)
	id, _ := s.Hire("员工", "002", "worker")
	add(t, s, id, m, "旧加项", "100")
	p, perr := s.DraftPreview(t, s.Owner, "add_payroll_adjustment", adjustmentArgs(id, m, "迟到", "-30.5"))
	if perr != nil || !strings.Contains(p["title"].(string), "给 员工 加一条「迟到」-¥30.50") ||
		optest.PreviewRow(p, "加减项") != "迟到 -¥30.50" || optest.PreviewRow(p, "当月加减项合计") != "¥100.00 → ¥69.50" {
		t.Fatal(p, perr)
	}
	p, perr = s.DraftPreview(t, s.Owner, "add_payroll_adjustment", adjustmentArgs(id, m, "奖励", "20"))
	if perr != nil || optest.PreviewRow(p, "加减项") != "奖励 +¥20.00" || optest.PreviewRow(p, "当月加减项合计") != "¥100.00 → ¥120.00" {
		t.Fatal(p, perr)
	}
	for _, args := range []map[string]any{adjustmentArgs(id, m, "零", "0"), adjustmentArgs(id, m, "   ", "1")} {
		if p, perr = s.DraftPreview(t, s.Owner, "add_payroll_adjustment", args); p != nil || perr == nil {
			t.Fatal(p, perr)
		}
	}
	if _, perr = s.DraftPreview(t, s.Owner, "add_payroll_adjustment", adjustmentArgs(id, m, "零", "0")); !strings.Contains(perr.(string), "加减项金额不能为 0") {
		t.Fatal(perr)
	}
	if _, perr = s.DraftPreview(t, s.Owner, "add_payroll_adjustment", adjustmentArgs(id, m, "   ", "1")); !strings.Contains(perr.(string), "加减项名称不能为空") {
		t.Fatal(perr)
	}
}

func TestDeletePayrollAdjustmentPreview(t *testing.T) {
	s := optest.OpenShop(t)
	m := openingMonth(t, s)
	id, _ := s.Hire("员工", "002", "worker")
	add(t, s, id, m, "旧加项", "100")
	gone := add(t, s, id, m, "罚款", "-40")
	p, perr := s.DraftPreview(t, s.Owner, "delete_payroll_adjustment", map[string]any{"id": gone["id"]})
	if perr != nil || !strings.Contains(p["title"].(string), "删掉 员工 的「罚款」-¥40.00") ||
		optest.PreviewRow(p, "加减项") != "罚款 -¥40.00" || optest.PreviewRow(p, "当月加减项合计") != "¥60.00 → ¥100.00" {
		t.Fatal(p, perr)
	}
	s.Call(t, s.Owner, "delete_payroll_adjustment", map[string]any{"id": gone["id"]}, 200)
	// 加减项已删掉：起草时的试跑就拒绝，建不出草稿。
	if r := s.HTTPWithToken(t, s.Owner, "create_draft", map[string]any{"operation": "delete_payroll_adjustment", "params": map[string]any{"id": gone["id"]}, "summary": "", "utterance": ""}); r.Status != 404 || !strings.Contains(r.Detail(), "试跑没通过：") {
		t.Fatal(r)
	}
}

func TestLockPayrollMonthPreview(t *testing.T) {
	s, m := pastShop(t)
	id, _ := s.Hire("员工", "002", "worker")
	historicalStaff(t, s, id, m.Add(12*time.Hour), nil)
	set(t, s, id, m, "base", "3000")
	add(t, s, id, m, "奖励", "200")
	p, perr := s.DraftPreview(t, s.Owner, "lock_payroll_month", map[string]any{"month": month(m)})
	if perr != nil || p["title"] != "锁定 "+month(m)+" 的工资和提成，工资合计 ¥3200.00" || optest.PreviewRow(p, "结算月状态") != "未锁定 → 已锁定" ||
		optest.PreviewRow(p, "员工人数") != "1" || optest.PreviewRow(p, "加减项合计") != "¥200.00" || optest.PreviewRow(p, "工资合计") != "¥3200.00" {
		t.Fatal(p, perr)
	}
	next := month(m.AddDate(0, 1, 0))
	if p, perr = s.DraftPreview(t, s.Owner, "lock_payroll_month", map[string]any{"month": next}); p != nil || perr == nil || !strings.Contains(perr.(string), "请先锁定 "+month(m)) {
		t.Fatal(p, perr)
	}
	s.Call(t, s.Owner, "lock_payroll_month", map[string]any{"month": month(m)}, 200)
	if p, perr = s.DraftPreview(t, s.Owner, "lock_payroll_month", map[string]any{"month": month(m)}); p != nil || perr == nil || !strings.Contains(perr.(string), month(m)+" 已经锁定") {
		t.Fatal(p, perr)
	}
}
