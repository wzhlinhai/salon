package drafts_test

import (
	"slices"
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// highRiskOperations 是全部高风险可起草操作的清单（改应收或实收、卡余额或次数、欠款、员工业绩或提成，以及 ADR-0013 第三档：合并顾客、封账、工资、提成方案、门店设置、员工角色）；新增可起草操作时逼人想一想它算不算。
var highRiskOperations = []string{
	"add_order_item", "add_payroll_adjustment", "adjust_card", "cancel_collection", "change_setting",
	"change_settings", "checkout_orders", "delete_payroll_adjustment", "issue_red_packet", "lock_payroll_month",
	"merge_customers", "open_card", "open_groupbuy_order", "open_order", "recharge_card", "refund_card",
	"refund_collection", "register_historical_debt", "remove_order_item", "repay_debt", "reprice_order_item",
	"revoke_red_packet", "save_commission_scheme", "seal_day", "set_base_salary", "set_order_item_staff",
	"set_paid_item_staff", "set_staff_roles", "transfer_card_balance", "unseal_day", "upgrade_card", "void_order",
}

// TestHighRiskOperationsRegistry 走遍真实注册表：高风险的可起草操作恰好是清单里的那些，且每个都有预览；预览只给可起草操作。
func TestHighRiskOperationsRegistry(t *testing.T) {
	s := optest.OpenShop(t)
	var got []string
	for _, op := range s.Registry.Operations() {
		if op.HighRisk {
			if op.AI != ops.AIDraft || !op.HasPreview {
				t.Fatalf("%s: high risk needs AIDraft and a preview: %+v", op.Name, op)
			}
			got = append(got, op.Name)
		}
		if op.HasPreview && op.AI != ops.AIDraft {
			t.Fatalf("%s has a preview but is not AIDraft", op.Name)
		}
		if s.Registry.HighRisk(op.Name) != op.HighRisk {
			t.Fatalf("%s: Registry.HighRisk disagrees with Operations", op.Name)
		}
	}
	if !slices.Equal(got, highRiskOperations) {
		t.Fatalf("high-risk operations changed:\n got  %v\n want %v", got, highRiskOperations)
	}
	// #734：每个 AIDraft 操作都显式归了三档之一（高风险 / 低风险 / 普通），没有漏标；非 AIDraft 没有风险档。
	lowRisk := map[string]bool{}
	for _, lr := range s.Registry.LowRiskOperations() {
		lowRisk[lr.Name] = true
	}
	standard := map[string]bool{}
	for _, op := range s.Registry.Operations() {
		if op.AI != ops.AIDraft {
			if op.RiskTier != "" || op.HighRisk || op.LowRisk {
				t.Fatalf("%s is not AIDraft but declares a risk tier: %+v", op.Name, op)
			}
			continue
		}
		declared := 0
		if op.HighRisk {
			declared++
		}
		if op.LowRisk {
			declared++
		}
		if op.RiskTier == ops.TierStandard {
			declared++
		}
		if declared != 1 {
			t.Fatalf("%s is AIDraft but declared %d risk tiers: %+v", op.Name, declared, op)
		}
		if op.RiskTier == ops.TierStandard {
			standard[op.Name] = true
		}
	}
	if len(standard) == 0 || len(standard) == len(highRiskOperations) {
		t.Fatalf("standard tier operations = %d (high=%d), expected the remaining AIDraft operations", len(standard), len(highRiskOperations))
	}
	for _, name := range highRiskOperations {
		if standard[name] || lowRisk[name] {
			t.Fatalf("high-risk %s also in another tier", name)
		}
	}
	if len(lowRisk) != 9 {
		t.Fatalf("low risk operations = %v, want the existing 9", lowRisk)
	}
	for name := range lowRisk {
		if standard[name] {
			t.Fatalf("low-risk %s also standard", name)
		}
	}
}

// riskShop 是带一个顾客和一个未用红包的店，供高风险草稿的测试用。
func riskShop(t *testing.T) (*composeShop, map[string]any) {
	t.Helper()
	s := newComposeShop(t)
	packet := call(t, s.Shop, s.Owner, "issue_red_packet", map[string]any{
		"customer_id": s.customer, "kind": "gift", "face_value": "30.00", "expires_on": "2999-01-01", "payments": []any{},
	}).Body
	return s, packet
}

func revokeDraft(t *testing.T, s *composeShop, packet map[string]any) map[string]any {
	t.Helper()
	return call(t, s.Shop, s.Owner, "create_draft", map[string]any{
		"operation": "revoke_red_packet", "params": map[string]any{"red_packet_id": packet["id"], "reason": "发错了"}, "summary": "撤回红包", "utterance": "撤回",
	}).Body
}

// TestDraftHighRiskField 证明 get_draft、list_drafts 和草稿组的每一步都带 high_risk，高风险为 true、其余为 false。
func TestDraftHighRiskField(t *testing.T) {
	s, packet := riskShop(t)
	risky := revokeDraft(t, s, packet)
	plain := create(t, s.Shop, s.Owner)
	group := s.draft(t, s.Owner, customerStep("甲"), map[string]any{"operation": "revoke_red_packet", "params": map[string]any{"red_packet_id": packet["id"], "reason": "发错了"}})
	for _, ch := range s.Channels() {
		for _, c := range []struct {
			d    map[string]any
			want bool
		}{{risky, true}, {plain, false}, {group, true}} {
			got := ch.Call(t, s.MustCaller(s.Owner), "get_draft", id(c.d))
			if got.Status != 200 || got.Body["high_risk"] != c.want {
				t.Fatalf("%s get_draft high_risk = %v, want %v", ch.Name, got.Body["high_risk"], c.want)
			}
		}
		steps := stepsOf(t, ch.Call(t, s.MustCaller(s.Owner), "get_draft", id(group)).Body)
		if len(steps) != 2 || steps[0]["high_risk"] != false || steps[1]["high_risk"] != true {
			t.Fatalf("%s group steps = %v", ch.Name, steps)
		}
		list := ch.Call(t, s.MustCaller(s.Owner), "list_drafts", map[string]any{})
		byID := map[any]any{}
		for _, raw := range list.Body["drafts"].([]any) {
			item := raw.(map[string]any)
			byID[item["id"]] = item["high_risk"]
		}
		if byID[risky["id"]] != true || byID[plain["id"]] != false || byID[group["id"]] != true {
			t.Fatalf("%s list_drafts high_risk = %v", ch.Name, byID)
		}
	}
}

// TestPreviewErrorBlocksConfirm 证明高风险草稿确认时预览出规则错误就不执行：返回预览的错误，草稿保持待确认、没有写业务数据。
func TestPreviewErrorBlocksConfirm(t *testing.T) {
	s, packet := riskShop(t)
	d := revokeDraft(t, s, packet)
	// 起草之后红包被人直接撤回了：预览会说「红包已撤回」。
	call(t, s.Shop, s.Owner, "revoke_red_packet", map[string]any{"red_packet_id": packet["id"], "reason": "先撤了"})
	rejected(t, s.HTTPWithToken(t, s.Owner, "confirm_draft", confirmArgs(d)), 409, "预览没通过：红包已撤回")
	got := call(t, s.Shop, s.Owner, "get_draft", id(d)).Body
	if got["status"] != "pending" || got["preview_error"] != "红包已撤回" {
		t.Fatalf("draft after refused confirm = %v", got)
	}
}

// TestComposePreviewErrorBlocksWholeGroup 证明草稿组里一个高风险步骤的预览出错，整组都不执行：前面的步骤不落库，草稿保持待确认。
func TestComposePreviewErrorBlocksWholeGroup(t *testing.T) {
	s, packet := riskShop(t)
	group := s.draft(t, s.Owner, customerStep("乙"), map[string]any{"operation": "revoke_red_packet", "params": map[string]any{"red_packet_id": packet["id"], "reason": "发错了"}})
	call(t, s.Shop, s.Owner, "revoke_red_packet", map[string]any{"red_packet_id": packet["id"], "reason": "先撤了"})
	customers := dbtest.Count(t, s.Pool, s.Res.TenantID, "customers", "")
	r := s.HTTPWithToken(t, s.Owner, "confirm_draft", confirmArgs(group))
	rejected(t, r, 409, "预览没通过：红包已撤回")
	if dbtest.Count(t, s.Pool, s.Res.TenantID, "customers", "") != customers {
		t.Fatal("the first step ran although the group was refused")
	}
	if got := call(t, s.Shop, s.Owner, "get_draft", id(group)).Body; got["status"] != "pending" {
		t.Fatalf("group status = %v", got["status"])
	}
}

// TestDualConfirmCoversEveryHighRiskOperation 证明双人确认跟着高风险标记走：revoke_red_packet 不在旧的金额名单里，现在发起人也不能自己确认。
func TestDualConfirmCoversEveryHighRiskOperation(t *testing.T) {
	s, packet := riskShop(t)
	call(t, s.Shop, s.Owner, "change_setting", map[string]any{"key": "draft_dual_confirm", "value": "on", "effective_from": settings.Date(s.Now()).Format(settings.DateLayout)})
	d := revokeDraft(t, s, packet)
	rejected(t, s.HTTPWithToken(t, s.Owner, "confirm_draft", confirmArgs(d)), 409, "高风险草稿必须由另一人确认")
	_, second := s.Hire("确认人", "005", "risk-second", s.Role("老板"))
	if call(t, s.Shop, second, "confirm_draft", confirmArgs(d)).Body["status"] != "confirmed" {
		t.Fatal(d)
	}
}
