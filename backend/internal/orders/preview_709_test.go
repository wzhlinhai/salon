package orders_test

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/orders"
)

// #709：preview_checkout 补齐前端不再自己算的东西——每行可用次卡与剩余次数、按哪张卡计价及原因、提交次卡抵扣后的待收。

func TestPreviewCheckoutExposesCountOptionsAndExpectedCash(t *testing.T) {
	s := open(t)
	s.SetNow(dayAt("2026-10-01"))
	s.paymentSetting("card_selection", "manual")
	lineA := s.line(1)
	lineB := orders.OrderItemInput{ItemID: id(s.call("create_item", s.itemInput("护理项目", 0), 200)["id"]), Staff: []orders.OrderItemStaffInput{}}
	lineC := orders.OrderItemInput{ItemID: id(s.call("create_item", s.itemInput("染发项目", 0), 200)["id"]), Staff: []orders.OrderItemStaffInput{}}
	// 三张次卡各对应一个项目：A 剩余 2+1；B 已用完（先消耗掉）；C 过期（adjust_card 设到营业日前）。
	// 注意 countCard 会建独立的卡类型，每个项目各自一张。
	cardA := s.countCard(lineA, "count", 2, 1)
	cardB := s.countCard(lineB, "count", 1, 0)
	// 用完 B 的一次次数。
	oB := s.customerOrder(lineB)
	s.paid(oB, countPayment(cardB, firstLine(oB), "100"))
	cardC := s.countCard(lineC, "count", 2, 0)
	s.call("adjust_card", map[string]any{"card_id": cardC["id"], "expiry": map[string]any{"expires_on": "2026-09-30"}, "reason": "过期"}, 200)
	// 一张已过期、一张用完、一张可用；订单挂 A、B、C 三个项目。
	o := s.customerOrder(lineA, lineB, lineC)
	// 手动计价卡：显式选一张储值卡 -> pricing_card_reason=explicit；不选 -> none。
	s.paymentSetting("card_selection", "manual")
	for _, ch := range s.Channels() {
		caller := s.MustCaller(s.Owner)
		got := ch.Call(t, caller, "preview_checkout", orders.PreviewCheckoutInput{OrderID: id(o["id"])})
		if got.Status != 200 {
			t.Fatal(ch.Name, got)
		}
		if got.Body["pricing_card_id"] != nil || got.Body["pricing_card_reason"] != "none" {
			t.Fatalf("%s: pricing card reason = %v / %v", ch.Name, got.Body["pricing_card_id"], got.Body["pricing_card_reason"])
		}
		// 行 A：一张可用卡，剩 3 次（2+1），抵扣金额 = 折后价 100。
		options := got.Body["count_options"].([]any)
		if len(options) != 1 {
			t.Fatalf("%s: count_options = %v, want only usable cardA (B used up, C expired)", ch.Name, options)
		}
		opt := options[0].(map[string]any)
		lineAID := firstLine(o)["id"]
		if opt["order_item_id"] != lineAID || opt["card_id"] != cardA["id"] || opt["paid_remaining"] != float64(2) || opt["gift_remaining"] != float64(1) || opt["remaining"] != float64(3) || opt["amount"] != "150.00" {
			t.Fatalf("%s: option = %v", ch.Name, opt)
		}
		if got.Body["expected_cash"] != "350.00" {
			t.Fatalf("%s: expected_cash = %v want 350.00 (net 350, no count submitted)", ch.Name, got.Body["expected_cash"])
		}
		// 提交一行次卡抵扣 150：待收变 200；提交超额（如 400）夹到 0。
		// 只报项目行与次卡；抵扣金额由后端按 count_options 的折后价 150 算，待收 350-150=200。
		in := orders.PreviewCheckoutInput{OrderID: id(o["id"]), CountPayments: []orders.PreviewCountPayment{{OrderItemID: id(lineAID), CardID: id(cardA["id"])}}}
		got = ch.Call(t, caller, "preview_checkout", in)
		if got.Status != 200 || got.Body["expected_cash"] != "200.00" {
			t.Fatalf("%s count submit: %v", ch.Name, got)
		}
		// 重复报同一（行,卡）只抵扣一次。
		in.CountPayments = append(in.CountPayments, in.CountPayments[0])
		got = ch.Call(t, caller, "preview_checkout", in)
		if got.Status != 200 || got.Body["expected_cash"] != "200.00" {
			t.Fatalf("%s count duplicate: %v", ch.Name, got)
		}
		// 报一张不可用（已用完的 B 卡）的抵扣不生效：待收仍 350。
		got = ch.Call(t, caller, "preview_checkout", orders.PreviewCheckoutInput{OrderID: id(o["id"]), CountPayments: []orders.PreviewCountPayment{{OrderItemID: id(lineAID), CardID: id(cardB["id"])}}})
		if got.Status != 200 || got.Body["expected_cash"] != "350.00" {
			t.Fatalf("%s count unavailable: %v", ch.Name, got)
		}
	}
	// 显式带一张九折计价卡：计价卡原因 explicit；次卡可用清单的抵扣金额按折后价（150*90%=135.00），不是标价；
	// 待收为折后的 315.00（3 行都参与 10% 折扣）。这条防「count option 金额没按折后价算」。
	discountCard := s.paymentCard(s.paymentType("九折卡", "90"), "1000", "0")
	for _, ch := range s.Channels() {
		got := ch.Call(t, s.MustCaller(s.Owner), "preview_checkout", orders.PreviewCheckoutInput{OrderID: id(o["id"]), CardID: new(id(discountCard["id"]))})
		if got.Status != 200 || got.Body["pricing_card_reason"] != "explicit" || got.Body["expected_cash"] != "315.00" {
			t.Fatalf("%s discount preview: %v", ch.Name, got)
		}
		options := got.Body["count_options"].([]any)
		if len(options) != 1 || options[0].(map[string]any)["amount"] != "135.00" {
			t.Fatalf("%s discount count option amount should be 135.00 (discounted), got %v", ch.Name, options)
		}
	}
	// 自动选计价卡（by_discount 有一张打折储值卡）：pricing_card_reason=auto。
	s2 := open(t)
	s2.paymentSetting("card_selection", "by_discount")
	s2.SetNow(time.Now())
	card2 := s2.paymentCard(s2.paymentType("折扣卡", "88"), "1000", "0")
	o2 := s2.customerOrder(s2.checkoutLine())
	for _, ch := range s2.Channels() {
		got := ch.Call(t, s2.MustCaller(s2.Owner), "preview_checkout", orders.PreviewCheckoutInput{OrderID: id(o2["id"]), AutoCard: true})
		if got.Status != 200 || got.Body["pricing_card_id"] != card2["id"] || got.Body["pricing_card_reason"] != "auto" {
			t.Fatalf("%s auto pricing reason/card: %v", ch.Name, got)
		}
		// 显式指定同一张卡 -> explicit。
		got = ch.Call(t, s2.MustCaller(s2.Owner), "preview_checkout", orders.PreviewCheckoutInput{OrderID: id(o2["id"]), CardID: new(id(card2["id"]))})
		if got.Status != 200 || got.Body["pricing_card_id"] != card2["id"] || got.Body["pricing_card_reason"] != "explicit" {
			t.Fatalf("%s explicit pricing reason: %v", ch.Name, got)
		}
	}
	_ = uuid.Nil
}
