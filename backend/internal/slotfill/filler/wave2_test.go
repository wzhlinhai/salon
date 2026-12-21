package filler_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ai/aitest"
	"github.com/wzhlinhai/salon/backend/internal/aidirect"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/groupbuy"
	"github.com/wzhlinhai/salon/backend/internal/groupbuy/fakeprovider"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

func callFillTool(t *testing.T, s *fillShop, token, op string, args any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	out, err := s.Registry.CallChatTool(context.Background(), s.MustCaller(token), op, raw)
	if err != nil {
		t.Fatalf("%s failed: %v", op, err)
	}
	var got map[string]any
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	return got
}

func askWithDirect(t *testing.T, s *fillShop, token string, allow bool, toolName string, args any, userText string) (ai.Answer, string) {
	t.Helper()
	caller := s.MustCaller(token)
	var rules settings.Rules
	err := db.InTenant(context.Background(), s.Pool, s.Res.TenantID, func(q *dbgen.Queries) error {
		day, err := settings.BusinessDate(context.Background(), q, s.Res.StoreID, s.Now())
		if err != nil {
			return err
		}
		rules, err = settings.Effective(context.Background(), q, s.Res.StoreID, day)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	argsRaw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	var recordedOutcome string
	var called bool
	model := &aitest.Model{Handler: func(_ context.Context, _ int, _ []ai.Message, tools []ops.Tool) (ai.Message, error) {
		if !called {
			found := false
			for _, tl := range tools {
				if tl.Name == toolName {
					found = true
					break
				}
			}
			if !found {
				return ai.Message{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{{ID: "c_search", Name: "tool_search", Arguments: `{"names":["` + toolName + `"]}`}}}, nil
			}
			called = true
			return ai.Message{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{{ID: "c_fill", Name: toolName, Arguments: string(argsRaw)}}}, nil
		}
		return ai.Message{Role: ai.RoleAssistant, Content: "已办妥。"}, nil
	}}
	direct := &aidirect.Executor{
		Registry: s.Registry,
		Rules:    rules,
		Classify: func(_ context.Context, _ aidirect.ClassifyRequest) (aidirect.Verdict, error) {
			if !allow {
				return aidirect.Verdict{Allowed: false, Reason: "只是在问话"}, nil
			}
			return aidirect.Verdict{Allowed: true, Quote: userText, Source: "rule"}, nil
		},
	}
	chat := ai.NewChat(s.Registry, func() ai.Model { return model }, s.Now, nil).
		WithExtension(ai.Extension{Direct: direct}).
		WithToolRecorder(ai.ToolCallRecorderFunc(func(_ context.Context, ev ai.ToolCallEvent) {
			if ev.ToolName == toolName {
				recordedOutcome = ev.Outcome
			}
		}), nil)
	ans, err := chat.Ask(context.Background(), caller, nil, []ai.Message{{Role: ai.RoleUser, Content: userText}})
	if err != nil {
		t.Fatalf("chat.Ask failed: %v", err)
	}
	return ans, recordedOutcome
}

// 验证低风险填槽位（fill_appointment、fill_rotation、fill_block）在员工对话里走 aidirect 直接执行，
// 记录 outcome="direct"，支持 undo_ai_action 撤回；分类器拦截或设置关闭时自动退回起草；
// 非对话调用（如 storeai 后台运行 / CallChatTool 不带 outcome.WithChatDirect）绝不直接执行。
func TestSlotfillUnifiedWithAIDirectAndNonChatGuard(t *testing.T) {
	s := newFillShop(t)
	now := time.Date(2026, 12, 10, 10, 0, 0, 0, settings.Location)
	s.SetNow(now)

	// 准备轮牌队列并让阿峰到岗。
	q := s.Call(t, s.Owner, "create_rotation_queue", map[string]any{"name": "剪发牌"}, 200).Body
	s.Call(t, s.Owner, "set_queue_members", map[string]any{"queue_id": q["id"], "staff_ids": []any{s.feng}}, 200)
	s.Call(t, s.Owner, "join_rotation", map[string]any{"queue_id": q["id"], "staff_id": s.feng}, 200)

	// 1. 非对话路径（无 WithChatDirect，模拟 storeai 后台运行）：fill_rotation 必须起草，绝不直接执行！
	nonChat := callFillTool(t, s, s.Owner, "fill_rotation", map[string]any{
		"action":  "rest",
		"staff":   map[string]any{"text": "阿峰"},
		"minutes": 20,
	})
	if nonChat["status"] != "drafted" || nonChat["draft"] == nil {
		t.Fatalf("non-chat fill_rotation must draft, got %+v", nonChat)
	}
	rot := s.Call(t, s.Owner, "get_rotation", map[string]any{"queue_id": q["id"]}, 200).Body
	if rot["entries"].([]any)[0].(map[string]any)["status"] != "waiting" {
		t.Fatalf("non-chat fill_rotation mutated rotation state: %+v", rot)
	}

	// 2. 员工对话里 fill_rotation 直接执行，记录 outcome="direct"，并可用 undo_ai_action 撤回。
	ans, outcome := askWithDirect(t, s, s.Owner, true, "fill_rotation", map[string]any{
		"action":  "rest",
		"staff":   map[string]any{"text": "阿峰"},
		"minutes": 20,
	}, "阿峰休息20分钟")
	if outcome != ai.ToolOutcomeDirect {
		t.Fatalf("telemetry outcome = %q, want direct; sources=%+v actions=%+v drafts=%+v", outcome, ans.Sources, ans.Actions, ans.Drafts)
	}
	if len(ans.Actions) != 1 || ans.Actions[0].Operation != "rest_staff" || len(ans.Drafts) != 0 {
		t.Fatalf("expected 1 direct action and 0 drafts, got actions=%+v drafts=%+v", ans.Actions, ans.Drafts)
	}
	s.Call(t, s.Owner, "undo_ai_action", map[string]any{"id": ans.Actions[0].ID}, 200)
	rot = s.Call(t, s.Owner, "get_rotation", map[string]any{"queue_id": q["id"]}, 200).Body
	if rot["entries"].([]any)[0].(map[string]any)["status"] != "waiting" {
		t.Fatalf("undo did not restore waiting: %+v", rot)
	}

	// 3. 分类器拒绝时自动退回起草，并带 note。
	ansBlocked, outcomeBlocked := askWithDirect(t, s, s.Owner, false, "fill_rotation", map[string]any{
		"action":  "rest",
		"staff":   map[string]any{"text": "阿峰"},
		"minutes": 15,
	}, "阿峰要不要休息")
	if outcomeBlocked != ai.ToolOutcomeDraft || len(ansBlocked.Actions) != 0 || len(ansBlocked.Drafts) != 1 {
		t.Fatalf("blocked direct must fallback to draft: outcome=%q actions=%+v drafts=%+v", outcomeBlocked, ansBlocked.Actions, ansBlocked.Drafts)
	}

	// 4. fill_appointment 新建预约在员工对话里直接执行，并支持撤回。
	start := time.Date(2026, 12, 11, 15, 0, 0, 0, settings.Location)
	ansAppt, outcomeAppt := askWithDirect(t, s, s.Owner, true, "fill_appointment", map[string]any{
		"customer":  map[string]any{"text": "张先生"},
		"staff":     map[string]any{"text": "阿峰"},
		"starts_at": start.Format(time.RFC3339),
	}, "明天下午3点给张先生约阿峰")
	if outcomeAppt != ai.ToolOutcomeDirect || len(ansAppt.Actions) != 1 || ansAppt.Actions[0].Operation != "create_appointment" {
		t.Fatalf("fill_appointment direct failed: outcome=%q actions=%+v drafts=%+v", outcomeAppt, ansAppt.Actions, ansAppt.Drafts)
	}

	// 5. fill_block 登记私约占位在员工对话里直接执行，并支持撤回。
	bStart := time.Date(2026, 12, 12, 14, 0, 0, 0, settings.Location)
	bEnd := bStart.Add(time.Hour)
	ansBlock, outcomeBlock := askWithDirect(t, s, s.Owner, true, "fill_block", map[string]any{
		"action":    "create",
		"staff":     map[string]any{"text": "阿峰"},
		"starts_at": bStart.Format(time.RFC3339),
		"ends_at":   bEnd.Format(time.RFC3339),
		"note":      "外出培训",
	}, "阿峰后天下午2点到3点占位")
	if outcomeBlock != ai.ToolOutcomeDirect || len(ansBlock.Actions) != 1 || ansBlock.Actions[0].Operation != "create_block" {
		t.Fatalf("fill_block direct failed: outcome=%q actions=%+v drafts=%+v", outcomeBlock, ansBlock.Actions, ansBlock.Drafts)
	}
	s.Call(t, s.Owner, "undo_ai_action", map[string]any{"id": ansBlock.Actions[0].ID}, 200)

	// 6. 涉及钱的操作（fill_order）绝不直接执行，始终起草！
	ansOrder, outcomeOrder := askWithDirect(t, s, s.Owner, true, "fill_order", map[string]any{
		"customer": map[string]any{"text": "张先生"},
		"items":    []any{cutBy("剪发", "阿峰")},
	}, "给张先生开剪发，阿峰做")
	if outcomeOrder != ai.ToolOutcomeDraft || len(ansOrder.Actions) != 0 || len(ansOrder.Drafts) != 1 {
		t.Fatalf("money op fill_order must NEVER direct-execute: outcome=%q actions=%+v drafts=%+v", outcomeOrder, ansOrder.Actions, ansOrder.Drafts)
	}
}

// 验证 fill_order{checkout}（老客持卡打折 + 新客建档开单结账）和 standalone fill_checkout（组合支付、多单点选、权限拦截）。
func TestFillOrderCheckoutAndStandaloneFillCheckout(t *testing.T) {
	s := newFillShop(t)
	s.SetNow(time.Date(2026, 12, 10, 14, 0, 0, 0, settings.Location))

	// 给张先生开一张 8 折储值卡（本金 500）。
	ct := s.Call(t, s.Owner, "create_card_type", map[string]any{
		"name": "金卡", "kind": "stored_value", "validity_kind": "none", "discount_percent": "80.00",
	}, 200).Body
	zhangID := s.Call(t, s.Owner, "search_customers", map[string]any{"query": "张先生"}, 200).Body["items"].([]any)[0].(map[string]any)["id"].(string)
	s.Call(t, s.Owner, "open_card", map[string]any{
		"customer_id": zhangID, "card_type_id": ct["id"], "principal": "500.00", "bonus": "0.00",
		"sales_staff_ids": []any{s.Res.OwnerID}, "payments": []any{map[string]any{"method": "wechat", "amount": "500.00"}},
	}, 200)

	// 1. fill_order{checkout}: 老客开剪发（100 元）并扣金卡（8 折 → 80.00 元），一次生成 compose_draft 并确认成功！
	res := callFillTool(t, s, s.Owner, "fill_order", map[string]any{
		"customer": map[string]any{"text": "张先生"},
		"items":    []any{cutBy("剪发", "阿峰")},
		"checkout": map[string]any{
			"payments": []any{map[string]any{"method": "card"}},
		},
	})
	if res["status"] != "drafted" {
		t.Fatalf("fill_order{checkout} = %+v", res)
	}
	draft := res["draft"].(map[string]any)
	if draft["operation"] != "compose_draft" {
		t.Fatalf("expected compose_draft, got %+v", draft["operation"])
	}
	s.Call(t, s.Owner, "confirm_draft", map[string]any{"id": draft["id"], "version": draft["version"]}, 200)
	// 验证金卡精确扣了 80.00，剩余本金 420.00。
	cards := s.Call(t, s.Owner, "list_customer_cards", map[string]any{"customer_id": zhangID}, 200).Body["items"].([]any)
	if cards[0].(map[string]any)["principal"] != "420.00" {
		t.Fatalf("expected card principal 420.00 after 80%% discount, got %+v", cards[0])
	}

	// 2. fill_order{checkout}: 新客建档 + 开单 + 现金结账（3 步 compose_draft），一次确认成功！
	resNew := callFillTool(t, s, s.Owner, "fill_order", map[string]any{
		"new_customer": map[string]any{"name": "赵女士", "phone": "13700009999"},
		"gender":       "female",
		"items":        []any{cutBy("剪发", "阿峰")},
		"checkout": map[string]any{
			"payments": []any{map[string]any{"method": "cash"}},
		},
	})
	if resNew["status"] != "drafted" {
		t.Fatalf("new customer fill_order{checkout} = %+v", resNew)
	}
	draftNew := resNew["draft"].(map[string]any)
	s.Call(t, s.Owner, "confirm_draft", map[string]any{"id": draftNew["id"], "version": draftNew["version"]}, 200)

	// 3. 权限保护：发型师没有 payment.collect，调 fill_order{checkout} 必须被 403 拒绝。
	_, stylist := s.Hire("发型师丙", "099", "no-collect-stylist", s.Role("发型师"))
	raw, _ := json.Marshal(map[string]any{
		"customer": map[string]any{"text": "张先生"},
		"items":    []any{cutBy("剪发", "阿峰")},
		"checkout": map[string]any{"payments": []any{map[string]any{"method": "cash"}}},
	})
	if _, err := s.Registry.CallChatTool(context.Background(), s.MustCaller(stylist), "fill_order", raw); !errors.Is(err, ops.ErrForbidden) {
		t.Fatalf("stylist without payment.collect: err = %v, want ErrForbidden", err)
	}

	// 4. standalone fill_checkout：先开两张挂单测试 FillCard，再结清其中一张（组合支付：30 现金 + 剩余微信）。
	for range 2 {
		d := callFillTool(t, s, s.Owner, "fill_order", map[string]any{
			"customer": map[string]any{"text": "张先生"},
			"items":    []any{cutBy("剪发", "阿峰")},
		})["draft"].(map[string]any)
		s.Call(t, s.Owner, "confirm_draft", map[string]any{"id": d["id"], "version": d["version"]}, 200)
	}
	choose := callFillTool(t, s, s.Owner, "fill_checkout", map[string]any{
		"customer": map[string]any{"text": "张先生"},
		"payments": []any{
			map[string]any{"method": "cash", "amount": "30.00"},
			map[string]any{"method": "wechat"},
		},
	})
	if choose["status"] != "choose" {
		t.Fatalf("expected choose for 2 open orders, got %+v", choose)
	}
	orderID := choose["choices"].(map[string]any)["fields"].([]any)[0].(map[string]any)["candidates"].([]any)[0].(map[string]any)["id"].(string)
	s.submitBoth(choose, "checkout", "order_id", orderID, "checkout_orders")
	edit := callFillTool(t, s, s.Owner, "fill_order_edit", map[string]any{"action": "add_item", "customer": ref("张先生"), "item": ref("剪发"), "staff": []any{map[string]any{"who": ref("阿峰")}}})
	s.submitBoth(edit, "order_edit", "order_id", orderID, "add_order_item")
	done := callFillTool(t, s, s.Owner, "fill_checkout", map[string]any{
		"order_id": orderID,
		"payments": []any{
			map[string]any{"method": "cash", "amount": "30.00"},
			map[string]any{"method": "wechat"},
		},
	})
	if done["status"] != "drafted" {
		t.Fatalf("fill_checkout drafted failed: %+v", done)
	}
	cd := done["draft"].(map[string]any)
	s.Call(t, s.Owner, "confirm_draft", map[string]any{"id": cd["id"], "version": cd["version"]}, 200)
}

// 验证 fill_order_edit 局部换人保留岗位 1 大工，以及改价权限保护与加删项目。
func TestFillOrderEditPartialStaffMergeAndPermissions(t *testing.T) {
	s := newFillShop(t)
	s.SetNow(time.Date(2026, 12, 10, 14, 0, 0, 0, settings.Location))

	// 建一个有双岗位（大工 + 助理）的项目「烫发」和一位助理「小周」。
	s.Call(t, s.Owner, "create_item", map[string]any{
		"name": "烫发", "price": "300.00", "discountable": true, "labor_fee_amount": nil, "labor_fee_percent": nil,
		"positions": []any{
			map[string]any{"position_id": s.senior, "required": true},
			map[string]any{"position_id": s.junior, "required": false},
		},
		"level_prices": []any{}, "member_prices": []any{},
	}, 200)
	zhouID, _ := s.Hire("小周", "010", "asst-zhou", s.Role("助理"))
	fengID := s.feng.String()

	// 先开单：烫发，只有大工阿峰。
	od := callFillTool(t, s, s.Owner, "fill_order", map[string]any{
		"customer": map[string]any{"text": "张先生"},
		"items":    []any{cutBy("烫发", "阿峰")},
	})["draft"].(map[string]any)
	s.Call(t, s.Owner, "confirm_draft", map[string]any{"id": od["id"], "version": od["version"]}, 200)

	// 只传 role="助理", who="小周"：后端必须自动保留岗位 1 大工阿峰！
	editRes := callFillTool(t, s, s.Owner, "fill_order_edit", map[string]any{
		"action":   "set_staff",
		"customer": map[string]any{"text": "张先生"},
		"item":     map[string]any{"text": "烫发"},
		"staff":    []any{map[string]any{"who": map[string]any{"text": "小周"}, "role": "助理"}},
	})
	if editRes["status"] != "drafted" {
		t.Fatalf("fill_order_edit set_staff = %+v", editRes)
	}
	ed := editRes["draft"].(map[string]any)
	s.Call(t, s.Owner, "confirm_draft", map[string]any{"id": ed["id"], "version": ed["version"]}, 200)

	openOrders := s.Call(t, s.Owner, "list_open_orders", map[string]any{}, 200).Body["items"].([]any)
	posAfter := openOrders[0].(map[string]any)["items"].([]any)[0].(map[string]any)["positions"].([]any)
	if posAfter[0].(map[string]any)["staff_id"] != fengID {
		t.Fatalf("slot 1 (大工) was clobbered! want %s, got %+v", fengID, posAfter)
	}
	if posAfter[1].(map[string]any)["staff_id"] != zhouID.String() {
		t.Fatalf("slot 2 (助理) not updated! want %s, got %+v", zhouID, posAfter)
	}

	// 权限保护：发型师无 order.reprice，调 fill_order_edit(reprice) 必须返回 ErrForbidden。
	_, stylist := s.Hire("发型师丁", "011", "no-reprice-stylist", s.Role("发型师"))
	raw, _ := json.Marshal(map[string]any{
		"action": "reprice", "customer": map[string]any{"text": "张先生"},
		"price": "200.00", "reason": "老客优惠",
	})
	if _, err := s.Registry.CallChatTool(context.Background(), s.MustCaller(stylist), "fill_order_edit", raw); !errors.Is(err, ops.ErrForbidden) {
		t.Fatalf("stylist without order.reprice: err = %v, want ErrForbidden", err)
	}

	// 扁平槽位：add_item 用 item + staff；remove_item 不需要 reason；reprice 用 item: {text} 或目录 item_id 均可定位。
	addRes := callFillTool(t, s, s.Owner, "fill_order_edit", map[string]any{
		"action":   "add_item",
		"customer": map[string]any{"text": "张先生"},
		"item":     map[string]any{"text": "剪发"},
		"staff":    []any{map[string]any{"who": map[string]any{"text": "阿峰"}}},
	})
	if addRes["status"] != "drafted" || addRes["draft"].(map[string]any)["operation"] != "add_order_item" {
		t.Fatalf("fill_order_edit add_item = %+v", addRes)
	}
	ad := addRes["draft"].(map[string]any)
	s.Call(t, s.Owner, "confirm_draft", map[string]any{"id": ad["id"], "version": ad["version"]}, 200)

	repriceRes := callFillTool(t, s, s.Owner, "fill_order_edit", map[string]any{
		"action":   "reprice",
		"customer": map[string]any{"text": "张先生"},
		"item":     map[string]any{"text": "剪发"},
		"price":    "60.00",
		"reason":   "老客优惠",
	})
	if repriceRes["status"] != "drafted" || repriceRes["draft"].(map[string]any)["operation"] != "reprice_order_item" {
		t.Fatalf("fill_order_edit reprice = %+v", repriceRes)
	}
	// remove_item 不需要 reason，直接起草。
	remRes := callFillTool(t, s, s.Owner, "fill_order_edit", map[string]any{
		"action":   "remove_item",
		"customer": map[string]any{"text": "张先生"},
		"item":     map[string]any{"text": "剪发"},
	})
	if remRes["status"] != "drafted" || remRes["draft"].(map[string]any)["operation"] != "remove_order_item" {
		t.Fatalf("fill_order_edit remove_item without reason = %+v", remRes)
	}
	// 无效的 item.id 仍必须报错拒绝。
	badItemRaw, _ := json.Marshal(map[string]any{
		"action": "remove_item", "customer": map[string]any{"text": "张先生"},
		"item": map[string]any{"id": uuid.New().String(), "text": "剪发"},
	})
	if _, err := s.Registry.CallChatTool(context.Background(), s.MustCaller(s.Owner), "fill_order_edit", badItemRaw); err == nil || !strings.Contains(err.Error(), "不是这张挂单上的有效项目行") {
		t.Fatalf("invalid item.id: err = %v", err)
	}
}

// 验证 fill_card 在充值/调卡时的智能选卡：
// 1. 顾客有 1 张储值卡 + 1 张次卡时，recharge 省略 card 或把「储值卡」填进 card_type 都能唯一选中储值卡起草；
// 2. 已过期的储值卡不参与 recharge 候选，存在 1 张有效未过期储值卡时仍唯一选中；
// 3. 顾客有 >=2 张有效未过期储值卡时，recharge 必须返回 choose 卡片不猜测；
// 4. adjust 时带 card_type 匹配现有卡可定位卡，而指明不同目标卡类型时正常修改 card_type_id。
func TestFillCardRechargeAutoSelectAndDisambiguation(t *testing.T) {
	s := newFillShop(t)
	s.SetNow(time.Date(2026, 12, 10, 14, 0, 0, 0, settings.Location))

	cutID := s.Call(t, s.Owner, "list_items", map[string]any{"query": "剪发"}, 200).Body["items"].([]any)[0].(map[string]any)["id"].(string)
	vipTypeID := s.Call(t, s.Owner, "create_card_type", map[string]any{"name": "尊享卡", "kind": "stored_value", "validity_kind": "none"}, 200).Body["id"].(string)
	goldTypeID := s.Call(t, s.Owner, "create_card_type", map[string]any{"name": "金卡", "kind": "stored_value", "validity_kind": "none"}, 200).Body["id"].(string)
	expTypeID := s.Call(t, s.Owner, "create_card_type", map[string]any{"name": "体验储值卡", "kind": "stored_value", "validity_kind": "days_after_open", "validity_days": 1}, 200).Body["id"].(string)
	countTypeID := s.Call(t, s.Owner, "create_card_type", map[string]any{
		"name": "洗剪次卡", "kind": "count", "validity_kind": "none",
		"items": []any{map[string]any{"item_id": cutID, "paid_count": 5, "gift_count": 0, "unit_price": "50.00"}},
	}, 200).Body["id"].(string)

	// 先在 12-01 给张先生开一张 1 天有效期的体验储值卡（到 12-10 已过期），再切回 12-10 开一张尊享卡和一张洗剪次卡。
	s.SetNow(time.Date(2026, 12, 1, 10, 0, 0, 0, settings.Location))
	s.Call(t, s.Owner, "open_card", map[string]any{
		"customer_id": s.zhang, "card_type_id": expTypeID, "principal": "100.00", "bonus": "0.00",
		"sales_staff_ids": []any{s.feng}, "payments": []any{map[string]any{"method": "cash", "amount": "100.00"}},
	}, 200)
	s.SetNow(time.Date(2026, 12, 10, 14, 0, 0, 0, settings.Location))
	vipCardID := s.Call(t, s.Owner, "open_card", map[string]any{
		"customer_id": s.zhang, "card_type_id": vipTypeID, "principal": "500.00", "bonus": "0.00",
		"sales_staff_ids": []any{s.feng}, "payments": []any{map[string]any{"method": "cash", "amount": "500.00"}},
	}, 200).Body["id"].(string)
	s.Call(t, s.Owner, "open_card", map[string]any{
		"customer_id": s.zhang, "card_type_id": countTypeID, "principal": "0.00", "bonus": "0.00",
		"sales_staff_ids": []any{s.feng}, "payments": []any{map[string]any{"method": "cash", "amount": "250.00"}},
	}, 200)

	// 1. 省略 card：次卡不可充值、体验储值卡已过期，仅剩 1 张有效未过期可充值卡「尊享卡」，自动选中并起草。
	autoRes := callFillTool(t, s, s.Owner, "fill_card", map[string]any{
		"action":      "recharge",
		"customer":    map[string]any{"text": "张先生"},
		"principal":   "500.00",
		"sales_staff": []any{map[string]any{"text": "阿峰"}},
		"payments":    []any{map[string]any{"method": "cash"}},
	})
	if autoRes["status"] != "drafted" {
		t.Fatalf("recharge auto-select unique active stored_value card = %+v", autoRes)
	}
	if gotID := autoRes["draft"].(map[string]any)["params"].(map[string]any)["card_id"]; gotID != vipCardID {
		t.Fatalf("auto-selected card_id = %v, want %s", gotID, vipCardID)
	}

	// 2. 把泛称「储值卡」填进 card_type（省略 card）：按 kind=stored_value 回退匹配到「尊享卡」并起草。
	fallbackRes := callFillTool(t, s, s.Owner, "fill_card", map[string]any{
		"action":      "recharge",
		"customer":    map[string]any{"text": "张先生"},
		"card_type":   map[string]any{"text": "储值卡"},
		"principal":   "300.00",
		"sales_staff": []any{map[string]any{"text": "阿峰"}},
		"payments":    []any{map[string]any{"method": "wechat"}},
	})
	if fallbackRes["status"] != "drafted" {
		t.Fatalf("recharge card_type=储值卡 fallback = %+v", fallbackRes)
	}
	if gotID := fallbackRes["draft"].(map[string]any)["params"].(map[string]any)["card_id"]; gotID != vipCardID {
		t.Fatalf("card_type fallback card_id = %v, want %s", gotID, vipCardID)
	}

	// 3. adjust 带 card_type="储值卡" + principal（省略 card）：定位到「尊享卡」且不篡改 card_type_id。
	adjByKind := callFillTool(t, s, s.Owner, "fill_card", map[string]any{
		"action":    "adjust",
		"customer":  map[string]any{"text": "张先生"},
		"card_type": map[string]any{"text": "储值卡"},
		"principal": "600.00",
		"reason":    "余额核对",
	})
	if adjByKind["status"] != "drafted" {
		t.Fatalf("adjust with card_type=储值卡 = %+v", adjByKind)
	}
	adjParams := adjByKind["draft"].(map[string]any)["params"].(map[string]any)
	if adjParams["card_id"] != vipCardID || adjParams["card_type_id"] != nil {
		t.Fatalf("adjust params = %+v, want card_id=%s and no card_type_id", adjParams, vipCardID)
	}

	// 4. 再给张先生开一张有效未过期储值卡「金卡」：此时有 2 张可充值有效卡，recharge 必须返回 choose 卡片。
	s.Call(t, s.Owner, "open_card", map[string]any{
		"customer_id": s.zhang, "card_type_id": goldTypeID, "principal": "800.00", "bonus": "0.00",
		"sales_staff_ids": []any{s.feng}, "payments": []any{map[string]any{"method": "cash", "amount": "800.00"}},
	}, 200)
	chooseRes := callFillTool(t, s, s.Owner, "fill_card", map[string]any{
		"action":      "recharge",
		"customer":    map[string]any{"text": "张先生"},
		"principal":   "500.00",
		"sales_staff": []any{map[string]any{"text": "阿峰"}},
		"payments":    []any{map[string]any{"method": "cash"}},
	})
	if chooseRes["status"] != "choose" {
		t.Fatalf("expected choose for 2 active stored_value cards, got %+v", chooseRes)
	}
	cands := chooseRes["choices"].(map[string]any)["fields"].([]any)[0].(map[string]any)["candidates"].([]any)
	if len(cands) != 2 {
		t.Fatalf("expected 2 rechargeable card candidates, got %d: %+v", len(cands), cands)
	}
	s.submitBoth(chooseRes, "card", "card", cands[0].(map[string]any)["id"].(string), "recharge_card")
}

// 验证 fill_card（开卡、充值、调卡 + 权限保护）、fill_groupbuy_order、fill_appointment(cancel) 与口语化别名回退（「剪个发」→「剪发」）。
func TestFillCardGroupbuyCancelAndColloquialAlias(t *testing.T) {
	s := newFillShop(t)
	s.SetNow(time.Date(2026, 12, 10, 14, 0, 0, 0, settings.Location))

	// 1. 口语化项目叫法：「剪个发」自动回退解析到「剪发」。
	colloq := callFillTool(t, s, s.Owner, "fill_order", map[string]any{
		"customer": map[string]any{"text": "张先生"},
		"items":    []any{cutBy("剪个发", "阿峰")},
	})
	if colloq["status"] != "drafted" {
		t.Fatalf("colloquial 剪个发 should resolve to 剪发, got %+v", colloq)
	}

	// 2. fill_card：开卡（省略收款金额自动补齐）→ 充值 → 调卡（前台无 card.adjust 被拒）。
	s.Call(t, s.Owner, "create_card_type", map[string]any{"name": "尊享卡", "kind": "stored_value", "validity_kind": "none"}, 200)
	openRes := callFillTool(t, s, s.Owner, "fill_card", map[string]any{
		"action":      "open",
		"customer":    map[string]any{"text": "张先生"},
		"card_type":   map[string]any{"text": "尊享卡"},
		"principal":   "1000.00",
		"sales_staff": []any{map[string]any{"text": "我"}},
		"payments":    []any{map[string]any{"method": "wechat"}},
	})
	if openRes["status"] != "drafted" {
		t.Fatalf("fill_card open = %+v", openRes)
	}
	od := openRes["draft"].(map[string]any)
	s.Call(t, s.Owner, "confirm_draft", map[string]any{"id": od["id"], "version": od["version"]}, 200)

	rechRes := callFillTool(t, s, s.Owner, "fill_card", map[string]any{
		"action":      "recharge",
		"customer":    map[string]any{"text": "张先生"},
		"principal":   "500.00",
		"sales_staff": []any{map[string]any{"text": "我"}},
		"payments":    []any{map[string]any{"method": "cash"}},
	})
	if rechRes["status"] != "drafted" {
		t.Fatalf("fill_card recharge = %+v", rechRes)
	}
	rd := rechRes["draft"].(map[string]any)
	s.Call(t, s.Owner, "confirm_draft", map[string]any{"id": rd["id"], "version": rd["version"]}, 200)

	_, front := s.Hire("前台乙", "012", "front-no-adjust", s.Role("前台"))
	adjRaw, _ := json.Marshal(map[string]any{
		"action": "adjust", "customer": map[string]any{"text": "张先生"}, "principal": "1200.00", "reason": "核账",
	})
	if _, err := s.Registry.CallChatTool(context.Background(), s.MustCaller(front), "fill_card", adjRaw); !errors.Is(err, ops.ErrForbidden) {
		t.Fatalf("front desk without card.adjust: err = %v, want ErrForbidden", err)
	}

	// 3. fill_groupbuy_order：1 次自动匹配当天已核销未关联的美团券和商品。
	s.Groupbuy.Register("meituan", fakeprovider.New("meituan", s.Now()))
	cutID := s.Call(t, s.Owner, "list_items", map[string]any{"query": "剪发"}, 200).Body["items"].([]any)[0].(map[string]any)["id"].(string)
	s.Call(t, s.Owner, "create_groupbuy_deal", map[string]any{"platform": "meituan", "name": "美团单人剪发", "purchase_price": "59.90", "item_id": cutID}, 200)
	s.Call(t, s.Owner, "redeem_coupon", groupbuy.CouponRequest{Platform: "meituan", CouponCode: "mt-001", Key: "mt-001"}, 200)
	gbChoice := callFillTool(t, s, s.Owner, "fill_groupbuy_order", map[string]any{"platform": "meituan", "customer": ref("王姐"), "staff": []any{map[string]any{"who": ref("阿峰")}}})
	s.submitBoth(gbChoice, "groupbuy", "customer", s.wangB.String(), "open_groupbuy_order")
	gbRes := callFillTool(t, s, s.Owner, "fill_groupbuy_order", map[string]any{
		"platform": "meituan",
		"customer": map[string]any{"text": "张先生"},
		"staff":    []any{map[string]any{"who": map[string]any{"text": "阿峰"}}},
	})
	if gbRes["status"] != "drafted" {
		t.Fatalf("fill_groupbuy_order = %+v", gbRes)
	}
	gd := gbRes["draft"].(map[string]any)
	s.Call(t, s.Owner, "confirm_draft", map[string]any{"id": gd["id"], "version": gd["version"]}, 200)

	// 4. fill_appointment cancel：先建预约，再测试缺原因返回 missing，补齐原因后起草 cancel_appointment。
	start := time.Date(2026, 12, 11, 16, 0, 0, 0, settings.Location)
	s.Call(t, s.Owner, "create_appointment", map[string]any{
		"customer_id": s.zhang, "staff_id": s.feng, "starts_at": start.Format(time.RFC3339),
	}, 200)
	missCancel := callFillTool(t, s, s.Owner, "fill_appointment", map[string]any{
		"action":   "cancel",
		"customer": map[string]any{"text": "张先生"},
	})
	if missCancel["status"] != "missing" || !strings.Contains(missCancel["ask"].(string), "取消原因") {
		t.Fatalf("expected missing cancel_reason, got %+v", missCancel)
	}
	okCancel := callFillTool(t, s, s.Owner, "fill_appointment", map[string]any{
		"action":        "cancel",
		"customer":      map[string]any{"text": "张先生"},
		"cancel_reason": "顾客取消",
	})
	if okCancel["status"] != "drafted" || okCancel["draft"].(map[string]any)["operation"] != "cancel_appointment" {
		t.Fatalf("fill_appointment cancel = %+v", okCancel)
	}
	if okCancel["draft"].(map[string]any)["id"] == uuid.Nil.String() {
		t.Fatal("empty draft id")
	}
}

// 验证填槽位里三条收款/支付金额规则错误（CODING_STANDARDS.md rule_messages_test.go）。
func TestFillPaymentRuleRejections(t *testing.T) {
	s := newFillShop(t)
	s.SetNow(time.Date(2026, 12, 10, 14, 0, 0, 0, settings.Location))
	caller := s.MustCaller(s.Owner)

	// 1. 开卡组合收款里显式金额超过应收本金：拒绝「收款合计超过了应收金额」。
	s.Call(t, s.Owner, "create_card_type", map[string]any{"name": "银卡", "kind": "stored_value", "validity_kind": "none"}, 200)
	cardRaw, _ := json.Marshal(map[string]any{
		"action":      "open",
		"customer":    map[string]any{"text": "张先生"},
		"card_type":   map[string]any{"text": "银卡"},
		"principal":   "100.00",
		"sales_staff": []any{map[string]any{"text": "我"}},
		"payments": []any{
			map[string]any{"method": "cash", "amount": "150.00"},
			map[string]any{"method": "wechat"},
		},
	})
	if _, err := s.Registry.CallChatTool(context.Background(), caller, "fill_card", cardRaw); err == nil || !strings.Contains(err.Error(), "收款合计超过了应收金额") {
		t.Fatalf("overpaid card sale: err = %v", err)
	}

	// 2. 结账显式支付金额超过实收：拒绝「支付金额超过了实收」。
	od := callFillTool(t, s, s.Owner, "fill_order", map[string]any{
		"customer": map[string]any{"text": "张先生"},
		"items":    []any{cutBy("剪发", "阿峰")},
	})["draft"].(map[string]any)
	s.Call(t, s.Owner, "confirm_draft", map[string]any{"id": od["id"], "version": od["version"]}, 200)

	overRaw, _ := json.Marshal(map[string]any{
		"customer": map[string]any{"text": "张先生"},
		"payments": []any{map[string]any{"method": "cash", "amount": "150.00"}},
	})
	if _, err := s.Registry.CallChatTool(context.Background(), caller, "fill_checkout", overRaw); err == nil || !strings.Contains(err.Error(), "支付金额超过了实收") {
		t.Fatalf("overpaid checkout: err = %v", err)
	}

	// 3. 结账第一笔已付满实收，第二笔省略金额：拒绝「其余支付或团购抵扣已覆盖实收，不需要再补这笔支付」。
	extraRaw, _ := json.Marshal(map[string]any{
		"customer": map[string]any{"text": "张先生"},
		"payments": []any{
			map[string]any{"method": "cash", "amount": "100.00"},
			map[string]any{"method": "wechat"},
		},
	})
	if _, err := s.Registry.CallChatTool(context.Background(), caller, "fill_checkout", extraRaw); err == nil || !strings.Contains(err.Error(), "其余支付或团购抵扣已覆盖实收，不需要再补这笔支付") {
		t.Fatalf("redundant second payment: err = %v", err)
	}
}
