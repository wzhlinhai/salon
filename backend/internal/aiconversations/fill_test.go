package aiconversations_test

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// 「给王姐开个剪发，阿峰做」：店里有两位王姐，fill_order 出点选卡片存在这条回答上，模型看不到候选；
// 员工在卡片上点了一位后 submit_fill 起草，卡片记下草稿、这条回答挂上草稿（工单 #615 的验收场景）。
func TestFillOrderCardOnAnswerThenSubmit(t *testing.T) {
	s := optest.OpenShop(t)
	s.SetNow(settings.Date(time.Now()).Add(12 * time.Hour))
	position := call(t, s, s.Owner, "create_position", map[string]any{"name": "大工"}).Body["id"]
	call(t, s, s.Owner, "create_item", map[string]any{
		"name": "剪发", "price": "100.00", "discountable": true, "labor_fee_amount": nil, "labor_fee_percent": nil,
		"positions": []any{map[string]any{"position_id": position, "required": true}}, "level_prices": []any{}, "member_prices": []any{},
	})
	s.Hire("阿峰", "002", "feng")
	var picked string
	for _, phone := range []string{"13800000001", "13900000002"} {
		picked = call(t, s, s.Owner, "create_customer", map[string]any{"name": "王姐", "phone": phone, "gender": "female"}).Body["customer"].(map[string]any)["id"].(string)
	}
	var toolResult string
	model := &fakeModel{reply: func(n int, messages []ai.Message, _ []ops.Tool) (ai.Message, error) {
		if n == 1 {
			return ai.Message{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{{ID: "call_fill", Name: "fill_order",
				Arguments: `{"customer":{"text":"王姐"},"items":[{"item":{"text":"剪发"},"staff":[{"who":{"text":"阿峰"}}]}],"utterance":"给王姐开个剪发，阿峰做"}`}}}, nil
		}
		toolResult = messages[len(messages)-1].Content
		return ai.Message{Role: ai.RoleAssistant, Content: "有两位王姐，请在卡片上点选。"}, nil
	}}
	s.SetAIModel(model)
	body := send(t, s, s.Owner, "给王姐开个剪发，阿峰做", nil)
	if drafts := body["drafts"].([]any); len(drafts) != 0 {
		t.Fatal(drafts)
	}
	if !strings.Contains(toolResult, `"status":"choose"`) || strings.Contains(toolResult, "candidates") || strings.Contains(toolResult, "0001") {
		t.Fatalf("model saw the card: %s", toolResult)
	}
	last := conversationMessages(t, s, body["conversation_id"])
	answer := last[len(last)-1]
	cards := answer["choices"].([]any)
	if len(cards) != 1 {
		t.Fatal(answer)
	}
	card := cards[0].(map[string]any)
	if card["tool_call_id"] != "call_fill" || card["draft_id"] != nil || len(card["fields"].([]any)) != 1 {
		t.Fatal(card)
	}
	slots := card["slots"].(map[string]any)
	slots["customer"].(map[string]any)["id"] = picked
	args := map[string]any{"op": "fill_order", "slots": slots, "message_id": answer["id"], "tool_call_id": "call_fill"}
	done := call(t, s, s.Owner, "submit_fill", args).Body
	if done["status"] != "drafted" {
		t.Fatal(done)
	}
	draftID := done["draft"].(map[string]any)["id"].(string)
	last = conversationMessages(t, s, body["conversation_id"])
	answer = last[len(last)-1]
	card = answer["choices"].([]any)[0].(map[string]any)
	if card["draft_id"] != draftID || len(card["fields"].([]any)) != 0 {
		t.Fatal(card)
	}
	if drafts := answer["drafts"].([]any); len(drafts) != 1 || drafts[0].(map[string]any)["id"] != draftID {
		t.Fatal(answer["drafts"])
	}
	// 同一张卡片点过就不能再点；别人的回答找不到。
	if r := s.HTTPWithToken(t, s.Owner, "submit_fill", args); r.Status != 409 || r.Body["detail"] != "这张卡片已经选过、起好草稿了" {
		t.Fatal(r)
	}
	// 卡片编号对不上这条回答里的任何卡片。
	wrong := map[string]any{"op": args["op"], "slots": args["slots"], "message_id": args["message_id"], "tool_call_id": "call_other"}
	if r := s.HTTPWithToken(t, s.Owner, "submit_fill", wrong); r.Status != 409 || r.Body["detail"] != "这条回答里没有这张点选卡片" {
		t.Fatal(r)
	}
	_, other := s.Hire("前台甲", "003", "front", s.Role("前台"))
	args["message_id"] = answer["id"]
	if r := s.HTTPWithToken(t, other, "submit_fill", args); r.Status != 404 {
		t.Fatal(r)
	}
	// 只有助手的回答能挂卡片：拿员工自己那条提问的编号来交也找不到。
	for _, m := range last {
		if m["role"] == "user" {
			args["message_id"] = m["id"]
		}
	}
	if args["message_id"] == answer["id"] {
		t.Fatal(last)
	}
	if r := s.HTTPWithToken(t, s.Owner, "submit_fill", args); r.Status != 404 {
		t.Fatal(r)
	}
	args["message_id"] = uuid.New()
	if r := s.HTTPWithToken(t, s.Owner, "submit_fill", args); r.Status != 404 {
		t.Fatal(r)
	}
}
