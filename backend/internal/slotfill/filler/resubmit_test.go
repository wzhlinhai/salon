package filler_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/aiconversations"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/groupbuy"
	"github.com/wzhlinhai/salon/backend/internal/groupbuy/fakeprovider"
)

func (s *fillShop) openCountCard() {
	s.t.Helper()
	ct := s.Call(s.t, s.Owner, "create_card_type", map[string]any{"name": "剪发次卡", "kind": "count", "validity_kind": "none", "items": []any{map[string]any{"item_id": s.cut, "paid_count": 2, "gift_count": 0, "unit_price": "100"}}}, 200).Body
	s.Call(s.t, s.Owner, "open_card", map[string]any{"customer_id": s.zhang, "card_type_id": ct["id"], "principal": "0", "bonus": "0", "sales_staff_ids": []any{s.feng}, "payments": []any{map[string]any{"method": "cash", "amount": "200"}}}, 200)
}

func (s *fillShop) countOrder(second string, other map[string]any) map[string]any {
	s.t.Helper()
	return callFillTool(s.t, s, s.Owner, "fill_order", map[string]any{
		"customer": ref("张先生"), "items": []any{cutBy("剪发", "阿峰"), cutBy(second, "小李")},
		"checkout": map[string]any{"payments": []any{map[string]any{"method": "count"}, other}},
	})
}

func onlyChoice(t *testing.T, body map[string]any, path string) []any {
	t.Helper()
	if body["status"] != "choose" {
		t.Fatal(body)
	}
	fields := body["choices"].(map[string]any)["fields"].([]any)
	if len(fields) != 1 || fields[0].(map[string]any)["path"] != path {
		t.Fatal(fields)
	}
	return fields[0].(map[string]any)["candidates"].([]any)
}

func (s *fillShop) checkCountDraft(args map[string]any, index int) {
	s.t.Helper()
	done := s.Call(s.t, s.Owner, "submit_fill", args, 200).Body
	draft := drafted(s.t, done, "compose_draft")
	steps := draft["steps"].([]any)
	checkout := steps[1].(map[string]any)["params"].(map[string]any)["orders"].([]any)[0].(map[string]any)
	payment := checkout["payments"].([]any)[0].(map[string]any)
	if payment["method"] != "count" || payment["order_item_id"] != fmt.Sprintf("$1.items.%d.id", index) || payment["amount"] != "100.00" {
		s.t.Fatal(payment)
	}
}

const countPath = "checkout.payments[0].count_item"

func TestTrialCountDuplicateLines(t *testing.T) {
	s := newFillShop(t)
	s.openCountCard()
	body := s.countOrder("剪发", map[string]any{"method": "cash"})
	cands := onlyChoice(t, body, countPath)
	if len(cands) != 2 {
		t.Fatal(cands)
	}
	for i, c := range cands {
		candidate := c.(map[string]any)
		if !strings.Contains(candidate["hint"].(string), fmt.Sprintf("第 %d 行", i+1)) {
			t.Fatal(candidate)
		}
		s.checkCountDraft(s.pick(body, countPath, candidate["id"].(string)), i)
	}
}

func TestTrialCountOtherPayment(t *testing.T) {
	s := newFillShop(t)
	s.openCountCard()
	for _, name := range []string{"金卡", "银卡"} {
		ct := s.Call(t, s.Owner, "create_card_type", map[string]any{"name": name, "kind": "stored_value", "validity_kind": "none"}, 200).Body
		s.Call(t, s.Owner, "open_card", map[string]any{"customer_id": s.zhang, "card_type_id": ct["id"], "principal": "500", "bonus": "0", "sales_staff_ids": []any{s.feng}, "payments": []any{map[string]any{"method": "cash", "amount": "500"}}}, 200)
	}
	const path = "checkout.payments[1].card"
	body := s.countOrder("洗剪吹", map[string]any{"method": "card", "card": ref("卡")})
	cands := onlyChoice(t, body, path)
	if len(cands) != 2 {
		t.Fatal(cands)
	}
	// 唯一的项目也要写入稳定引用，不能靠下次兜底重选碰巧成功。
	countID := func(result map[string]any) string {
		first := result["choices"].(map[string]any)["payload"].(map[string]any)["checkout"].(map[string]any)["payments"].([]any)[0].(map[string]any)
		return first["count_item"].(map[string]any)["id"].(string)
	}
	again := s.countOrder("洗剪吹", map[string]any{"method": "card", "card": ref("卡")})
	if countID(body) != countID(again) {
		t.Fatal("重复试算的唯一扣次行引用发生变化")
	}
	s.checkCountDraft(s.pick(body, path, cands[0].(map[string]any)["id"].(string)), 0)
}

