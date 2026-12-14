package ai_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2/humatest"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
)

// 低风险按需操作在提示中保留 ops.DirectNote，不再误写为只创建草稿；
// 不常用的只读工具（含 list_staff、list_import_batches、list_audit_log 等）进 deferred，
// 核心日常读工具（含 lookup_customer_context、quote_price、find_orders、list_staff_options）留在默认列表。
func TestToolTrimReadDeferralAndDirectNotePreservation(t *testing.T) {
	s := optest.OpenShop(t)
	_, requests := askTrim(t, s, s.Owner, nil, replyDone)
	offered := toolNames(requests[0].Tools)
	prompt := requests[0].Messages[0].Content

	// 核心日常读工具留在默认列表，list_staff 移出以避免与 list_staff_options 冲突。
	for _, active := range []string{
		"lookup_customer_context", "quote_price", "find_orders",
		"search_customers", "list_items", "list_staff_options",
		"list_open_orders", "list_appointments",
	} {
		if !slices.Contains(offered, active) {
			t.Errorf("core daily read tool %s must stay active", active)
		}
	}
	for _, deferredRead := range []string{
		"list_staff", "list_import_batches", "list_card_upgrade_rules",
		"list_commission_scheme_versions", "list_setting_changes", "list_audit_log",
		"list_trend_accounts", "list_trend_keywords",
	} {
		if slices.Contains(offered, deferredRead) {
			t.Errorf("rare read tool %s must be deferred", deferredRead)
		}
		if !strings.Contains(prompt, "- "+deferredRead+"：") {
			t.Errorf("deferred read tool %s must be listed in prompt", deferredRead)
		}
	}
	if !strings.Contains(prompt, "可按需取用的只读工具：") {
		t.Fatalf("prompt missing deferred read section:\n%s", prompt)
	}
	// 低风险按需操作（如 rest_staff、join_rotation）在提示中保留 DirectNote。
	if !strings.Contains(prompt, "- rest_staff：") || !strings.Contains(prompt, ops.DirectNote) {
		t.Fatalf("deferred LowRisk op must preserve ops.DirectNote in prompt:\n%s", prompt)
	}
	if strings.Contains(prompt, "调用同样只创建草稿") {
		t.Fatalf("prompt must not claim all deferred ops only create drafts:\n%s", prompt)
	}
}

// 任何 fill_* 槽位填充工具自动留在默认工具列表（无需手工加入 defaultDraftToolList）。
func TestToolTrimAutoKeepsAllFillTools(t *testing.T) {
	_, api := humatest.New(t)
	reg := ops.NewRegistry(nil, api, time.Now)
	type emptyIn struct{}
	type emptyOut struct{}
	ops.Register(reg, ops.Operation[emptyIn, emptyOut]{
		Name: "fill_custom_flow", Summary: "测试填槽位", Kind: ops.Write,
		Permission: ops.LoggedIn, AI: ops.AIManageDraft,
		Handle: func(context.Context, ops.Env, *emptyIn) (*emptyOut, error) { return &emptyOut{}, nil },
	})
	caller := ops.Caller{StaffID: optest.OpenShop(t).Res.OwnerID}
	loaded, deferred := ai.SplitChatTools(reg, caller, nil)
	if !slices.Contains(toolNames(loaded), "fill_custom_flow") {
		t.Fatalf("fill_custom_flow must be in loaded: loaded=%v deferred=%v", toolNames(loaded), toolNames(deferred))
	}
	if slices.Contains(toolNames(deferred), "fill_custom_flow") {
		t.Fatalf("fill_custom_flow must not be deferred")
	}
}

// 通过 tool_search 取回按需只读工具（如 list_staff）后可以正常调用。
func TestToolTrimDeferredReadToolFetchedAndCallable(t *testing.T) {
	s := optest.OpenShop(t)
	answer, requests := askTrim(t, s, s.Owner, nil, func(call int, _ []ai.Message, _ []ops.Tool) (ai.Message, error) {
		switch call {
		case 1:
			return toolCall("s1", ai.ToolSearchName, `{"names":["list_staff"]}`), nil
		case 2:
			return toolCall("r1", "list_staff", `{}`), nil
		}
		return assistant("查到了。"), nil
	})
	if len(requests) != 3 {
		t.Fatalf("model calls = %d, want 3", len(requests))
	}
	if len(answer.Sources) != 1 || answer.Sources[0].Tool != "list_staff" || !answer.Sources[0].OK {
		t.Fatalf("sources = %+v", answer.Sources)
	}
}
