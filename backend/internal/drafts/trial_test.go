package drafts_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/dbtest"
)

const trialPrefix = "试跑没通过："

// TestSingleDraftTrialRefusesMissingCustomer 证明单张 open_order 引用不存在的顾客时起草被拒绝：
// 带「试跑没通过：」和改用草稿组的提示，状态码保持 404，不写草稿；同样的内容放进草稿组（先建顾客、后一步引用）可以起草。
func TestSingleDraftTrialRefusesMissingCustomer(t *testing.T) {
	s := newComposeShop(t)
	missing := s.open()
	missing["params"].(map[string]any)["customer_id"] = uuid.New()
	missing["summary"], missing["utterance"] = "给新顾客开单", "开单"
	r := s.HTTPWithToken(t, s.Owner, "create_draft", missing)
	if r.Status != 404 || !strings.Contains(r.Detail(), trialPrefix+"not found") || !strings.Contains(r.Detail(), "compose_draft") {
		t.Fatalf("got %d %s", r.Status, r.Detail())
	}
	if n := dbtest.Count(t, s.Pool, s.Res.TenantID, "ai_drafts", ""); n != 0 {
		t.Fatalf("%d drafts written", n)
	}
	// 同样的内容放进草稿组：后一步引用前一步新建的顾客。
	group := s.open()
	group["params"].(map[string]any)["customer_id"] = "$1.customer.id"
	d := s.draft(t, s.Owner, customerStep("新顾客"), group)
	if d["operation"] != "compose_draft" || len(stepsOf(t, d)) != 2 {
		t.Fatal(d)
	}
}

// TestSingleDraftTrialRefusesRuleFailures 证明起草时规则已经不成立的单张草稿被拒绝：
// 非高风险（给已有手机号的顾客补手机号）和高风险（撤回已撤回的红包，先过预览）各一个。
func TestSingleDraftTrialRefusesRuleFailures(t *testing.T) {
	s, packet := riskShop(t)
	drafts := dbtest.Count(t, s.Pool, s.Res.TenantID, "ai_drafts", "")
	r := s.HTTPWithToken(t, s.Owner, "create_draft", map[string]any{
		"operation": "add_customer_phone", "params": map[string]any{"id": s.customer, "phone": "13800000010"}, "summary": "补手机号", "utterance": "补",
	})
	rejected(t, r, 409, trialPrefix+"该顾客已有手机号")
	call(t, s.Shop, s.Owner, "revoke_red_packet", map[string]any{"red_packet_id": packet["id"], "reason": "先撤了"})
	r = s.HTTPWithToken(t, s.Owner, "create_draft", map[string]any{
		"operation": "revoke_red_packet", "params": map[string]any{"red_packet_id": packet["id"], "reason": "发错了"}, "summary": "撤回红包", "utterance": "撤回",
	})
	rejected(t, r, 409, trialPrefix+"预览没通过：红包已撤回")
	if n := dbtest.Count(t, s.Pool, s.Res.TenantID, "ai_drafts", ""); n != drafts {
		t.Fatalf("drafts %d -> %d", drafts, n)
	}
}

// TestSingleDraftTrialWritesNothing 证明合法的单张草稿照常起草，试跑在回滚的事务里跑，业务行一行都不留；确认后才真正写入。
func TestSingleDraftTrialWritesNothing(t *testing.T) {
	s := newComposeShop(t)
	tables := []string{"orders", "order_items", "customers", "audit_log"}
	before := map[string]int{}
	for _, table := range tables {
		before[table] = dbtest.Count(t, s.Pool, s.Res.TenantID, table, "")
	}
	d := call(t, s.Shop, s.Owner, "create_draft", map[string]any{
		"operation": "open_order", "params": s.open()["params"], "summary": "开单", "utterance": "开单",
	}).Body
	if d["status"] != "pending" {
		t.Fatal(d)
	}
	for _, table := range tables {
		if after := dbtest.Count(t, s.Pool, s.Res.TenantID, table, ""); after != before[table] {
			t.Fatalf("%s rows %d -> %d after trial run", table, before[table], after)
		}
	}
	call(t, s.Shop, s.Owner, "confirm_draft", confirmArgs(d))
	if dbtest.Count(t, s.Pool, s.Res.TenantID, "orders", "") != before["orders"]+1 {
		t.Fatal("the confirmed draft did not open the order")
	}
}

// TestUpdateDraftParamsTrialRefusesAndKeepsOldParams 证明修改草稿时新参数也要试跑：
// 改成不存在的顾客被拒绝（带组合草稿提示），草稿保持原参数和版本；改成存在的顾客照常通过。
func TestUpdateDraftParamsTrialRefusesAndKeepsOldParams(t *testing.T) {
	s := newComposeShop(t)
	d := call(t, s.Shop, s.Owner, "create_draft", map[string]any{
		"operation": "open_order", "params": s.open()["params"], "summary": "开单", "utterance": "开单",
	}).Body
	bad := s.open()["params"].(map[string]any)
	bad["customer_id"] = uuid.New()
	r := s.HTTPWithToken(t, s.Owner, "update_draft_params", map[string]any{"id": d["id"], "params": bad, "summary": "改了"})
	if r.Status != 404 || !strings.Contains(r.Detail(), trialPrefix+"not found") || !strings.Contains(r.Detail(), "compose_draft") {
		t.Fatalf("got %d %s", r.Status, r.Detail())
	}
	got := call(t, s.Shop, s.Owner, "get_draft", id(d)).Body
	if got["version"] != d["version"] || got["summary"] != "开单" || got["params"].(map[string]any)["customer_id"] != s.customer.String() {
		t.Fatalf("draft changed after refused update: %v", got)
	}
	good := s.open()["params"].(map[string]any)
	good["designated"] = false
	call(t, s.Shop, s.Owner, "update_draft_params", map[string]any{"id": d["id"], "params": good, "summary": "改了"})
}

