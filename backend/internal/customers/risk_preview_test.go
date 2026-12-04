package customers_test

import (
	"strings"
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/optest"
)

func TestMergeCustomersPreview(t *testing.T) {
	s := open(t)
	keep := s.create(map[string]any{"name": "保留者", "phone": "13800131234"})
	merged := s.create(map[string]any{"name": "并入者", "phone": "13900131234"})
	item := s.call("create_item", map[string]any{"name": "剪发", "price": "100.00", "discountable": true, "labor_fee_amount": nil, "labor_fee_percent": nil, "positions": []any{}, "level_prices": []any{}}, 200)
	for _, c := range []map[string]any{keep, merged, merged} {
		s.call("open_order", map[string]any{"customer_id": c["id"], "gender": "female", "designated": false, "items": []any{map[string]any{"item_id": item["id"], "staff": []any{}}}}, 200)
	}
	s.call("add_safety_label", map[string]any{"customer_id": merged["id"], "kind": "allergy", "source": "customer_said", "observed_on": "2020-01-01"}, 200)
	p, perr := s.DraftPreview(t, s.Owner, "merge_customers", map[string]any{"keep_id": keep["id"], "merged_id": merged["id"]})
	if perr != nil || p["title"] != "把顾客 并入者 合并进 保留者，合并后不能撤销" || optest.PreviewRow(p, "并入方") != "并入者：正常 → 已合并" ||
		optest.PreviewRow(p, "保留方") != "保留者" || optest.PreviewRow(p, "订单") != "1 条 → 3 条" ||
		optest.PreviewRow(p, "安全标签") != "0 条 → 1 条" || optest.PreviewRow(p, "卡") != "0 条 → 0 条" {
		t.Fatal(p, perr)
	}
	if strings.Contains(p["title"].(string), "1380") || strings.Contains(p["title"].(string), "1390") {
		t.Fatal("preview leaks a phone number", p)
	}
	if p, perr = s.DraftPreview(t, s.Owner, "merge_customers", map[string]any{"keep_id": keep["id"], "merged_id": keep["id"]}); p != nil || perr == nil || !strings.Contains(perr.(string), "不能合并同一位顾客") {
		t.Fatal(p, perr)
	}
	s.call("merge_customers", map[string]any{"keep_id": keep["id"], "merged_id": merged["id"]}, 200)
	if p, perr = s.DraftPreview(t, s.Owner, "merge_customers", map[string]any{"keep_id": keep["id"], "merged_id": merged["id"]}); p != nil || perr == nil || !strings.Contains(perr.(string), "该顾客已合并到另一位顾客") {
		t.Fatal(p, perr)
	}
}
