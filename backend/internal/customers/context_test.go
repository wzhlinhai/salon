package customers_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/perm"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

func TestLookupCustomerContextByQueryAndID(t *testing.T) {
	s := open(t)
	now := time.Date(2026, 4, 10, 10, 0, 0, 0, settings.Location)
	s.SetNow(now)

	// 准备顾客档案（含发质、喜好、别名）、有效卡、挂单、近期已结账单和未来预约。
	cust := s.create(map[string]any{
		"name":   "张美丽",
		"phone":  "13812345678",
		"gender": "female",
	})
	cid := cust["id"].(string)
	s.call("update_customer_profile", map[string]any{
		"id":           cid,
		"name":         "张美丽",
		"gender":       "female",
		"hair_texture": "细软偏油",
		"preferences":  "喜欢自然蓬松",
		"dislikes":     "不喜欢太短",
	}, 200)
	s.call("set_customer_aliases", map[string]any{"id": cid, "aliases": []string{"张姐"}}, 200)

	// 开储值卡。
	ct := s.call("create_card_type", map[string]any{"name": "金卡", "kind": "stored_value", "validity_kind": "none"}, 200)
	s.call("open_card", map[string]any{
		"customer_id":     cid,
		"card_type_id":    ct["id"],
		"principal":       "1000.00",
		"bonus":           "200.00",
		"payments":        []any{map[string]any{"method": "wechat", "amount": "1000.00"}},
		"sales_staff_ids": []any{s.Res.OwnerID},
	}, 200)

	// 创建项目、挂单和已结账单。
	item := s.call("create_item", map[string]any{
		"name": "洗剪吹", "price": "120.00", "discountable": true,
		"labor_fee_amount": nil, "labor_fee_percent": nil,
		"positions": []any{}, "level_prices": []any{},
	}, 200)
	openOrder := s.call("open_order", map[string]any{
		"customer_id": cid, "gender": "female", "designated": true,
		"items": []any{map[string]any{"item_id": item["id"], "staff": []any{}}},
	}, 200)
	paidOrder := s.call("open_order", map[string]any{
		"customer_id": cid, "gender": "female", "designated": false,
		"items": []any{map[string]any{"item_id": item["id"], "staff": []any{}}},
	}, 200)
	s.call("checkout_orders", map[string]any{
		"orders": []any{map[string]any{
			"order_id": paidOrder["id"],
			"payments": []any{map[string]any{"method": "cash", "amount": "120.00"}},
		}},
	}, 200)

	// 创建未来预约。
	s.call("create_appointment", map[string]any{
		"customer_id": cid,
		"staff_id":    s.Res.OwnerID,
		"items":       []any{map[string]any{"item_id": item["id"]}},
		"starts_at":   now.Add(2 * time.Hour).Format(time.RFC3339),
		"note":        "提前五分钟到",
	}, 200)

	owner := s.MustCaller(s.Owner)
	for _, ch := range s.Channels() {
		t.Run(ch.Name, func(t *testing.T) {
			for _, in := range []map[string]any{
				{"customer_id": cid},
				{"query": "张美丽"},
				{"query": "张姐"},
				{"query": "13812345678"},
				{"query": "5678"},
			} {
				r := ch.Call(t, owner, "lookup_customer_context", in)
				assertEqual(t, r.Status, 200)
				assertEqual(t, r.Body["status"], "found")
				if _, hasHint := r.Body["hint"]; hasHint {
					t.Fatalf("found response should not carry hint: %v", r.Body["hint"])
				}
				profile := r.Body["customer"].(map[string]any)
				assertEqual(t, profile["id"], cid)
				assertEqual(t, profile["hair_texture"], "细软偏油")
				assertEqual(t, profile["preferences"], "喜欢自然蓬松")
				assertEqual(t, len(profile["aliases"].([]any)), 1)
				// ChannelAI 永不返回完整手机号。
				if ch.Name == "ai" {
					assertEqual(t, profile["phone_masked"], true)
					if strings.Contains(profile["phone"].(string), "13812345678") {
						t.Fatalf("ai channel leaked full phone: %v", profile["phone"])
					}
				} else {
					assertEqual(t, profile["phone"], "13812345678")
				}
				cards := r.Body["active_cards"].([]any)
				assertEqual(t, len(cards), 1)
				assertEqual(t, cards[0].(map[string]any)["balance"], "1200.00")

				opens := r.Body["open_orders"].([]any)
				assertEqual(t, len(opens), 1)
				assertEqual(t, opens[0].(map[string]any)["id"], openOrder["id"])

				paids := r.Body["recent_paid_orders"].([]any)
				assertEqual(t, len(paids), 1)
				assertEqual(t, paids[0].(map[string]any)["id"], paidOrder["id"])

				appts := r.Body["upcoming_appointments"].([]any)
				assertEqual(t, len(appts), 1)
			}
		})
	}
}

