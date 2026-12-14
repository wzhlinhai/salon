package cards_test

import (
	"strings"
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/optest"
)

// preview 直接放一张草稿（起草会试跑，规则不成立的建不出来）再读 get_draft，返回代码预览和预览错误。
func (s *fixture) preview(op string, params any) (map[string]any, any) {
	s.t.Helper()
	got := s.InsertDraft(s.t, s.Owner, op, params)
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

func titleHas(t *testing.T, p map[string]any, parts ...string) {
	t.Helper()
	title, _ := p["title"].(string)
	for _, part := range parts {
		if !strings.Contains(title, part) {
			t.Fatalf("title %q lacks %q", title, part)
		}
	}
}

func TestOpenCardPreview(t *testing.T) {
	s := open(t)
	p, perr := s.preview("open_card", s.opening())
	if perr != nil {
		t.Fatal(p, perr)
	}
	titleHas(t, p, "顾客", "开", "收款 ¥1234.56")
	if previewRow(p, "本金") != "¥0.00 → ¥1234.56" || previewRow(p, "赠送金") != "¥0.00 → ¥0.50" || previewRow(p, "应收") != "¥1234.56" {
		t.Fatal(p)
	}
	bad := s.opening()
	bad["payments"] = cashPayment("1")
	if p, perr = s.preview("open_card", bad); p != nil || perr == nil {
		t.Fatal(p, perr)
	}
}

func TestOpenPackageDraftMatchesConfirmedCard(t *testing.T) {
	s := open(t)
	item := s.item("剪发")
	ct := s.call("create_card_type", countType("星光", "package", countItem(item)), 200)
	in := s.opening()
	in["card_type_id"], in["principal"], in["bonus"], in["payments"] = ct["id"], "88.00", "22.00", cashPayment("211.40")
	before := snapshot(t, s)
	r := s.AI(t, s.MustCaller(s.Owner), "open_card", in)
	d := optest.RequireDraftCreated(t, r, before == snapshot(t, s))
	got := s.call("get_draft", map[string]any{"id": d["id"]}, 200)
	p := got["preview"].(map[string]any)
	titleHas(t, p, "「星光」套餐", "收款 ¥211.40")
	if previewRow(p, "本金") != "¥0.00 → ¥88.00" || previewRow(p, "赠送金") != "¥0.00 → ¥22.00" ||
		previewRow(p, "剪发") != "0 → 购买 10 次，赠送 3 次" || previewRow(p, "应收") != "¥211.40" {
		t.Fatal(p)
	}
	s.call("confirm_draft", map[string]any{"id": got["id"], "version": got["version"]}, 200)
	cards := s.call("list_customer_cards", map[string]any{"customer_id": s.customer}, 200)["items"].([]any)
	if len(cards) != 1 {
		t.Fatal(cards)
	}
	card := cards[0].(map[string]any)
	items := card["items"].([]any)
	if card["kind"] != "package" || card["principal"] != "88.00" || card["bonus"] != "22.00" || len(items) != 1 {
		t.Fatal(card)
	}
	if row := items[0].(map[string]any); row["item_id"] != item || row["paid_remaining"] != float64(10) || row["gift_remaining"] != float64(3) {
		t.Fatal(row)
	}
}

func TestRechargeCardPreview(t *testing.T) {
	s := open(t)
	card := s.call("open_card", s.opening(), 200)
	p, perr := s.preview("recharge_card", s.recharge(card["id"]))
	if perr != nil {
		t.Fatal(p, perr)
	}
	titleHas(t, p, "充值本金 ¥0.50", "赠送 ¥1234.56")
	if previewRow(p, "本金") != "¥1234.56 → ¥1235.06" || previewRow(p, "赠送金") != "¥0.50 → ¥1235.06" {
		t.Fatal(p)
	}
	bad := s.recharge(card["id"])
	bad["payments"] = cashPayment("9")
	if p, perr = s.preview("recharge_card", bad); p != nil || perr == nil {
		t.Fatal(p, perr)
	}
}

func TestAdjustCardPreview(t *testing.T) {
	s := open(t)
	card := s.call("open_card", s.opening(), 200)
	p, perr := s.preview("adjust_card", map[string]any{"card_id": card["id"], "principal": "1000.00", "reason": "核对"})
	if perr != nil {
		t.Fatal(p, perr)
	}
	titleHas(t, p, "更正", "本金 ¥1234.56 → ¥1000.00")
	if previewRow(p, "本金") != "¥1234.56 → ¥1000.00" || previewRow(p, "赠送金") != "¥0.50 → ¥0.50" || previewRow(p, "原因") != "核对" {
		t.Fatal(p)
	}
	if p, perr = s.preview("adjust_card", map[string]any{"card_id": card["id"], "principal": "1234.56", "reason": "核对"}); p != nil || perr == nil {
		t.Fatal(p, perr)
	}
}

func TestRefundCardPreview(t *testing.T) {
	s := open(t)
	card := s.call("open_card", s.opening(), 200)
	p, perr := s.preview("refund_card", map[string]any{"card_id": card["id"], "method": "cash", "amount": "1234.56"})
	if perr != nil {
		t.Fatal(p, perr)
	}
	titleHas(t, p, "整卡退款 ¥1234.56")
	if previewRow(p, "本金") != "¥1234.56 → ¥0.00" || previewRow(p, "赠送金") != "¥0.50 → ¥0.00" || previewRow(p, "卡状态") != "有效 → 已退" {
		t.Fatal(p)
	}
	if p, perr = s.preview("refund_card", map[string]any{"card_id": card["id"], "method": "cash", "amount": "1.00"}); p != nil || perr == nil {
		t.Fatal(p, perr)
	}
}

func TestTransferCardBalancePreview(t *testing.T) {
	s := open(t)
	a := s.call("open_card", s.opening(), 200)
	b := s.call("open_card", s.opening(), 200)
	p, perr := s.preview("transfer_card_balance", transfer(a["id"], b["id"]))
	if perr != nil {
		t.Fatal(p, perr)
	}
	if previewRow(p, "转出卡本金") != "¥1234.56 → ¥1224.56" || previewRow(p, "转入卡本金") != "¥1234.56 → ¥1244.56" || previewRow(p, "转出卡赠送金") != "¥0.50 → ¥0.25" || previewRow(p, "转入卡赠送金") != "¥0.50 → ¥0.75" {
		t.Fatal(p)
	}
	if p, perr = s.preview("transfer_card_balance", transfer(a["id"], a["id"])); p != nil || perr == nil {
		t.Fatal(p, perr)
	}
}

func TestUpgradeCardPreview(t *testing.T) {
	s := open(t)
	card := s.call("open_card", s.opening(), 200)
	target := s.call("create_card_type", typeInput("高级"), 200)
	in := upgrade(card["id"], target["id"])
	in["principal"], in["bonus"], in["sales_staff_ids"] = "25.50", "2.00", []any{s.Res.OwnerID}
	in["payments"] = cashPayment("25.50")
	p, perr := s.preview("upgrade_card", in)
	if perr != nil {
		t.Fatal(p, perr)
	}
	titleHas(t, p, "补差价 ¥25.50", "升级为「高级」")
	if previewRow(p, "卡类型") != "储值 → 高级" || previewRow(p, "本金") != "¥1234.56 → ¥1260.06" || previewRow(p, "赠送金") != "¥0.50 → ¥2.50" {
		t.Fatal(p)
	}
	if p, perr = s.preview("upgrade_card", upgrade(card["id"], card["card_type_id"])); p != nil || perr == nil {
		t.Fatal(p, perr)
	}
}
