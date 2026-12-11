package storeai_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/staff"
)

// seedChatConversation 用 SQL 给 staffID 在 storeID 门店下放一段空对话。
func seedChatConversation(t *testing.T, shop *optest.Shop, storeID, staffID uuid.UUID) uuid.UUID {
	t.Helper()
	id := uuid.New()
	tx := dbtest.AppTx(t, shop.Pool, shop.Res.TenantID)
	dbtest.Exec(t, tx, `INSERT INTO ai_conversations (tenant_id, store_id, id, staff_id, title, created_at, updated_at) VALUES ($1, $2, $3, $4, '对话', now(), now())`,
		shop.Res.TenantID, storeID, id, staffID)
	dbtest.Commit(t, tx)
	return id
}

// seedChatTrace 放一行调用过程，返回它的编号。
func seedChatTrace(t *testing.T, shop *optest.Shop, storeID, conversation uuid.UUID, startedAt time.Time, failure *string, messages []ai.Message) uuid.UUID {
	t.Helper()
	raw, err := json.Marshal(messages)
	if err != nil {
		t.Fatal(err)
	}
	id := uuid.New()
	tx := dbtest.AppTx(t, shop.Pool, shop.Res.TenantID)
	dbtest.Exec(t, tx, `INSERT INTO ai_chat_traces (tenant_id, store_id, id, conversation_id, run_id, ok, error, messages, created_at) VALUES ($1, $2, $3, $4, 'r', $5, $6, $7, $8)`,
		shop.Res.TenantID, storeID, id, conversation, failure == nil, failure, raw, startedAt)
	dbtest.Commit(t, tx)
	return id
}

// seedChatTurn 放一行延迟记录，返回它的编号。
func seedChatTurn(t *testing.T, shop *optest.Shop, storeID, conversation uuid.UUID, startedAt time.Time, totalMs, calls int, ok bool) uuid.UUID {
	t.Helper()
	id := uuid.New()
	tx := dbtest.AppTx(t, shop.Pool, shop.Res.TenantID)
	dbtest.Exec(t, tx, `INSERT INTO ai_chat_turns (tenant_id, store_id, id, conversation_id, started_at, first_reply_ms, total_ms, model_calls, ok) VALUES ($1, $2, $3, $4, $5, 120, $6, $7, $8)`,
		shop.Res.TenantID, storeID, id, conversation, startedAt, totalMs, calls, ok)
	dbtest.Commit(t, tx)
	return id
}

func turnList(body map[string]any) []map[string]any {
	var out []map[string]any
	for _, item := range body["turns"].([]any) {
		out = append(out, item.(map[string]any))
	}
	return out
}

func toolCall(id, name, args string) ai.Message {
	return ai.Message{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{{ID: id, Name: name, Arguments: args}}}
}