func TestLookupCustomerContextAmbiguousScopeAndRules(t *testing.T) {
	s := open(t)
	staffID, staffToken := s.Hire("发型师甲", "101", "ctx-stylist", s.Role("发型师"))
	otherID, _ := s.Hire("发型师乙", "102", "ctx-other", s.Role("发型师"))

	c1 := s.create(map[string]any{"name": "王一", "phone": "13900001111"})
	c2 := s.create(map[string]any{"name": "王二", "phone": "13900002222"})
	s.call("assign_customer_responsible", map[string]any{"customer_ids": []any{c1["id"]}, "staff_id": staffID}, 200)
	s.call("assign_customer_responsible", map[string]any{"customer_ids": []any{c2["id"]}, "staff_id": otherID}, 200)

	owner := s.MustCaller(s.Owner)
	stylist := s.MustCaller(staffToken)
	stylist.Permissions[perm.CustomerView] = ops.Grant{Scope: ops.ScopeSelf}
	noView := s.MustCaller(s.Owner)
	delete(noView.Permissions, perm.CustomerView)

	for _, ch := range s.Channels() {
		t.Run(ch.Name, func(t *testing.T) {
			// 老板搜「王」命中两位，返回 ambiguous 候选；AI 通道候选手机号必须打码。
			amb := ch.Call(t, owner, "lookup_customer_context", map[string]any{"query": "王"})
			assertEqual(t, amb.Status, 200)
			assertEqual(t, amb.Body["status"], "ambiguous")
			cands := amb.Body["candidates"].([]any)
			assertEqual(t, len(cands), 2)
			if ch.Name == "ai" {
				for _, raw := range cands {
					cm := raw.(map[string]any)
					assertEqual(t, cm["phone_masked"], true)
					if strings.Contains(cm["phone"].(string), "1390000") {
						t.Fatalf("ai candidate leaked full phone: %v", cm)
					}
				}
			}

			// 发型师（ScopeSelf）搜「王」只能看到自己负责的王一，不会暴露王二。
			mine := ch.Call(t, stylist, "lookup_customer_context", map[string]any{"query": "王"})
			assertEqual(t, mine.Status, 200)
			assertEqual(t, mine.Body["status"], "found")
			assertEqual(t, mine.Body["customer"].(map[string]any)["id"], c1["id"])

			// 发型师按 query 搜别人的顾客返回 not_found（带结构化防循环提示），按 customer_id 返回 404。
			notFound := ch.Call(t, stylist, "lookup_customer_context", map[string]any{"query": "王二"})
			assertEqual(t, notFound.Status, 200)
			assertEqual(t, notFound.Body["status"], "not_found")
			hint, _ := notFound.Body["hint"].(string)
			if !strings.Contains(hint, "无需反复调用") {
				t.Fatalf("not_found hint = %q, want structured stop-search hint", hint)
			}
			byID := ch.Call(t, stylist, "lookup_customer_context", map[string]any{"customer_id": c2["id"]})
			assertEqual(t, byID.Status, 404)

			// 缺少参数报规则错误。
			bad := ch.Call(t, owner, "lookup_customer_context", map[string]any{})
			if bad.Status != 409 || bad.Detail() != "请填写顾客编号（customer_id）或姓名、别名、手机号（query）" {
				t.Fatalf("empty input: %v", bad)
			}

			// 无 customer.view 权限报 403。
			denied := ch.Call(t, noView, "lookup_customer_context", map[string]any{"query": "王一"})
			if denied.Status != 403 || denied.Detail() != "permission denied" {
				t.Fatalf("no view perm: %v", denied)
			}
		})
	}
}