// TestSingleDraftTrialDoesNotResolveReferences 证明单张草稿不解析 $ 引用：确认单张草稿时参数原样使用，
// 所以字面上像引用的字符串（名字叫「$1.5」）照常起草，确认后就是这个名字。
func TestSingleDraftTrialDoesNotResolveReferences(t *testing.T) {
	s := newComposeShop(t)
	d := call(t, s.Shop, s.Owner, "create_draft", map[string]any{
		"operation": "create_customer", "params": map[string]any{"name": "$1.5"}, "summary": "新建顾客", "utterance": "建",
	}).Body
	if d["status"] != "pending" {
		t.Fatal(d)
	}
	done := call(t, s.Shop, s.Owner, "confirm_draft", confirmArgs(d)).Body
	if done["status"] != "confirmed" {
		t.Fatal(done)
	}
	tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	var n int
	if err := tx.QueryRow(context.Background(), "SELECT count(*) FROM customers WHERE name = '$1.5'").Scan(&n); err != nil || n != 1 {
		dbtest.Rollback(t, tx)
		t.Fatal(n, err)
	}
	dbtest.Rollback(t, tx)
}

// TestSingleDraftTrialToolError 证明试跑里的参数类错误（ToolError，这里是收款金额为零）也拒绝起草：
// 状态码保持 422，第一条消息前加「试跑没通过：」。
func TestSingleDraftTrialToolError(t *testing.T) {
	s := newComposeShop(t)
	types := call(t, s.Shop, s.Owner, "list_card_types", map[string]any{}).Body
	typeID := types["items"].([]any)[0].(map[string]any)["id"]
	r := s.HTTPWithToken(t, s.Owner, "create_draft", map[string]any{
		"operation": "open_card", "summary": "开卡", "utterance": "开卡",
		"params": map[string]any{
			"customer_id": s.customer, "card_type_id": typeID, "principal": "100.00", "bonus": "0.00",
			"sales_staff_ids": []uuid.UUID{s.stylist}, "payments": []any{map[string]any{"method": "cash", "amount": "0.00"}},
		},
	})
	rejected(t, r, 422, trialPrefix+"收款金额必须大于零")
	if n := dbtest.Count(t, s.Pool, s.Res.TenantID, "ai_drafts", ""); n != 0 {
		t.Fatalf("%d drafts written", n)
	}
}

// TestUpdateDraftParamsWithoutExecutePermissionSkipsTrial 证明发起人失去执行权限后仍能整理自己草稿的参数，
// 即使新参数在试跑里过不了（这里是给已有手机号的顾客补手机号）：不试跑、照常保存；有执行权限的人同样的修改被拒绝；确认时仍复检。
func TestUpdateDraftParamsWithoutExecutePermissionSkipsTrial(t *testing.T) {
	s := newComposeShop(t)
	bare := call(t, s.Shop, s.Owner, "create_customer", map[string]any{"name": "无号顾客"}).Body["customer"].(map[string]any)["id"]
	role := call(t, s.Shop, s.Owner, "create_role", map[string]any{"name": "起草人", "permissions": []any{map[string]any{"permission": "customer.edit"}, map[string]any{"permission": "customer.view"}}}).Body["id"].(string)
	staff, token := s.Hire("员工", "003", "drafter", uuid.MustParse(role))
	d := call(t, s.Shop, token, "create_draft", map[string]any{
		"operation": "add_customer_phone", "params": map[string]any{"id": bare, "phone": "13800000011"}, "summary": "补手机号", "utterance": "补",
	}).Body
	call(t, s.Shop, s.Owner, "set_staff_roles", map[string]any{"staff_id": staff, "role_ids": []any{}})
	hasPhone := map[string]any{"id": s.customer, "phone": "13800000012"}
	updated := call(t, s.Shop, token, "update_draft_params", map[string]any{"id": d["id"], "params": hasPhone, "summary": "改成别人"})
	if updated.Body["version"] != float64(2) {
		t.Fatal(updated)
	}
	rejected(t, s.HTTPWithToken(t, s.Owner, "update_draft_params", map[string]any{"id": d["id"], "params": hasPhone, "summary": "老板也改"}), 409, trialPrefix+"该顾客已有手机号")
	rejected(t, s.HTTPWithToken(t, s.Owner, "confirm_draft", confirmArgs(updated.Body)), 409, "该顾客已有手机号")
}

// TestUpdateExpiredDraftIsRefused 证明修改一张已过期的待确认草稿被拒绝（409「已过期」），并把它落成 expired。
func TestUpdateExpiredDraftIsRefused(t *testing.T) {
	s := newComposeShop(t)
	d := create(t, s.Shop, s.Owner)
	deadline, err := time.Parse(time.RFC3339, d["expires_at"].(string))
	if err != nil {
		t.Fatal(err)
	}
	s.Advance(deadline.Sub(s.Now()))
	rejected(t, s.HTTPWithToken(t, s.Owner, "update_draft_params", map[string]any{"id": d["id"], "params": map[string]any{"name": "晚了"}, "summary": "晚了"}), 409, "已过期")
	// 要看库里的行：get_draft 对过期草稿本来就按 expired 显示，不代表落库。
	var status string
	var name string
	dbtest.QueryRow(t, s.Pool, s.Res.TenantID, "SELECT status, params->>'name' FROM ai_drafts WHERE id = $1", []any{d["id"]}, &status, &name)
	if status != "expired" || name != "原名" {
		t.Fatalf("stored status %q name %q, want expired and the old params", status, name)
	}
}