// 员工只看自己的对话，老板看本店任何员工的；别的员工、别的门店、别的租户的人看不到，一律「不存在」。
func TestChatTurnsScope(t *testing.T) {
	shop, now, stylistID, stylist := chatShop(t, nil)
	_, other := shop.Hire("小王", "003", "wang01", shop.Role("发型师"))
	mine := seedChatConversation(t, shop, shop.Res.StoreID, stylistID)
	seedChatTrace(t, shop, shop.Res.StoreID, mine, now, nil, []ai.Message{{Role: ai.RoleUser, Content: "查一下"}, {Role: ai.RoleAssistant, Content: "好"}})
	turn := turnList(shop.Call(t, stylist, "list_ai_chat_turns", map[string]any{"conversation_id": mine}, 200).Body)
	if len(turn) != 1 {
		t.Fatalf("own turns = %v", turn)
	}
	id := turn[0]["id"].(string)

	for name, token := range map[string]string{"本人": stylist, "老板": shop.Owner} {
		if got := turnList(shop.Call(t, token, "list_ai_chat_turns", map[string]any{"conversation_id": mine}, 200).Body); len(got) != 1 {
			t.Fatalf("%s sees %d turns, want 1", name, len(got))
		}
		shop.Call(t, token, "get_ai_chat_turn", map[string]any{"conversation_id": mine, "id": id}, 200)
	}
	// 老板自己的对话，员工看不到（不分层级，只认本人和老板）。
	ownerConversation := seedChatConversation(t, shop, shop.Res.StoreID, shop.Res.OwnerID)
	ownerTrace := seedChatTrace(t, shop, shop.Res.StoreID, ownerConversation, now, nil, []ai.Message{{Role: ai.RoleUser, Content: "老板的话"}})

	// 同租户另一家门店的对话：老板登录在本店，看不到。
	otherStore := uuid.New()
	tx := dbtest.AppTx(t, shop.Pool, shop.Res.TenantID)
	dbtest.Exec(t, tx, `INSERT INTO stores (id, tenant_id, name) VALUES ($1, $2, '另一门店')`, otherStore, shop.Res.TenantID)
	dbtest.Commit(t, tx)
	foreignStoreConversation := seedChatConversation(t, shop, otherStore, stylistID)
	foreignStoreTrace := seedChatTrace(t, shop, otherStore, foreignStoreConversation, now, nil, nil)

	// 另一个租户的老板。
	if _, err := staff.Bootstrap(context.Background(), shop.Pool, staff.BootstrapInput{TenantName: "第二家", StoreName: "第二家", OwnerName: "李老板", OwnerNumber: "001", OwnerAccount: "other", OwnerPassword: "other-password"}); err != nil {
		t.Fatal(err)
	}
	foreignOwner := shop.MustLogin("other", "other-password")

	type probe struct {
		who, token   string
		conversation uuid.UUID
		trace        string
	}
	for _, p := range []probe{
		{"别的员工看本人的", other, mine, id},
		{"员工看老板的", stylist, ownerConversation, ownerTrace.String()},
		{"老板看别的门店的", shop.Owner, foreignStoreConversation, foreignStoreTrace.String()},
		{"别的租户的老板", foreignOwner, mine, id},
		{"不存在的对话", shop.Owner, uuid.New(), id},
	} {
		if r := shop.Call(t, p.token, "list_ai_chat_turns", map[string]any{"conversation_id": p.conversation}, 0); r.Status != 404 || !strings.Contains(r.Detail(), ops.ErrNotFound.Error()) {
			t.Errorf("%s: list = %d %s, want 404 not found", p.who, r.Status, r.Detail())
		}
		if r := shop.Call(t, p.token, "get_ai_chat_turn", map[string]any{"conversation_id": p.conversation, "id": p.trace}, 0); r.Status != 404 || !strings.Contains(r.Detail(), ops.ErrNotFound.Error()) {
			t.Errorf("%s: get = %d %s, want 404 not found", p.who, r.Status, r.Detail())
		}
	}
	// 轮编号属于另一段对话时，换成自己能看的对话来取也是「不存在」。
	if r := shop.Call(t, shop.Owner, "get_ai_chat_turn", map[string]any{"conversation_id": ownerConversation, "id": id}, 0); r.Status != 404 || !strings.Contains(r.Detail(), ops.ErrNotFound.Error()) {
		t.Errorf("a turn of another conversation: %d %s, want 404 not found", r.Status, r.Detail())
	}
	if got := turnList(shop.Call(t, shop.Owner, "list_ai_chat_turns", map[string]any{"conversation_id": ownerConversation}, 200).Body); len(got) != 1 {
		t.Errorf("owner reads the own conversation: %d turns, want 1", len(got))
	}
}

// 这两个操作不向 AI 开放。
func TestChatTurnOperationsAreNotOpenToAI(t *testing.T) {
	shop, _, stylistID, _ := chatShop(t, nil)
	conversation := seedChatConversation(t, shop, shop.Res.StoreID, stylistID)
	trace := seedChatTrace(t, shop, shop.Res.StoreID, conversation, time.Now(), nil, []ai.Message{{Role: ai.RoleUser, Content: "查一下"}})
	caller := shop.MustCaller(shop.Owner)
	// 同样的参数老板经 HTTP 能读到，所以 AI 调用失败只能是因为没向它开放。
	for op, args := range map[string]any{
		"list_ai_chat_turns": map[string]any{"conversation_id": conversation},
		"get_ai_chat_turn":   map[string]any{"conversation_id": conversation, "id": trace},
	} {
		shop.Call(t, shop.Owner, op, args, 200)
		if r := shop.AI(t, caller, op, args); r.Err == nil {
			t.Errorf("%s is callable by the AI: %v", op, r.Body)
		}
	}
}