func TestLookupCustomerContextQueryCount(t *testing.T) {
	s := open(t)
	now := time.Date(2026, 4, 10, 10, 0, 0, 0, settings.Location)
	s.SetNow(now)

	ct := s.call("create_card_type", map[string]any{"name": "计数卡", "kind": "stored_value", "validity_kind": "none"}, 200)
	item := s.call("create_item", map[string]any{
		"name": "洗剪吹", "price": "100.00", "discountable": true,
		"labor_fee_amount": nil, "labor_fee_percent": nil,
		"positions": []any{}, "level_prices": []any{},
	}, 200)

	makeCustomer := func(name, phone string, count int, dayOffset int) string {
		c := s.create(map[string]any{"name": name, "phone": phone})
		cid := c["id"].(string)
		for i := range count {
			s.call("open_card", map[string]any{
				"customer_id": cid, "card_type_id": ct["id"], "principal": "100.00", "bonus": "0.00",
				"payments": []any{map[string]any{"method": "cash", "amount": "100.00"}}, "sales_staff_ids": []any{s.Res.OwnerID},
			}, 200)
			s.call("open_order", map[string]any{
				"customer_id": cid, "gender": "female", "designated": false,
				"items": []any{map[string]any{"item_id": item["id"], "staff": []any{}}},
			}, 200)
			po := s.call("open_order", map[string]any{
				"customer_id": cid, "gender": "female", "designated": false,
				"items": []any{map[string]any{"item_id": item["id"], "staff": []any{}}},
			}, 200)
			s.call("checkout_orders", map[string]any{
				"orders": []any{map[string]any{
					"order_id": po["id"], "payments": []any{map[string]any{"method": "cash", "amount": "100.00"}},
				}},
			}, 200)
			s.call("create_appointment", map[string]any{
				"customer_id": cid, "staff_id": s.Res.OwnerID, "items": []any{map[string]any{"item_id": item["id"]}},
				"starts_at": now.AddDate(0, 0, dayOffset).Add(time.Duration(i+1) * 2 * time.Hour).Format(time.RFC3339),
			}, 200)
		}
		return cid
	}
	oneID := makeCustomer("单条顾客", "13700000001", 1, 0)
	manyID := makeCustomer("多条顾客", "13700000005", 5, 1)

	counter := &queryCounter{}
	cfg := s.Pool.Config().Copy()
	cfg.ConnConfig.Tracer = counter
	pool, err := db.NewPoolWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := pool.Ping(context.Background()); err != nil {
		t.Fatal(err)
	}
	app := optest.New(t, pool)
	app.SetNow(now)
	caller := s.MustCaller(s.Owner)

	for _, ch := range app.Channels() {
		counts := make([]int64, 0, 2)
		for _, cid := range []string{oneID, manyID} {
			counter.all.Store(0)
			r := ch.Call(t, caller, "lookup_customer_context", map[string]any{"customer_id": uuid.MustParse(cid)})
			assertEqual(t, r.Status, 200)
			counts = append(counts, counter.all.Load())
		}
		t.Logf("%s lookup_customer_context N=1: %d SQL; N=5: %d SQL", ch.Name, counts[0], counts[1])
		assertEqual(t, counts[0], counts[1])
	}
}
