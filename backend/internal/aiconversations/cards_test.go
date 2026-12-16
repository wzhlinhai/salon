package aiconversations_test

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ai/aitest"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// 结果卡片（工单 #616 第三部分）：只读工具调成功就在这条回答上挂一张卡片，只带操作名和参数（顾客是真实编号），
// 同一轮重复查同样的东西只挂一张；模型拿到的工具结果多一句「员工已看到卡片，只做解读」。
func TestReadToolsLeaveResultCards(t *testing.T) {
	s := optest.OpenShop(t)
	s.SetNow(settings.Date(time.Now()).Add(12 * time.Hour))
	day := settings.Date(s.Now()).Format(time.DateOnly)
	customer := call(t, s, s.Owner, "create_customer", map[string]any{"name": "王丽", "phone": "13800000001", "gender": "female", "note": "怕烫头皮"}).Body["customer"].(map[string]any)["id"].(string)
	report := `{"from":"` + day + `","to":"` + day + `","granularity":"day"}`
	var results []string
	model := &aitest.Model{Handler: func(_ context.Context, n int, messages []ai.Message, _ []ops.Tool) (ai.Message, error) {
		if n == 1 {
			return ai.Message{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{
				{ID: "call_report", Name: "get_business_report", Arguments: report},
				{ID: "call_again", Name: "get_business_report", Arguments: `{ "from": "` + day + `", "to": "` + day + `", "granularity": "day" }`},
				{ID: "call_customer", Name: "get_customer", Arguments: `{"id":"` + customer + `"}`},
				{ID: "call_staff", Name: "list_staff", Arguments: `{}`},
			}}, nil
		}
		// 起草让之前查过的结果作废，再查同样的报表（参数换了顺序）会真的执行一次，卡片仍只挂一张。
		if n == 2 {
			return ai.Message{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{{ID: "call_search_tool", Name: ai.ToolSearchName, Arguments: `{"names":["create_customer"]}`}}}, nil
		}
		if n == 3 {
			return ai.Message{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{{ID: "call_draft", Name: "create_customer", Arguments: `{"name":"新顾客","summary":"建顾客"}`}}}, nil
		}
		if n == 4 {
			return ai.Message{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{{ID: "call_report_again", Name: "get_business_report", Arguments: `{"granularity":"day","to":"` + day + `","from":"` + day + `"}`}}}, nil
		}
		for _, m := range messages {
			if m.Role == ai.RoleTool {
				results = append(results, m.Content)
			}
		}
		return ai.Message{Role: ai.RoleAssistant, Content: "今天还没有结账。"}, nil
	}}
	s.SetAIModel(model)
	body := send(t, s, s.Owner, "今天营业额多少", nil)
	last := conversationMessages(t, s, body["conversation_id"])
	cards := last[len(last)-1]["cards"].([]any)
	if len(cards) != 2 {
		t.Fatalf("cards = %v", cards)
	}
	first, second := cards[0].(map[string]any), cards[1].(map[string]any)
	if first["kind"] != "report" || first["op"] != "get_business_report" || first["tool_call_id"] != "call_report" {
		t.Fatal(first)
	}
	var want map[string]any
	if err := json.Unmarshal([]byte(report), &want); err != nil || !reflect.DeepEqual(first["params"], want) {
		t.Fatalf("report params = %v, want %v", first["params"], want)
	}
	if second["kind"] != "customer" || second["op"] != "get_customer" || second["params"].(map[string]any)["id"] != customer {
		t.Fatal(second)
	}
	if len(results) != 7 {
		t.Fatalf("tool results = %v", results)
	}
	// 起草之后的那次报表是真的重新执行了，不是护栏给的上次结果。
	if !strings.Contains(results[5], "建顾客") || strings.Contains(results[6], ai.RepeatedReadNotice) {
		t.Fatalf("the report after the draft was not run again: %v", results[5:])
	}
	noted, kept := 0, false
	for _, r := range results {
		if strings.Contains(r, ai.ResultCardNote) {
			noted++
		}
		kept = kept || strings.Contains(r, "怕烫头皮")
	}
	// 说明放在自己的字段里，顾客档案自带的备注照样给模型。
	if !kept {
		t.Fatalf("the customer's own note is gone: %v", results)
	}
	// 三次营业报表（后两次没另挂卡片，但员工看到的是同一张）和顾客档案带说明，员工名单、找工具和起草没有卡片也没有说明。
	if noted != 4 {
		t.Fatalf("%d results carry the card note: %v", noted, results)
	}

	// 没有报表权限的前台：工具调不成，不挂卡片；员工自己问的回答没有卡片时是空数组。
	_, front := s.Hire("前台甲", "003", "front", s.Role("前台"))
	model = &aitest.Model{Handler: func(_ context.Context, n int, _ []ai.Message, _ []ops.Tool) (ai.Message, error) {
		if n == 1 {
			return ai.Message{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{{ID: "call_report", Name: "get_business_report", Arguments: report}}}, nil
		}
		return ai.Message{Role: ai.RoleAssistant, Content: "你没有看营业报表的权限。"}, nil
	}}
	s.SetAIModel(model)
	body = send(t, s, front, "今天营业额多少", nil)
	messages := call(t, s, front, "get_ai_conversation", map[string]any{"id": body["conversation_id"]}).Body["messages"].([]any)
	for _, m := range messages {
		if cards := m.(map[string]any)["cards"].([]any); len(cards) != 0 {
			t.Fatalf("a caller without the permission got cards: %v", m)
		}
	}
}