func TestLegacyTrialCountRechoose(t *testing.T) {
	s := newFillShop(t)
	s.openCountCard()
	body := s.countOrder("剪发", map[string]any{"method": "cash"})
	cands := onlyChoice(t, body, countPath)
	expired := uuid.NewString()
	cands[0].(map[string]any)["id"] = expired
	card := body["choices"].(map[string]any)
	card["slots"] = card["payload"]
	delete(card, "payload")
	args := s.pick(body, countPath, expired)
	next := s.Call(t, s.Owner, "submit_fill", args, 200).Body
	current := onlyChoice(t, next, countPath)
	if len(current) != 2 || current[0].(map[string]any)["id"] == expired {
		t.Fatal(current)
	}
	args["selections"] = map[string]string{countPath: current[1].(map[string]any)["id"].(string)}
	s.checkCountDraft(args, 1)
}

func (s *fillShop) platformChoices() (map[string]string, string, map[string]any) {
	t := s.t
	t.Helper()
	deals := map[string]string{}
	for _, platform := range []string{"meituan", "douyin"} {
		s.Groupbuy.Register(platform, fakeprovider.New(platform, s.Now()))
		deals[platform] = s.Call(t, s.Owner, "create_groupbuy_deal", map[string]any{"platform": platform, "name": platform + "剪发", "purchase_price": "59.90", "item_id": s.cut}, 200).Body["id"].(string)
		s.Call(t, s.Owner, "redeem_coupon", groupbuy.CouponRequest{Platform: platform, CouponCode: platform + "-001", Key: platform}, 200)
	}
	mt := s.Call(t, s.Owner, "get_redemption", groupbuy.LookupInput{Key: "meituan"}, 200).Body["id"].(string)
	input := map[string]any{"customer": ref("张先生"), "staff": []any{map[string]any{"who": ref("阿峰")}}}
	return deals, mt, input
}

func TestGroupbuyPlatformChoices(t *testing.T) {
	s := newFillShop(t)
	deals, mt, input := s.platformChoices()
	body := callFillTool(t, s, s.Owner, "fill_groupbuy_order", input)
	if cands := onlyChoice(t, body, "redemption"); len(cands) != 2 {
		t.Fatal(cands)
	}
	check := func(args map[string]any) {
		t.Helper()
		done := s.Call(t, s.Owner, "submit_fill", args, 200).Body
		params := drafted(t, done, "open_groupbuy_order")["params"].(map[string]any)
		if params["redemption_id"] != mt || params["deal_id"] != deals["meituan"] {
			t.Fatal(params)
		}
	}
	check(s.pick(body, "redemption", mt))
	// 原来的卡片同时给了两个平台的商品，两个选择各自在候选内。
	card := body["choices"].(map[string]any)
	slots := card["payload"].(map[string]any)
	slots["deal"] = ref("团购商品")
	card["groupbuy"] = slots
	card["slots"] = map[string]any{}
	delete(card, "payload")
	card["fields"] = append(card["fields"].([]any), map[string]any{"path": "deal", "candidates": []any{map[string]any{"id": deals["meituan"]}, map[string]any{"id": deals["douyin"]}}})
	check(s.saved(s.Owner, card, map[string]string{"redemption": mt, "deal": deals["douyin"]}))
	// 同平台有多个商品时，旧组合要重新选商品，保留刚才选中的券。
	second := s.Call(t, s.Owner, "create_groupbuy_deal", map[string]any{"platform": "meituan", "name": "美团剪发二", "purchase_price": "69.90", "item_id": s.cut}, 200).Body["id"]
	args := s.saved(s.Owner, card, map[string]string{"redemption": mt, "deal": deals["douyin"]})
	next := s.Call(t, s.Owner, "submit_fill", args, 200).Body
	cands := onlyChoice(t, next, "deal")
	if len(cands) != 2 {
		t.Fatal(cands)
	}
	for _, c := range cands {
		if id := c.(map[string]any)["id"]; id != deals["meituan"] && id != second {
			t.Fatal(cands)
		}
	}
	args["selections"] = map[string]string{"deal": deals["meituan"]}
	check(args)
	input["redemption"] = map[string]any{"text": "美团券", "id": mt}
	input["deal"] = map[string]any{"text": "抖音商品", "id": deals["douyin"]}
	if r := s.AI(t, s.MustCaller(s.Owner), "fill_groupbuy_order", input); r.Status != 422 || !strings.Contains(r.Detail(), "deal.id 不是本店启用的团购商品；不确定就不要填编号") {
		t.Fatal(r)
	}
}

