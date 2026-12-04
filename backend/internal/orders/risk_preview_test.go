package orders_test

import (
	"strings"
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/orders"
)

// riskPreview 起草一份草稿再读 get_draft，返回代码预览和预览错误。
func (s *fixture) riskPreview(op string, params any) (map[string]any, any) {
	s.t.Helper()
	d := s.call("create_draft", map[string]any{"operation": op, "params": params, "summary": "", "utterance": ""}, 200)
	got := s.call("get_draft", map[string]any{"id": d["id"]}, 200)
	p, _ := got["preview"].(map[string]any)
	return p, got["preview_error"]
}

func previewRow(p map[string]any, label string) string {
	for _, raw := range p["rows"].([]any) {
		r := raw.(map[string]any)
		if r["label"] == label {
			return r["value"].(string)
		}
	}
	return ""
}

func itemArgs(o map[string]any) map[string]any {
	return map[string]any{"order_id": o["id"], "order_item_id": firstLine(o)["id"]}
}

func TestOpenAndAddItemPreviewTitleAndRows(t *testing.T) {
	s := open(t)
	p, perr := s.previewDraft(s.line(1)), any(nil)
	got := s.call("get_draft", map[string]any{"id": p["id"]}, 200)
	pv := got["preview"].(map[string]any)
	if perr != nil || !strings.HasSuffix(pv["title"].(string), "开单：1 个项目，应收 ¥150.00") || previewRow(pv, "应收") != "¥150.00" || len(pv["lines"].([]any)) != 1 {
		t.Fatal(pv)
	}
	o := s.customerOrder(s.line(1))
	pv, pe := s.riskPreview("add_order_item", map[string]any{"order_id": o["id"], "item": map[string]any{"item_id": s.item, "staff": []any{map[string]any{"slot": 1, "staff_id": s.employee}}}})
	if pe != nil || !strings.Contains(pv["title"].(string), "加项目") || previewRow(pv, "应收") != "¥150.00 → ¥300.00" {
		t.Fatal(pv, pe)
	}
}

func TestRemoveOrderItemPreview(t *testing.T) {
	s := open(t)
	o := s.customerOrder(s.line(1))
	p, perr := s.riskPreview("remove_order_item", itemArgs(o))
	if perr != nil || !strings.Contains(p["title"].(string), "去掉项目「剪发」") || previewRow(p, "应收") != "¥150.00 → ¥0.00" {
		t.Fatal(p, perr)
	}
	s.edit("remove_order_item", itemArgs(o), 200)
	if p, perr = s.riskPreview("remove_order_item", itemArgs(o)); p != nil || perr != "项目已去掉" {
		t.Fatal(p, perr)
	}
}

func TestRepriceOrderItemPreview(t *testing.T) {
	s := open(t)
	o := s.customerOrder(s.line(1))
	in := itemArgs(o)
	in["price"], in["reason"] = "88.00", "现场改价"
	p, perr := s.riskPreview("reprice_order_item", in)
	if perr != nil || !strings.Contains(p["title"].(string), "¥150.00 → ¥88.00") || previewRow(p, "项目价格") != "¥150.00 → ¥88.00" || previewRow(p, "应收") != "¥150.00 → ¥88.00" || previewRow(p, "原因") != "现场改价" {
		t.Fatal(p, perr)
	}
	s.edit("remove_order_item", itemArgs(o), 200)
	if p, perr = s.riskPreview("reprice_order_item", in); p != nil || perr != "项目已去掉" {
		t.Fatal(p, perr)
	}
}

func TestSetOrderItemStaffPreview(t *testing.T) {
	s := open(t)
	o := s.customerOrder(s.line(1))
	other, _ := s.Hire("乙员工", "003", "risk-other")
	in := itemArgs(o)
	in["staff"] = []orders.OrderItemStaffInput{{Slot: 1, StaffID: other}}
	p, perr := s.riskPreview("set_order_item_staff", in)
	if perr != nil || !strings.Contains(p["title"].(string), "更换做的人") || previewRow(p, "岗位 1") != "首席员工 → 乙员工" || previewRow(p, "项目价格") != "¥150.00 → ¥100.00" || previewRow(p, "应收") != "¥150.00 → ¥100.00" {
		t.Fatal(p, perr)
	}
	s.edit("remove_order_item", itemArgs(o), 200)
	if p, perr = s.riskPreview("set_order_item_staff", in); p != nil || perr != "项目已去掉" {
		t.Fatal(p, perr)
	}
}

func TestSetPaidItemStaffPreview(t *testing.T) {
	s := open(t)
	o := s.paid(s.customerOrder(s.performanceLine(100)), payment("cash", "100"))
	other, _ := s.Hire("接替员工", "004", "risk-paid")
	in := paidStaffInput(id(o["id"]), id(firstLine(o)["id"]), orders.OrderItemStaffInput{Slot: 1, StaffID: other})
	p, perr := s.riskPreview("set_paid_item_staff", in)
	if perr != nil || !strings.HasSuffix(p["title"].(string), "更换做的人，业绩和提成改记给新员工") || previewRow(p, "项目实收") != "¥100.00（不变）" || !strings.Contains(previewRow(p, "岗位 1"), " → ") {
		t.Fatal(p, perr)
	}
	same := paidStaffInput(id(o["id"]), id(firstLine(o)["id"]), orders.OrderItemStaffInput{Slot: 1, StaffID: s.Res.OwnerID})
	if p, perr = s.riskPreview("set_paid_item_staff", same); p != nil || perr != "做的人没有变化" {
		t.Fatal(p, perr)
	}
}

func TestVoidOrderPreview(t *testing.T) {
	s := open(t)
	o := s.paid(s.customerOrder(s.performanceLine(100)), payment("cash", "100"))
	p, perr := s.riskPreview("void_order", voidInput(o))
	if perr != nil || !strings.HasSuffix(p["title"].(string), "已结账的单，实收 ¥100.00 全部退回") || previewRow(p, "单状态") != "已结账 → 已撤" || previewRow(p, "实收") != "¥100.00 → ¥0.00" || previewRow(p, "业绩和提成") != "整单冲回" {
		t.Fatal(p, perr)
	}
	s.void(o)
	if p, perr = s.riskPreview("void_order", voidInput(o)); p != nil || perr == nil {
		t.Fatal(p, perr)
	}
}

func TestCheckoutOrdersPreview(t *testing.T) {
	s := open(t)
	o := s.customerOrder(s.checkoutLine())
	p, perr := s.riskPreview("checkout_orders", checkoutInput(checkoutOrder(o, payment("cash", "100"))))
	if perr != nil || !strings.HasSuffix(p["title"].(string), "的挂单结账，实收 ¥100.00") || previewRow(p, "应收") != "¥100.00" || previewRow(p, "实收") != "¥100.00" {
		t.Fatal(p, perr)
	}
	if p, perr = s.riskPreview("checkout_orders", checkoutInput(checkoutOrder(o, payment("cash", "50")))); p != nil || perr == nil {
		t.Fatal(p, perr)
	}
}
