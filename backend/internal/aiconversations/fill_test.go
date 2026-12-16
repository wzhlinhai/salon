package aiconversations_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ai/aitest"
	"github.com/wzhlinhai/salon/backend/internal/aiconversations"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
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
	model := &aitest.Model{Handler: func(_ context.Context, n int, messages []ai.Message, _ []ops.Tool) (ai.Message, error) {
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
	if len(card) != 3 {
		t.Fatalf("private card fields: %v", card)
	}
	args := map[string]any{"selections": map[string]string{"customer": picked}, "message_id": answer["id"], "tool_call_id": "call_fill"}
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
	wrong := map[string]any{"selections": args["selections"], "message_id": args["message_id"], "tool_call_id": "call_other"}
	if r := s.HTTPWithToken(t, s.Owner, "submit_fill", wrong); r.Status != 409 || r.Body["detail"] != "这条回答里没有这张点选卡片" {
		t.Fatal(r)
	}
	_, other := s.Hire("前台甲", "003", "front", s.Role("前台"))
	args["message_id"] = answer["id"]
	if r := s.HTTPWithToken(t, other, "submit_fill", args); r.Status != 404 || r.Detail() != "not found" {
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
	if r := s.HTTPWithToken(t, s.Owner, "submit_fill", args); r.Status != 404 || r.Detail() != "not found" {
		t.Fatal(r)
	}
	args["message_id"] = uuid.New()
	if r := s.HTTPWithToken(t, s.Owner, "submit_fill", args); r.Status != 404 || r.Detail() != "not found" {
		t.Fatal(r)
	}
}

// 「明天下午三点给王姐约阿峰」：两位王姐，fill_appointment 的卡片带 booking 存在回答上；点选后阿峰那时被占，
// 卡片写上照问的话、不起草；腾出时段后再交一次就起草，卡片记下草稿。卡片只认出它的工具。
func TestFillAppointmentCardOnAnswerThenSubmit(t *testing.T) {
	s := optest.OpenShop(t)
	s.SetNow(settings.Date(time.Now()).Add(12 * time.Hour))
	feng, _ := s.Hire("阿峰", "002", "feng")
	var picked, other string
	for _, phone := range []string{"13800000001", "13900000002"} {
		other = picked
		picked = call(t, s, s.Owner, "create_customer", map[string]any{"name": "王姐", "phone": phone, "gender": "female"}).Body["customer"].(map[string]any)["id"].(string)
	}
	day := settings.Date(s.Now()).AddDate(0, 0, 1)
	start := time.Date(day.Year(), day.Month(), day.Day(), 15, 0, 0, 0, settings.Location).Format(time.RFC3339)
	model := &aitest.Model{Handler: func(_ context.Context, n int, _ []ai.Message, _ []ops.Tool) (ai.Message, error) {
		if n == 1 {
			return ai.Message{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{{ID: "call_appt", Name: "fill_appointment",
				Arguments: `{"customer":{"text":"王姐"},"staff":{"text":"阿峰"},"starts_at":"` + start + `"}`}}}, nil
		}
		return ai.Message{Role: ai.RoleAssistant, Content: "有两位王姐，请在卡片上点选。"}, nil
	}}
	s.SetAIModel(model)
	body := send(t, s, s.Owner, "明天下午三点给王姐约阿峰", nil)
	answer := lastAnswer(t, s, body["conversation_id"])
	card := answer["choices"].([]any)[0].(map[string]any)
	if card["op"] != "fill_appointment" || len(card["fields"].([]any)) != 1 {
		t.Fatal(card)
	}
	if len(card) != 3 {
		t.Fatalf("private card fields: %v", card)
	}
	args := map[string]any{"selections": map[string]string{"customer": picked}, "message_id": answer["id"], "tool_call_id": "call_appt"}
	// 客户端不能用另外一个工具替换卡片的授权。
	wrong := map[string]any{"op": "fill_order", "message_id": answer["id"], "tool_call_id": "call_appt", "selections": args["selections"]}
	if r := s.HTTPWithToken(t, s.Owner, "submit_fill", wrong); r.Status != 422 || r.Detail() != "validation failed" {
		t.Fatal(r)
	}
	blocking := call(t, s, s.Owner, "create_appointment", map[string]any{"customer_id": other, "staff_id": feng, "starts_at": start}).Body["id"]
	if done := call(t, s, s.Owner, "submit_fill", args).Body; done["status"] != "conflict" || done["draft"] != nil {
		t.Fatal(done)
	}
	card = lastAnswer(t, s, body["conversation_id"])["choices"].([]any)[0].(map[string]any)
	if card["draft_id"] != nil || len(card["fields"].([]any)) != 0 || !strings.HasSuffix(card["ask"].(string), "已有预约，换个时间还是换人？") {
		t.Fatal(card)
	}
	// 点选后遇到冲突，LoadHistory 应带出零 PII 的【已选槽位】上下文（只含编号，不含顾客姓名和手机号）。
	convID := uuid.MustParse(body["conversation_id"].(string))
	var hist aiconversations.History
	if err := db.InTenant(t.Context(), s.Pool, s.Res.TenantID, func(q *dbgen.Queries) error {
		var err error
		hist, err = aiconversations.LoadHistory(t.Context(), q, s.Res.StoreID, convID, 999)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	foundSlots := false
	for _, m := range hist.Messages {
		if strings.HasPrefix(m.Content, aiconversations.SelectedSlotsPrefix) {
			foundSlots = true
			if !strings.Contains(m.Content, picked) || strings.Contains(m.Content, "王姐") || strings.Contains(m.Content, "13900000002") {
				t.Fatalf("selected slots context must carry UUID only (zero PII): %s", m.Content)
			}
		}
	}
	if !foundSlots {
		t.Fatalf("expected %s in history after conflict, got %+v", aiconversations.SelectedSlotsPrefix, hist.Messages)
	}

	call(t, s, s.Owner, "cancel_appointment", map[string]any{"id": blocking, "reason": "顾客取消"})
	args["selections"] = map[string]string{}
	done := call(t, s, s.Owner, "submit_fill", args).Body
	if done["status"] != "drafted" || done["draft"].(map[string]any)["operation"] != "create_appointment" {
		t.Fatal(done)
	}
	answer = lastAnswer(t, s, body["conversation_id"])
	card = answer["choices"].([]any)[0].(map[string]any)
	if card["draft_id"] != done["draft"].(map[string]any)["id"] || done["draft"].(map[string]any)["params"].(map[string]any)["customer_id"] != picked {
		t.Fatal(card)
	}
}

func lastAnswer(t *testing.T, s *optest.Shop, conversationID any) map[string]any {
	t.Helper()
	messages := conversationMessages(t, s, conversationID)
	return messages[len(messages)-1]
}
