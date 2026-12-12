package storeai_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/aiconversations"
)

// 只读工具调成功后流里马上有一条 card 事件（工单 #616 第三部分），带出卡的工具调用编号、种类、操作名和参数，不带结果；
// 它在这一轮的 done 之前，回答存库后同一张卡片挂在回答的 cards 里。
func TestConversationStreamSendsACardForAReadTool(t *testing.T) {
	model := &streamScript{steps: []streamStep{
		{reply: callTurn("call_search", "search_customers", map[string]any{"query": "王"})},
		{reply: finalTurn("没找到姓王的顾客。")},
	}}
	shop, now, _, token := chatShop(t, model)
	conversationID, _ := mustSend(t, shop, token, "姓王的顾客有哪些", nil)
	result := watchStream(t, shop, uuid.MustParse(conversationID))
	runOnce(t, shop, now, newRunner(shop, model).Run)
	w := result()
	var card map[string]any
	for _, event := range w.events {
		if text, ok := strings.CutPrefix(event, aiconversations.StreamCard+":"); ok {
			if card != nil {
				t.Fatalf("two card events: %v", w.events)
			}
			if err := json.Unmarshal([]byte(text), &card); err != nil {
				t.Fatal(err)
			}
		}
	}
	if !w.sawDone || card == nil {
		t.Fatalf("events = %v", w.events)
	}
	params, _ := card["params"].(map[string]any)
	if card["tool_call_id"] != "call_search" || card["kind"] != "customer_list" || card["op"] != "search_customers" || params["query"] != "王" || len(card) != 4 {
		t.Fatalf("card = %v", card)
	}
	detail := shop.Call(t, token, "get_ai_conversation", map[string]any{"id": conversationID}, 200).Body
	messages := detail["messages"].([]any)
	stored := messages[len(messages)-1].(map[string]any)["cards"].([]any)
	if len(stored) != 1 || stored[0].(map[string]any)["tool_call_id"] != "call_search" {
		t.Fatalf("stored cards = %v", stored)
	}
}

// SSE 上的 card 事件：event 名是 card，data 是 {"card": {…}, "run_id"}，和 choices 同一个外形，前端按此解析。
func TestConversationStreamSSEWrapsTheCard(t *testing.T) {
	model := &streamScript{steps: []streamStep{
		{reply: callTurn("call_search", "search_customers", map[string]any{"query": "王"})},
		{reply: finalTurn("没找到姓王的顾客。")},
	}}
	shop, now, _, token := chatShop(t, model)
	conversationID, _ := mustSend(t, shop, token, "姓王的顾客有哪些", nil)
	resp := openStream(t, streamServer(t, shop), token, conversationID)
	bodies := make(chan string, 1)
	go func() {
		body, _ := readAll(resp)
		bodies <- body
	}()
	runOnce(t, shop, now, newRunner(shop, model).Run)
	var body string
	select {
	case body = <-bodies:
	case <-time.After(10 * time.Second):
		t.Fatal("the stream did not end after done")
	}
	_, rest, ok := strings.Cut(body, "event: card\ndata: ")
	if !ok {
		t.Fatalf("body = %q, want a card event", body)
	}
	line, _, _ := strings.Cut(rest, "\n")
	var data struct {
		Card  map[string]any `json:"card"`
		RunID string         `json:"run_id"`
	}
	if err := json.Unmarshal([]byte(line), &data); err != nil {
		t.Fatal(err)
	}
	if data.RunID == "" || data.Card["tool_call_id"] != "call_search" || data.Card["op"] != "search_customers" {
		t.Fatalf("card event data = %s", line)
	}
}