func TestStandaloneCountLineIDs(t *testing.T) {
	s := newFillShop(t)
	s.openCountCard()
	line := func(staff uuid.UUID) map[string]any {
		return map[string]any{"item_id": s.cut, "staff": []any{map[string]any{"staff_id": staff, "slot": 1}}}
	}
	order := s.Call(t, s.Owner, "open_order", map[string]any{"customer_id": s.zhang, "gender": "male", "designated": true, "items": []any{line(s.feng), line(s.li)}}, 200).Body
	count := map[string]any{"method": "count"}
	input := map[string]any{"order_id": order["id"], "payments": []any{count, map[string]any{"method": "cash"}}}
	body := callFillTool(t, s, s.Owner, "fill_checkout", input)
	const path = "payments[0].count_item"
	cands := onlyChoice(t, body, path)
	lines := order["items"].([]any)
	if len(cands) != 2 || cands[0].(map[string]any)["id"] != lines[0].(map[string]any)["id"] || cands[1].(map[string]any)["id"] != lines[1].(map[string]any)["id"] {
		t.Fatal(cands, lines)
	}
	picked := lines[1].(map[string]any)["id"].(string)
	draft := drafted(t, s.Call(t, s.Owner, "submit_fill", s.pick(body, path, picked), 200).Body, "checkout_orders")
	payments := draft["params"].(map[string]any)["orders"].([]any)[0].(map[string]any)["payments"].([]any)
	if payments[0].(map[string]any)["order_item_id"] != picked {
		t.Fatal(payments)
	}
	count["count_item"] = map[string]any{"text": "剪发", "id": uuid.New()}
	if r := s.AI(t, s.MustCaller(s.Owner), "fill_checkout", input); r.Status != 422 || !strings.Contains(r.Detail(), "count_item.id 不是这张单上有效的项目行") {
		t.Fatal(r)
	}
}

func TestExplicitCountBeforeItemChoice(t *testing.T) {
	s := newFillShop(t)
	s.openCountCard()
	count := map[string]any{"method": "count", "count_item": map[string]any{"text": "剪发", "id": uuid.New()}}
	body := callFillTool(t, s, s.Owner, "fill_order", map[string]any{"customer": ref("张先生"), "items": []any{cutBy("剪", "阿峰")}, "checkout": map[string]any{"payments": []any{count}}})
	onlyChoice(t, body, "items[0].item")
	card := body["choices"].(map[string]any)
	for _, legacy := range []bool{false, true} {
		if legacy {
			card["slots"] = card["payload"]
			delete(card, "payload")
		}
		args := s.pick(body, "items[0].item", s.cut.String())
		if r := s.HTTPWithToken(t, s.Owner, "submit_fill", args); r.Status != 422 || !strings.Contains(r.Detail(), "count_item.id 不是这张单上有效的项目行") {
			t.Fatal(legacy, r)
		}
	}
}

func TestExplicitDealBeforeCouponChoice(t *testing.T) {
	s := newFillShop(t)
	deals, mt, input := s.platformChoices()
	const msg = "deal.id 不是本店启用的团购商品；不确定就不要填编号"
	input["deal"] = map[string]any{"text": "错商品", "id": uuid.New()}
	if r := s.AI(t, s.MustCaller(s.Owner), "fill_groupbuy_order", input); r.Status != 422 || !strings.Contains(r.Detail(), msg) {
		t.Fatal(r)
	}
	input["deal"] = map[string]any{"text": "抖音商品", "id": deals["douyin"]}
	body := callFillTool(t, s, s.Owner, "fill_groupbuy_order", input)
	onlyChoice(t, body, "redemption")
	card := body["choices"].(map[string]any)
	for _, legacy := range []bool{false, true} {
		if legacy {
			card["groupbuy"] = card["payload"]
			delete(card, "payload")
		}
		args := s.pick(body, "redemption", mt)
		if r := s.HTTPWithToken(t, s.Owner, "submit_fill", args); r.Status != 422 || !strings.Contains(r.Detail(), msg) {
			t.Fatal(legacy, r)
		}
	}
}

