package collections_test

import (
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/optest"
)

func TestCollectionChangePreviews(t *testing.T) {
	s := optest.OpenShop(t)
	row := initiate(t, s, "cash", order(t, s))
	p, perr := s.DraftPreview(t, s.Owner, "cancel_collection", map[string]any{"id": row.ID})
	if perr != nil || p["title"] != "撤销一笔现金收款 ¥10.00" || optest.PreviewRow(p, "收款状态") != "已收款 → 已撤销" || optest.PreviewRow(p, "收款金额") != "¥10.00" {
		t.Fatal(p, perr)
	}
	p, perr = s.DraftPreview(t, s.Owner, "refund_collection", map[string]any{"id": row.ID, "reason": "退货"})
	if perr != nil || p["title"] != "退款一笔现金收款 ¥10.00" || optest.PreviewRow(p, "收款状态") != "已收款 → 已退款" || optest.PreviewRow(p, "原因") != "退货" {
		t.Fatal(p, perr)
	}
	// 规则拒绝：退款要填原因；已撤销的收款不能再退款。
	if p, perr = s.DraftPreview(t, s.Owner, "refund_collection", map[string]any{"id": row.ID, "reason": "  "}); p != nil || perr != "请填写退款原因" {
		t.Fatal(p, perr)
	}
	call(t, s, "cancel_collection", map[string]any{"id": row.ID})
	if p, perr = s.DraftPreview(t, s.Owner, "refund_collection", map[string]any{"id": row.ID, "reason": "退货"}); p != nil || perr != "收款状态不能转换：cancelled → refunded" {
		t.Fatal(p, perr)
	}
}