// 调用过程被清掉、对话还在：列表里标出过期，详情返回明确的 expired 状态（不是 404、不是空列表），耗时来自还在的延迟记录；
// 没有延迟记录也没有调用过程的编号才是 404。
func TestChatTurnExpiredState(t *testing.T) {
	shop, now, stylistID, stylist := chatShop(t, nil)
	conversation := seedChatConversation(t, shop, shop.Res.StoreID, stylistID)
	old := now.Add(-10 * 24 * time.Hour)
	expired := seedChatTurn(t, shop, shop.Res.StoreID, conversation, old, 4200, 3, true)
	live := seedChatTrace(t, shop, shop.Res.StoreID, conversation, now, nil, []ai.Message{{Role: ai.RoleUser, Content: "查一下"}, toolCall("c1", "find_customer", `{"q":"张"}`)})
	seedChatTurn(t, shop, shop.Res.StoreID, conversation, now, 900, 2, true)

	turns := turnList(shop.Call(t, stylist, "list_ai_chat_turns", map[string]any{"conversation_id": conversation}, 200).Body)
	if len(turns) != 2 {
		t.Fatalf("turns = %v, want the expired one and the live one", turns)
	}
	first, second := turns[0], turns[1]
	if first["id"] != expired.String() || first["expired"] != true || first["tool_calls"] != nil || first["failed_tool_calls"] != nil || first["duration_ms"] != float64(4200) || first["model_calls"] != float64(3) {
		t.Fatalf("expired turn = %v", first)
	}
	if second["id"] != live.String() || second["expired"] != false || second["tool_calls"] != float64(1) || second["duration_ms"] != float64(900) {
		t.Fatalf("live turn = %v", second)
	}

	detail := shop.Call(t, stylist, "get_ai_chat_turn", map[string]any{"conversation_id": conversation, "id": expired}, 200).Body
	if detail["expired"] != true || len(detail["steps"].([]any)) != 0 || detail["turn"].(map[string]any)["duration_ms"] != float64(4200) || detail["turn"].(map[string]any)["expired"] != true {
		t.Fatalf("expired detail = %v", detail)
	}
	if r := shop.Call(t, stylist, "get_ai_chat_turn", map[string]any{"conversation_id": conversation, "id": uuid.New()}, 0); r.Status != 404 || !strings.Contains(r.Detail(), ops.ErrNotFound.Error()) {
		t.Fatalf("unknown turn: %d %s, want 404 not found", r.Status, r.Detail())
	}
}

// 没存延迟记录的一轮（调用过程在）：耗时、模型调用次数为空，不造数字。
func TestChatTurnWithoutLatencyRecordHasNoFigures(t *testing.T) {
	shop, now, stylistID, stylist := chatShop(t, nil)
	conversation := seedChatConversation(t, shop, shop.Res.StoreID, stylistID)
	seedChatTrace(t, shop, shop.Res.StoreID, conversation, now, nil, []ai.Message{{Role: ai.RoleUser, Content: "查一下"}})
	turn := turnList(shop.Call(t, stylist, "list_ai_chat_turns", map[string]any{"conversation_id": conversation}, 200).Body)[0]
	if turn["duration_ms"] != nil || turn["model_calls"] != nil || turn["first_reply_ms"] != nil || turn["expired"] != false {
		t.Fatalf("turn = %v", turn)
	}
}

