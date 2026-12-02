package orders_test

import (
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/orders"
)

// pricedLine 建一个指定单价的项目行，用来凑出结账金额。
func (s *fixture) pricedLine(price string) orders.OrderItemInput {
	s.t.Helper()
	in := s.itemInput("按比例项目"+price, 0)
	in["price"] = price
	item := s.call("create_item", in, 200)
	return orders.OrderItemInput{ItemID: id(item["id"]), Staff: []orders.OrderItemStaffInput{}}
}

// wantConsume 断言一条消费流水的扣前、扣额和扣后。
func wantConsume(t *testing.T, entry any, pb, pd, pa, bb, bd, ba string) {
	t.Helper()
	l := entry.(map[string]any)
	if l["kind"] != "consume" || l["principal_before"] != pb || l["principal_delta"] != pd || l["principal_after"] != pa || l["bonus_before"] != bb || l["bonus_delta"] != bd || l["bonus_after"] != ba {
		t.Fatal(entry)
	}
}

func TestProportionalSplit(t *testing.T) {
	s := open(t)
	s.paymentSetting("card_deduction_order", "proportional")
	c := s.paymentCard(s.paymentType("余额卡", nil), "1111.47", "186.20")
	s.paid(s.customerOrder(s.pricedLine("48.00")), cardPayment(c, "48.00"))
	s.paid(s.customerOrder(s.pricedLine("96.00")), cardPayment(c, "96.00"))
	entries := s.consumeEntries(c)
	if len(entries) != 3 {
		t.Fatal(entries)
	}
	wantConsume(t, entries[1], "1111.47", "-41.12", "1070.35", "186.20", "-6.88", "179.32")
	wantConsume(t, entries[0], "1070.35", "-82.23", "988.12", "179.32", "-13.77", "165.55")
}

func TestProportionalTruncatesBonus(t *testing.T) {
	s := open(t)
	s.paymentSetting("card_deduction_order", "proportional")
	c := s.paymentCard(s.paymentType("余额卡", nil), "1", "2")
	s.paid(s.customerOrder(s.pricedLine("1.00")), cardPayment(c, "1.00"))
	wantConsume(t, s.consumeEntries(c)[0], "1.00", "-0.34", "0.66", "2.00", "-0.66", "1.34")
}

func TestProportionalOneSidedBalance(t *testing.T) {
	for _, tc := range []struct{ principal, bonus, pd, bd string }{
		{"100", "0", "-30.00", "0.00"},
		{"0", "100", "0.00", "-30.00"},
	} {
		s := open(t)
		s.paymentSetting("card_deduction_order", "proportional")
		c := s.paymentCard(s.paymentType("余额卡", nil), tc.principal, tc.bonus)
		s.paid(s.customerOrder(s.pricedLine("30.00")), cardPayment(c, "30.00"))
		l := s.consumeEntries(c)[0].(map[string]any)
		if l["principal_delta"] != tc.pd || l["bonus_delta"] != tc.bd {
			t.Fatal(tc, l)
		}
	}
}

func TestProportionalInsufficient(t *testing.T) {
	s := open(t)
	s.paymentSetting("card_deduction_order", "proportional")
	c := s.paymentCard(s.paymentType("余额卡", nil), "10", "10")
	o := s.customerOrder(s.checkoutLine())
	before := s.cardSnapshot()
	r := s.HTTPWithToken(t, s.Owner, "checkout_orders", checkoutInput(checkoutOrder(o, cardPayment(c, "100"))))
	if r.Status != 409 || r.Body["detail"] != "卡余额不足" || before != s.cardSnapshot() {
		t.Fatal(r)
	}
}

func TestProportionalTwoCardsAndChained(t *testing.T) {
	s := open(t)
	s.paymentSetting("card_deduction_order", "proportional")
	ct := s.paymentType("余额卡", nil)
	a, b := s.paymentCard(ct, "80", "50"), s.paymentCard(ct, "20", "60")
	o := s.customerOrder(s.checkoutLine())
	s.paid(o, cardPayment(a, "30"), cardPayment(a, "30"), cardPayment(b, "40"))
	ea, eb := s.consumeEntries(a), s.consumeEntries(b)
	if len(ea) != 3 || len(eb) != 2 {
		t.Fatal(ea, eb)
	}
	wantConsume(t, ea[1], "80.00", "-18.47", "61.53", "50.00", "-11.53", "38.47")
	wantConsume(t, ea[0], "61.53", "-18.46", "43.07", "38.47", "-11.54", "26.93")
	wantConsume(t, eb[0], "20.00", "-10.00", "10.00", "60.00", "-30.00", "30.00")
}

func TestProportionalVoidRestores(t *testing.T) {
	s := open(t)
	s.paymentSetting("card_deduction_order", "proportional")
	c := s.paymentCard(s.paymentType("余额卡", nil), "1111.47", "186.20")
	o := s.paid(s.customerOrder(s.pricedLine("48.00")), cardPayment(c, "48.00"))
	s.void(o)
	entries := s.consumeEntries(c)
	l := entries[0].(map[string]any)
	if len(entries) != 3 || l["kind"] != "void" || l["principal_delta"] != "41.12" || l["bonus_delta"] != "6.88" || l["principal_after"] != "1111.47" || l["bonus_after"] != "186.20" {
		t.Fatal(entries)
	}
}

func TestProportionalThenRefundPreview(t *testing.T) {
	s := open(t)
	s.paymentSetting("card_deduction_order", "proportional")
	s.paymentSetting("card_refund_bonus", "deduct_used")
	c := s.paymentCard(s.paymentType("卡", nil), "500", "500")
	s.paid(s.customerOrder(s.checkoutLine()), cardPayment(c, "100"))
	out := s.refundCard(c, "400.00")
	if out["bonus_deducted"] != "50.00" || out["bonus"] != "450.00" {
		t.Fatal(out)
	}
}
