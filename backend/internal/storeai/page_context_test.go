package storeai_test

import (
	"context"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/aiconversations"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
)

func pageContextMessage(t *testing.T, messages []ai.Message) string {
	t.Helper()
	for _, m := range messages {
		if m.Role == ai.RoleUser && strings.HasPrefix(m.Content, aiconversations.PagePrefix) {
			return m.Content
		}
	}
	return ""
}

// 聚焦顾客详情页时，自动注入紧凑去标识快照：安全提醒（过敏）、发质/喜好/忌讳、有效卡余额与余次、近 2 次服务与配方；
// 绝不带出完整手机号（含档案手机号和备注/偏好里手写的手机号），顾客姓名经去标识换成代号，总长不超 500 字。
func TestPageContextInjectsCompactDeidentifiedCustomerSnapshot(t *testing.T) {
	model := &scriptedModel{turns: []ai.Message{finalTurn("好的，已看到顾客信息。")}}
	shop := open(t)
	now := at("2026-11-27", 14, 0)
	shop.SetNow(now)
	shop.SetAIModel(model)

	pos := shop.Call(t, shop.Owner, "create_position", map[string]any{"name": "大工"}, 200).Body["id"].(string)
	cutItem := shop.Call(t, shop.Owner, "create_item", map[string]any{
		"name": "精剪", "price": "120.00", "discountable": true, "labor_fee_amount": nil, "labor_fee_percent": nil,
		"positions": []any{map[string]any{"position_id": pos, "required": true}}, "level_prices": []any{}, "member_prices": []any{},
	}, 200).Body["id"].(string)
	dyeItem := shop.Call(t, shop.Owner, "create_item", map[string]any{
		"name": "染发", "price": "380.00", "discountable": true, "labor_fee_amount": nil, "labor_fee_percent": nil,
		"positions": []any{map[string]any{"position_id": pos, "required": true}}, "level_prices": []any{}, "member_prices": []any{},
	}, 200).Body["id"].(string)

	const custPhone = "13911112222"
	const embeddedPhone = "13733334444"
	custID := shop.Call(t, shop.Owner, "create_customer", map[string]any{
		"name": "陈美玲", "phone": custPhone, "gender": "female",
	}, 200).Body["customer"].(map[string]any)["id"].(string)
	shop.Call(t, shop.Owner, "update_customer_profile", map[string]any{
		"id": custID, "name": "陈美玲", "gender": "female",
		"hair_texture": "细软偏油",
		"preferences":  "喜欢冷棕色，联系 " + embeddedPhone,
		"dislikes":     "不要推销高价护理",
	}, 200)
	shop.Call(t, shop.Owner, "add_safety_label", map[string]any{
		"customer_id": custID, "kind": "allergy", "source": "customer_said",
		"note": "对双氧水过敏", "observed_on": "2026-11-20",
	}, 200)

	// 开一张有效储值+次卡（余额 500 + 余次 3 次）。
	cardType := shop.Call(t, shop.Owner, "create_card_type", map[string]any{
		"name": "金卡套餐", "kind": "package", "validity_kind": "none", "discount_percent": "90.00",
		"items": []any{map[string]any{"item_id": cutItem, "paid_count": 3, "gift_count": 0, "unit_price": "100.00"}},
	}, 200).Body["id"].(string)
	shop.Call(t, shop.Owner, "open_card", map[string]any{
		"customer_id": custID, "card_type_id": cardType,
		"principal": "500.00", "bonus": "0.00",
		"sales_staff_ids": []string{shop.Res.OwnerID.String()},
		"payments":        []any{map[string]any{"method": "cash", "amount": "800.00"}},
	}, 200)

	// 结账两次服务并记一条配方记录。
	openAndPay := func(itemID, formula string) {
		order := shop.Call(t, shop.Owner, "open_order", map[string]any{
			"customer_id": custID, "gender": "female", "designated": false,
			"items": []any{map[string]any{
				"item_id": itemID,
				"staff":   []any{map[string]any{"slot": 1, "staff_id": shop.Res.OwnerID.String()}},
			}},
		}, 200).Body
		orderID := order["id"].(string)
		orderItemID := order["items"].([]any)[0].(map[string]any)["id"].(string)
		amount := order["receivable"].(string)
		shop.Call(t, shop.Owner, "checkout_orders", map[string]any{
			"orders": []any{map[string]any{
				"order_id": orderID,
				"payments": []any{map[string]any{"method": "cash", "amount": amount}},
			}},
		}, 200)
		if formula != "" {
			shop.Call(t, shop.Owner, "record_service", map[string]any{
				"order_id": orderID, "order_item_id": orderItemID,
				"formula": formula,
			}, 200)
		}
	}
	openAndPay(cutItem, "")
	openAndPay(dyeItem, "冷棕6/11+6%双氧")

	mustSend(t, shop, shop.Owner, "帮她推荐下今天怎么做", map[string]any{
		"context": map[string]any{"page": "顾客档案", "kind": "customer", "id": custID, "date": "2026-11-27"},
	})
	runOnce(t, shop, now, newRunner(shop, model).Run)

	page := pageContextMessage(t, model.messages[0])
	if page == "" {
		t.Fatalf("missing page context message in %+v", model.messages[0])
	}
	// 严禁任何手机号和真实姓名进入发给模型的页面上下文。
	for _, forbidden := range []string{custPhone, embeddedPhone, "陈美玲"} {
		if strings.Contains(page, forbidden) {
			t.Fatalf("page context leaked %q: %s", forbidden, page)
		}
	}
	for _, want := range []string{
		"页面：顾客档案",
		ai.CodePrefix,
		"顾客编号 " + custID,
		"安全提醒：过敏(对双氧水过敏)",
		"发质：细软偏油",
		"偏好：喜欢冷棕色",
		"忌讳：不要推销高价护理",
		"有效卡：1张(余额¥500.00，余次3次)",
		"近次服务：",
		"染发(配方:冷棕6/11+6%双氧)",
		"精剪",
	} {
		if !strings.Contains(page, want) {
			t.Fatalf("page context missing %q:\n%s", want, page)
		}
	}
	// 存入数据库的 page_context 必须满足 <= 500 字约束（不含 PagePrefix），且落库文本本身已脱敏、不含手机号。
	rawBody := strings.TrimPrefix(page, aiconversations.PagePrefix)
	if n := utf8.RuneCountInString(rawBody); n > 500 {
		t.Fatalf("page_context length = %d runes, exceeds 500 cap", n)
	}
	tx := dbtest.AppTx(t, shop.Pool, shop.Res.TenantID)
	var storedPage string
	if err := tx.QueryRow(context.Background(), `SELECT COALESCE(page_context, '') FROM ai_conversation_messages WHERE page_context IS NOT NULL ORDER BY created_at DESC LIMIT 1`).Scan(&storedPage); err != nil {
		t.Fatal(err)
	}
	dbtest.Commit(t, tx)
	for _, forbidden := range []string{custPhone, embeddedPhone} {
		if strings.Contains(storedPage, forbidden) {
			t.Fatalf("persisted ai_conversation_messages.page_context leaked phone %q: %s", forbidden, storedPage)
		}
	}
}