func (s *fillShop) missingPayload(args map[string]any, question string) (uuid.UUID, map[string]any) {
	t := s.t
	t.Helper()
	done := s.Call(t, s.Owner, "submit_fill", args, 200).Body
	if done["status"] != "missing" || !strings.Contains(done["ask"].(string), question) {
		t.Fatal(done)
	}
	var id uuid.UUID
	var raw []byte
	if err := s.Pool.QueryRow(t.Context(), "SELECT conversation_id, choices FROM ai_conversation_messages WHERE id=$1", args["message_id"]).Scan(&id, &raw); err != nil {
		t.Fatal(err)
	}
	var cards []map[string]any
	if err := json.Unmarshal(raw, &cards); err != nil {
		t.Fatal(err)
	}
	return id, cards[0]["payload"].(map[string]any)
}

func TestLegacyDealMissingStaff(t *testing.T) {
	s := newFillShop(t)
	deals, mt, input := s.platformChoices()
	staff := input["staff"]
	delete(input, "staff")
	body := callFillTool(t, s, s.Owner, "fill_groupbuy_order", input)
	card := body["choices"].(map[string]any)
	slots := card["payload"].(map[string]any)
	slots["deal"] = ref("团购商品")
	card["tool_call_id"] = "tc"
	card["groupbuy"] = slots
	delete(card, "payload")
	card["fields"] = append(card["fields"].([]any), map[string]any{"path": "deal", "candidates": []any{map[string]any{"id": deals["douyin"]}, map[string]any{"id": deals["meituan"]}}})
	args := s.saved(s.Owner, card, map[string]string{"redemption": mt, "deal": deals["douyin"]})
	id, payload := s.missingPayload(args, "谁做")
	if payload["deal"].(map[string]any)["id"] != deals["meituan"] {
		t.Fatal(payload)
	}
	var history aiconversations.History
	ctx := t.Context()
	err := db.InTenant(ctx, s.Pool, s.Res.TenantID, func(q *dbgen.Queries) error {
		var err error
		history, err = aiconversations.LoadHistory(ctx, q, s.Res.StoreID, id, 999)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	var summary string
	for _, m := range history.Messages {
		if strings.HasPrefix(m.Content, aiconversations.SelectedSlotsPrefix) {
			summary += m.Content
		}
	}
	if !strings.Contains(summary, deals["meituan"]) || !strings.Contains(summary, mt) || strings.Contains(summary, deals["douyin"]) {
		t.Fatal(history)
	}
	payload["staff"] = staff
	params := drafted(t, callFillTool(t, s, s.Owner, "fill_groupbuy_order", payload), "open_groupbuy_order")["params"].(map[string]any)
	if params["deal_id"] != deals["meituan"] || params["redemption_id"] != mt {
		t.Fatal(params)
	}
}

func TestLegacyCountMissingPacket(t *testing.T) {
	s := newFillShop(t)
	s.openCountCard()
	body := s.countOrder("剪发", map[string]any{"method": "cash"})
	expired := uuid.NewString()
	onlyChoice(t, body, countPath)[0].(map[string]any)["id"] = expired
	card := body["choices"].(map[string]any)
	slots := card["payload"].(map[string]any)
	slots["items"].([]any)[1] = cutBy("洗剪吹", "小李")
	slots["checkout"].(map[string]any)["payments"].([]any)[1] = map[string]any{"method": "red_packet"}
	card["slots"] = slots
	delete(card, "payload")
	_, payload := s.missingPayload(s.pick(body, countPath, expired), "顾客没有可用的红包")
	first := payload["checkout"].(map[string]any)["payments"].([]any)[0].(map[string]any)
	if first["count_item"].(map[string]any)["id"] != uuid.NewSHA1(s.cut, []byte("fill_order/items/0")).String() {
		t.Fatal(first)
	}
}
