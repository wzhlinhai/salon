package catalog_test

import (
	"strings"
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/perm"
)

func TestQuotePriceByNamesAliasesAndCards(t *testing.T) {
	s := open(t)
	levelID := s.level(true)
	stylistID, stylistToken := s.Hire("林峰", "010", "quote-stylist", s.Role("发型师"))
	s.call("update_staff", map[string]any{"staff_id": stylistID, "name": "林峰", "number": "010", "level_id": levelID, "position_id": nil}, 200)
	s.call("set_staff_aliases", map[string]any{"id": stylistID, "aliases": []string{"阿峰"}}, 200)

	memberCT := s.call("create_card_type", map[string]any{"name": "尊享卡", "kind": "stored_value", "validity_kind": "none"}, 200)
	discCT := s.call("create_card_type", map[string]any{"name": "八折卡", "kind": "stored_value", "validity_kind": "none", "discount_percent": "80"}, 200)

	in := input("精剪造型")
	in["price"] = "100.00"
	in["discountable"] = true
	in["level_prices"] = []any{map[string]any{"level_id": levelID, "price": "150.00"}}
	in["member_prices"] = []any{map[string]any{"card_type_id": memberCT["id"], "price": "120.00"}}
	item := s.call("create_item", in, 200)
	s.call("set_item_aliases", map[string]any{"id": item["id"], "aliases": []string{"大剪"}}, 200)

	cust := s.call("create_customer", map[string]any{
		"name": "李小姐", "phone": "13888889999",
	}, 200)["customer"].(map[string]any)
	s.call("assign_customer_responsible", map[string]any{"customer_ids": []any{cust["id"]}, "staff_id": stylistID}, 200)
	s.call("set_customer_aliases", map[string]any{"id": cust["id"], "aliases": []string{"李姐"}}, 200)
	s.call("open_card", map[string]any{
		"customer_id": cust["id"], "card_type_id": memberCT["id"], "principal": "500.00", "bonus": "0.00",
		"payments": []any{map[string]any{"method": "wechat", "amount": "500.00"}}, "sales_staff_ids": []any{s.Res.OwnerID},
	}, 200)
	s.call("open_card", map[string]any{
		"customer_id": cust["id"], "card_type_id": discCT["id"], "principal": "500.00", "bonus": "0.00",
		"payments": []any{map[string]any{"method": "wechat", "amount": "500.00"}}, "sales_staff_ids": []any{s.Res.OwnerID},
	}, 200)

	owner := s.MustCaller(s.Owner)
	stylist := s.MustCaller(stylistToken)

	for _, ch := range s.Channels() {
		t.Run(ch.Name, func(t *testing.T) {
			// 用别名一次查齐标准价、级别价、会员价和顾客持卡价。
			r := ch.Call(t, owner, "quote_price", map[string]any{
				"item":     "大剪",
				"staff":    "阿峰",
				"customer": "李姐",
			})
			if r.Status != 200 || r.Body["status"] != "quoted" {
				t.Fatalf("quote_price = %v", r)
			}
			if r.Body["standard_price"] != "100.00" || r.Body["level_price"] != "150.00" || r.Body["base_price"] != "150.00" || r.Body["base_source"] != "level" {
				t.Fatalf("prices = %v", r.Body)
			}
			members := r.Body["member_prices"].([]any)
			if len(members) != 1 || members[0].(map[string]any)["member_price"] != "120.00" {
				t.Fatalf("member_prices = %v", members)
			}
			cards := r.Body["card_prices"].([]any)
			if len(cards) != 2 {
				t.Fatalf("card_prices = %v, want 2 cards", cards)
			}
			gotSources := map[string]string{}
			for _, raw := range cards {
				cm := raw.(map[string]any)
				gotSources[cm["card_type_name"].(string)] = cm["source"].(string) + ":" + cm["net_price"].(string)
			}
			if gotSources["尊享卡"] != "member:120.00" || gotSources["八折卡"] != "card_discount:120.00" {
				t.Fatalf("card pricing = %v", gotSources)
			}
			// ChannelAI 必须打码手机号。
			cview := r.Body["customer"].(map[string]any)
			if ch.Name == "ai" {
				if cview["phone_masked"] != true || strings.Contains(cview["phone"].(string), "13888889999") {
					t.Fatalf("ai leaked full phone: %v", cview)
				}
			}

			// 员工说「我」自动解析为本人。
			selfR := ch.Call(t, stylist, "quote_price", map[string]any{"item": "精剪造型", "staff": "我"})
			if selfR.Status != 200 || selfR.Body["level_price"] != "150.00" || selfR.Body["staff"].(map[string]any)["id"] != stylistID.String() {
				t.Fatalf("staff=我: %v", selfR)
			}
		})
	}
}