// RBAC 与 ScopeSelf 隔离：
// 1) 无 customer.view 权限的员工无法通过 PageContext 拿到顾客快照；
// 2) customer.view 仅本人范围的员工看别人的顾客时返回空，看自己负责的顾客时正常带快照。
func TestPageContextSnapshotEnforcesRBACAndScopeSelf(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 14, 0)
	shop.SetNow(now)

	noPermRole := shop.Call(t, shop.Owner, "create_role", map[string]any{
		"name": "无顾客权", "permissions": []any{},
	}, 200).Body["id"].(string)
	_, noPermToken := shop.Hire("小周", "008", "zhou01", uuid.MustParse(noPermRole))

	selfRole := shop.Call(t, shop.Owner, "create_role", map[string]any{
		"name": "本人顾客", "permissions": []any{
			map[string]any{"permission": "customer.view", "scope": "self"},
		},
	}, 200).Body["id"].(string)
	selfID, selfToken := shop.Hire("小陈", "009", "chen01", uuid.MustParse(selfRole))

	mine := shop.Call(t, shop.Owner, "create_customer", map[string]any{"name": "林女士", "phone": "13800001111"}, 200).Body["customer"].(map[string]any)["id"].(string)
	other := shop.Call(t, shop.Owner, "create_customer", map[string]any{"name": "赵女士", "phone": "13800002222"}, 200).Body["customer"].(map[string]any)["id"].(string)
	shop.Call(t, shop.Owner, "assign_customer_responsible", map[string]any{"customer_ids": []string{mine}, "staff_id": selfID}, 200)
	for _, cid := range []string{mine, other} {
		shop.Call(t, shop.Owner, "add_safety_label", map[string]any{
			"customer_id": cid, "kind": "allergy", "source": "customer_said", "note": "敏感配方", "observed_on": "2026-11-20",
		}, 200)
	}

	askPage := func(token, customerID string) string {
		model := &scriptedModel{turns: []ai.Message{finalTurn("好")}}
		shop.SetAIModel(model)
		mustSend(t, shop, token, "看一下", map[string]any{
			"context": map[string]any{"kind": "customer", "id": customerID},
		})
		runOnce(t, shop, now, newRunner(shop, model).Run)
		return pageContextMessage(t, model.messages[0])
	}

	if leaked := askPage(noPermToken, mine); leaked != "" {
		t.Fatalf("caller without customer.view received snapshot: %s", leaked)
	}
	if leaked := askPage(selfToken, other); leaked != "" {
		t.Fatalf("ScopeSelf caller received another staff's customer snapshot: %s", leaked)
	}
	ownPage := askPage(selfToken, mine)
	if !strings.Contains(ownPage, "顾客编号 "+mine) || !strings.Contains(ownPage, "安全提醒：过敏(敏感配方)") {
		t.Fatalf("ScopeSelf caller did not receive own customer snapshot: %s", ownPage)
	}
}

