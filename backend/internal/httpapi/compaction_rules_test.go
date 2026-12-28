package httpapi_test

import (
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/optest"
)

// TestProductionCompactionRulesDeclarativeCoverage 确保全量业务操作注册后，关键作废/改价/合并操作都已通过 ops.Operation.Compaction 声明式暴露。
func TestProductionCompactionRulesDeclarativeCoverage(t *testing.T) {
	shop := optest.OpenShop(t)
	rules := shop.Registry.CompactionRules()

	wantEntities := map[string]string{
		"open_order":              "order",
		"get_order":               "order",
		"void_order":              "order",
		"merge_orders":            "order",
		"reprice_order_item":      "order",
		"checkout_orders":         "order",
		"create_appointment":      "appointment",
		"cancel_appointment":      "appointment",
		"cancel_my_appointment":   "appointment",
		"cancel_block":            "appointment",
		"create_draft":            "draft",
		"compose_draft":           "draft",
		"update_draft_params":     "draft",
		"reject_draft":            "draft",
		"open_card":               "card",
		"recharge_card":           "card",
		"adjust_card":             "card",
		"refund_card":             "card",
		"create_aftersale":        "aftersale",
		"reject_aftersale":        "aftersale",
		"issue_red_packet":        "red_packet",
		"revoke_red_packet":       "red_packet",
		"get_collection":          "collection",
		"cancel_collection":       "collection",
		"undo_ai_action":          "action",
		"create_customer":         "customer",
		"merge_customers":         "customer",
	}
	for name, entity := range wantEntities {
		meta, ok := rules[name]
		if !ok {
			t.Fatalf("missing CompactionMeta on production op %q", name)
		}
		if meta.Entity != entity {
			t.Fatalf("op %q entity = %q, want %q", name, meta.Entity, entity)
		}
	}
	for _, name := range []string{"void_order", "cancel_appointment", "cancel_my_appointment", "cancel_block", "reject_draft", "refund_card", "revoke_red_packet", "cancel_collection", "reject_aftersale", "undo_ai_action"} {
		if len(rules[name].Invalidates) == 0 {
			t.Fatalf("op %q must declare Invalidates keys", name)
		}
	}
	for _, name := range []string{"reprice_order_item", "add_order_item", "remove_order_item", "restore_order_item", "checkout_orders", "update_draft_params", "recharge_card", "adjust_card"} {
		if len(rules[name].MutatesAmount) == 0 {
			t.Fatalf("op %q must declare MutatesAmount keys", name)
		}
	}
	if len(rules["merge_orders"].MergeDropKeys) == 0 || len(rules["merge_orders"].MergeKeepKeys) == 0 {
		t.Fatalf("merge_orders must declare MergeKeepKeys and MergeDropKeys, got %+v", rules["merge_orders"])
	}
	if len(rules["merge_customers"].MergeDropKeys) == 0 {
		t.Fatalf("merge_customers must declare MergeDropKeys, got %+v", rules["merge_customers"])
	}
}