func TestQuotePriceCustomerPermissionScopeAndRules(t *testing.T) {
	s := open(t)
	stylistID, stylistToken := s.Hire("小陈", "011", "quote-scope", s.Role("发型师"))
	otherID, _ := s.Hire("小周", "012", "quote-other", s.Role("发型师"))
	_ = stylistID

	in := input("护理")
	in["price"] = "200.00"
	in["discountable"] = true
	s.call("create_item", in, 200)

	otherCust := s.call("create_customer", map[string]any{
		"name": "赵总", "phone": "13666667777",
	}, 200)["customer"].(map[string]any)
	s.call("assign_customer_responsible", map[string]any{"customer_ids": []any{otherCust["id"]}, "staff_id": otherID}, 200)

	// 停用项目。
	offIn := input("旧项目")
	off := s.call("create_item", offIn, 200)
	offUpd := map[string]any{
		"id": off["id"], "name": "旧项目", "price": "50.00", "discountable": false,
		"labor_fee_amount": nil, "labor_fee_percent": nil, "positions": []any{}, "level_prices": []any{}, "active": false,
	}
	s.call("update_item", offUpd, 200)

	stylist := s.MustCaller(stylistToken)
	stylist.Permissions[perm.CustomerView] = ops.Grant{Scope: ops.ScopeSelf}
	noView := s.MustCaller(s.Owner)
	delete(noView.Permissions, perm.CustomerView)
	owner := s.MustCaller(s.Owner)

	for _, ch := range s.Channels() {
		t.Run(ch.Name, func(t *testing.T) {
			// 无 customer.view 权限时不查顾客、不泄露顾客是否存在，但仍返回项目价格。
			rNoView := ch.Call(t, noView, "quote_price", map[string]any{"item": "护理", "customer": "赵总"})
			if rNoView.Status != 200 || rNoView.Body["status"] != "quoted" || rNoView.Body["customer"] != nil || len(rNoView.Body["card_prices"].([]any)) != 0 {
				t.Fatalf("no customer.view: %v", rNoView)
			}

			// ScopeSelf 发型师不能查其他员工名下的顾客。
			rScope := ch.Call(t, stylist, "quote_price", map[string]any{"item": "护理", "customer_id": otherCust["id"]})
			if rScope.Status != 200 || rScope.Body["status"] != "quoted" || rScope.Body["customer"] != nil || len(rScope.Body["card_prices"].([]any)) != 0 {
				t.Fatalf("scope self leaked customer: %v", rScope)
			}

			// 缺少项目参数报规则错误。
			rEmpty := ch.Call(t, owner, "quote_price", map[string]any{})
			if rEmpty.Status != 409 || rEmpty.Detail() != "请填写项目编号（item_id）或项目名称/别名（item）" {
				t.Fatalf("empty input: %v", rEmpty)
			}

			// 停用项目按 ID 查报规则错误。
			rOff := ch.Call(t, owner, "quote_price", map[string]any{"item_id": off["id"]})
			if rOff.Status != 409 || rOff.Detail() != "项目已停用" {
				t.Fatalf("inactive item: %v", rOff)
			}
		})
	}
}