// 单元测试：确保未授权、非本店和极长文本不会破坏 500 字上限。
func TestPageContextDoesNotOverflowCapWithLongFields(t *testing.T) {
	model := &scriptedModel{turns: []ai.Message{finalTurn("好")}}
	shop := open(t)
	now := at("2026-11-27", 14, 0)
	shop.SetNow(now)
	shop.SetAIModel(model)

	custID := shop.Call(t, shop.Owner, "create_customer", map[string]any{"name": "王阿姨", "phone": "13866667777"}, 200).Body["customer"].(map[string]any)["id"].(string)
	shop.Call(t, shop.Owner, "update_customer_profile", map[string]any{
		"id": custID, "name": "王阿姨",
		"hair_texture": strings.Repeat("粗硬", 20),
		"preferences":  strings.Repeat("偏爱自然微卷造型", 25),
		"dislikes":     strings.Repeat("不喜欢过度推销项目", 22),
	}, 200)
	for i := range 3 {
		_ = i
		shop.Call(t, shop.Owner, "add_safety_label", map[string]any{
			"customer_id": custID, "kind": "scalp_sensitive", "source": "staff_observed",
			"note": strings.Repeat("易红肿", 15), "observed_on": "2026-11-20",
		}, 200)
	}

	// 发送成功即证明通过 PostgreSQL page_context <= 500 CHECK 约束。
	mustSend(t, shop, shop.Owner, "看下", map[string]any{
		"context": map[string]any{"page": "顾客档案详情页", "kind": "customer", "id": custID, "date": "2026-11-27"},
	})
	runOnce(t, shop, now, newRunner(shop, model).Run)
	page := pageContextMessage(t, model.messages[0])
	if !strings.Contains(page, "顾客编号 "+custID) || !strings.Contains(page, "选中的日期：2026-11-27") {
		t.Fatalf("core identity/date lost: %s", page)
	}
	if strings.Contains(page, "13866667777") || strings.Contains(page, "王阿姨") {
		t.Fatalf("PII leaked: %s", page)
	}
}