// 详情按时间顺序给本轮的步骤（不含更早几轮的历史）：员工的话、模型回复、每次工具调用连同参数和结果；失败的调用标出失败；成功的不标。
func TestChatTurnDetailStepsAreOrderedAndFailuresMarked(t *testing.T) {
	shop, now, stylistID, stylist := chatShop(t, nil)
	conversation := seedChatConversation(t, shop, shop.Res.StoreID, stylistID)
	failure := "model_http_500"
	messages := []ai.Message{
		{Role: ai.RoleUser, Content: "上一轮的话"},
		{Role: ai.RoleAssistant, Content: "上一轮的回答"},
		{Role: ai.RoleUser, Content: "查张三的卡"},
		{Role: ai.RoleAssistant, Content: "先查一下", ToolCalls: []ai.ToolCall{{ID: "c1", Name: "find_customer", Arguments: `{"q":"张三"}`}, {ID: "c2", Name: "get_card", Arguments: `{"id":"x"}`}}},
		{Role: ai.RoleTool, ToolCallID: "c1", Content: `{"id":"x"}`},
		{Role: ai.RoleTool, ToolCallID: "c2", Content: "没有这张卡", Failed: true},
		toolCall("c3", "list_cards", `{}`),
	}
	id := seedChatTrace(t, shop, shop.Res.StoreID, conversation, now, &failure, messages)
	seedChatTurn(t, shop, shop.Res.StoreID, conversation, now, 1500, 3, false)

	turn := turnList(shop.Call(t, stylist, "list_ai_chat_turns", map[string]any{"conversation_id": conversation}, 200).Body)[0]
	if turn["ok"] != false || turn["failure"] != failure || turn["tool_calls"] != float64(3) || turn["failed_tool_calls"] != float64(1) || turn["duration_ms"] != float64(1500) {
		t.Fatalf("turn = %v", turn)
	}
	detail := shop.Call(t, stylist, "get_ai_chat_turn", map[string]any{"conversation_id": conversation, "id": id}, 200).Body
	if detail["expired"] != false || detail["turn"].(map[string]any)["duration_ms"] != float64(1500) || detail["turn"].(map[string]any)["model_calls"] != float64(3) {
		t.Fatalf("detail = %v", detail)
	}
	var got []string
	for _, item := range detail["steps"].([]any) {
		s := item.(map[string]any)
		line := s["kind"].(string) + ":" + s["text"].(string) + s["tool_name"].(string)
		if s["kind"] == "tool_call" {
			line += "|" + s["arguments"].(string) + "|" + s["result"].(string)
			if s["failed"] == true {
				line += "|failed"
			}
			if s["finished"] == false {
				line += "|unfinished"
			}
		}
		got = append(got, line)
	}
	want := []string{
		"user:查张三的卡",
		"reply:先查一下",
		`tool_call:find_customer|{"q":"张三"}|{"id":"x"}`,
		`tool_call:get_card|{"id":"x"}|没有这张卡|failed`,
		"tool_call:list_cards|{}||unfinished",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("steps = %q, want %q", got, want)
	}
}

// 没有完整手机号权限的人读到的失败原因、员工的话、回复、参数和结果里的手机号是遮过的；有权限的（前台、老板）读到原文。
func TestChatTurnMasksPhonesWithoutTheFullPhonePermission(t *testing.T) {
	shop, now, stylistID, stylist := chatShop(t, nil)
	frontDeskID, frontDesk := shop.Hire("小王", "003", "wang01", shop.Role("前台"))
	const phone = "13812345678"
	const masked = "138****5678"
	failure := "失败 " + phone
	// 员工只看自己的对话，所以每个人读自己名下那段。
	seed := func(staffID uuid.UUID) (conversation, trace uuid.UUID) {
		conversation = seedChatConversation(t, shop, shop.Res.StoreID, staffID)
		return conversation, seedChatTrace(t, shop, shop.Res.StoreID, conversation, now, &failure, []ai.Message{
			{Role: ai.RoleUser, Content: "查 " + phone},
			{Role: ai.RoleAssistant, Content: "打给 " + phone, ToolCalls: []ai.ToolCall{{ID: "c1", Name: "remind", Arguments: `{"phone":"` + phone + `"}`}}},
			{Role: ai.RoleTool, ToolCallID: "c1", Content: "号码 " + phone, Failed: true},
		})
	}
	for _, who := range []struct {
		name, token string
		staffID     uuid.UUID
		wantMasked  bool
	}{
		{"stylist without the permission", stylist, stylistID, true},
		{"front desk with the permission", frontDesk, frontDeskID, false},
		{"owner", shop.Owner, shop.Res.OwnerID, false},
	} {
		conversation, id := seed(who.staffID)
		listed := shop.Call(t, who.token, "list_ai_chat_turns", map[string]any{"conversation_id": conversation}, 200).Body
		detail := shop.Call(t, who.token, "get_ai_chat_turn", map[string]any{"conversation_id": conversation, "id": id}, 200).Body
		for what, body := range map[string]any{"list": listed, "detail": detail} {
			text := fmt.Sprint(body)
			if strings.Contains(text, phone) == who.wantMasked || strings.Contains(text, masked) != who.wantMasked {
				t.Fatalf("%s: %s masked = %v wanted, got %s", who.name, what, who.wantMasked, text)
			}
		}
		// 员工的话、回复、参数、结果、失败原因每一处都要遮到。
		if who.wantMasked {
			if n := strings.Count(fmt.Sprint(detail), masked); n != 5 {
				t.Fatalf("masked numbers in detail = %d, want 5 (user, reply, arguments, result, failure): %v", n, detail)
			}
		}
	}
}
