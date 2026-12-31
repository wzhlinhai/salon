package storeai_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ai/aitest"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
)

func stopChat(t *testing.T, shop *optest.Shop, token, conversationID string) bool {
	t.Helper()
	return shop.Call(t, token, "stop_ai_conversation", map[string]any{"id": conversationID}, 200).Body["stopped"].(bool)
}

func assertSummary(t *testing.T, shop *optest.Shop, token, conversationID string, want ...string) map[string]any {
	t.Helper()
	conversation := getConversation(t, shop, token, conversationID)
	if got := messageSummary(conversation); !sameStrings(got, want) || conversation["pending"] != false {
		t.Fatalf("conversation = %q pending %v, want %q", got, conversation["pending"], want)
	}
	return conversation
}

func TestStopInterruptsTheModelAndStoresStopped(t *testing.T) {
	var shop *optest.Shop
	var token, conversationID string
	var now time.Time
	model := aitest.NewModel(func(ctx context.Context, call int, _ []ai.Message, _ []ops.Tool) (ai.Message, error) {
		if call > 1 {
			return finalTurn("接着答"), nil
		}
		shop.SetNow(now.Add(time.Second))
		if !stopChat(t, shop, token, conversationID) {
			t.Error("a running conversation must report stopped")
		}
		select {
		case <-ctx.Done():
			return ai.Message{}, ctx.Err()
		case <-time.After(10 * time.Second):
			t.Error("the model call was not interrupted")
			return finalTurn("没停下来"), nil
		}
	})
	shop, now, _, token = chatShop(t, model)
	conversationID, _ = mustSend(t, shop, token, "查一下", nil)
	runner := newRunner(shop, model)
	runOnce(t, shop, now, runner.Run)
	assertSummary(t, shop, token, conversationID, "user:查一下", "assistant:已停止。")

	// 停止只管那一次：之后再发的话照常回答，已经没有在处理的话时停止不算数。
	if stopChat(t, shop, token, conversationID) {
		t.Fatal("nothing is running any more")
	}
	shop.SetNow(now.Add(time.Minute))
	mustSend(t, shop, token, "再查", map[string]any{"conversation_id": conversationID})
	runOnce(t, shop, now.Add(time.Minute), runner.Run)
	assertSummary(t, shop, token, conversationID, "user:查一下", "assistant:已停止。", "user:再查", "assistant:接着答")
	if asked := userAssistantLines(model.Request(2).Messages); !sameStrings(asked, []string{"user:查一下", "assistant:已停止。", "user:再查"}) {
		t.Fatalf("history after the stop = %q", asked)
	}
}

func TestStopBeforeTheRunNeverCallsTheModel(t *testing.T) {
	model := aitest.Const("不该出现")
	shop, now, _, token := chatShop(t, model)
	conversationID, _ := mustSend(t, shop, token, "查一下", nil)
	if !stopChat(t, shop, token, conversationID) {
		t.Fatal("a queued message must be stoppable")
	}
	runOnce(t, shop, now, newRunner(shop, model).Run)
	if model.Calls() != 0 {
		t.Fatalf("model calls = %d, want 0", model.Calls())
	}
	assertSummary(t, shop, token, conversationID, "user:查一下", "assistant:已停止。")
}

func TestStopCoversMessagesStillWaitingAndSaysSoOnce(t *testing.T) {
	var shop *optest.Shop
	var token, conversationID string
	var now time.Time
	model := aitest.Func(func(ctx context.Context, _ []ai.Message, _ []ops.Tool) (ai.Message, error) {
		shop.SetNow(now.Add(time.Second))
		mustSend(t, shop, token, "补一句", map[string]any{"conversation_id": conversationID})
		shop.SetNow(now.Add(2 * time.Second))
		stopChat(t, shop, token, conversationID)
		<-ctx.Done()
		return ai.Message{}, ctx.Err()
	})
	shop, now, _, token = chatShop(t, model)
	conversationID, _ = mustSend(t, shop, token, "查一下", nil)
	runner := newRunner(shop, model)
	runOnce(t, shop, now, runner.Run)
	runOnce(t, shop, now.Add(3*time.Second), runner.Run)
	assertSummary(t, shop, token, conversationID, "user:查一下", "user:补一句", "assistant:已停止。")
}

func TestStopRejectsAnotherEmployeesConversation(t *testing.T) {
	shop, _, _, token := chatShop(t, aitest.Const("好"))
	conversationID, _ := mustSend(t, shop, token, "查一下", nil)
	_, other := shop.Hire("小张", "003", "zhang01", shop.Role("发型师"))
	r := shop.Call(t, other, "stop_ai_conversation", map[string]any{"id": conversationID}, 404)
	if r.Detail() != ops.ErrNotFound.Error() {
		t.Fatalf("detail = %q", r.Detail())
	}
}

// 停止时写操作已经在执行：做完为止，结果留在「已停止」那条回答里，能看到也能撤回。
func TestStopKeepsWhatWasAlreadyDone(t *testing.T) {
	shop, queue, wang := rotationShop(t)
	_, token := shop.Hire("店长丁", "304", "manager-d", shop.Role("店长"))
	now := at("2026-11-27", 10, 0)
	turns := []ai.Message{
		toolTurn(ai.ToolSearchName, map[string]any{"names": []string{"rest_staff"}}),
		toolTurn("rest_staff", map[string]any{"queue_id": queue, "staff_id": wang, "minutes": 20}),
	}
	model := aitest.NewModel(func(_ context.Context, call int, _ []ai.Message, _ []ops.Tool) (ai.Message, error) {
		if call > len(turns) {
			t.Errorf("model called again after the stop")
			return finalTurn("不该出现"), nil
		}
		return turns[call-1], nil
	})
	shop.SetAIModel(model)
	conversationID, _ := mustSend(t, shop, token, "小王先休息二十分钟", nil)
	runner := newRunner(shop, model)
	runner.Classifier = func() ai.Model {
		return aitest.Func(func(ctx context.Context, _ []ai.Message, _ []ops.Tool) (ai.Message, error) {
			stopChat(t, shop, token, conversationID)
			time.Sleep(50 * time.Millisecond)
			if ctx.Err() != nil {
				t.Error("a write in progress must not be cancelled by the stop")
			}
			return finalTurn(`{"decision":"allow","quote":"小王先休息二十分钟"}`), nil
		})
	}
	runOnce(t, shop, now, runner.Run)
	if got := rotationStatus(t, shop, queue); got != "resting" {
		t.Fatalf("status = %s, want resting", got)
	}
	messages := getConversation(t, shop, token, conversationID)["messages"].([]any)
	answer := messages[len(messages)-1].(map[string]any)
	text := answer["content"].(string)
	if !strings.HasPrefix(text, "已停止。停止前已执行：") || !strings.Contains(text, "小王") || answer["failed"] != false {
		t.Fatalf("answer = %v", answer)
	}
	if actions := answer["actions"].([]any); len(actions) != 1 || actions[0].(map[string]any)["undoable"] != true {
		t.Fatalf("actions = %v", answer["actions"])
	}
}

func TestStaffWordsJoinTheRunningAnswer(t *testing.T) {
	var shop *optest.Shop
	var token, conversationID string
	var now time.Time
	model := aitest.NewModel(func(_ context.Context, call int, _ []ai.Message, _ []ops.Tool) (ai.Message, error) {
		if call == 1 {
			shop.SetNow(now.Add(time.Second))
			mustSend(t, shop, token, "只看本周的", map[string]any{"conversation_id": conversationID})
			return toolTurn("get_store", map[string]any{}), nil
		}
		return finalTurn("本周的在这里"), nil
	})
	shop, now, _, token = chatShop(t, model)
	conversationID, _ = mustSend(t, shop, token, "查营业额", nil)
	// 事件按真实时钟可取：补充的话晚一秒到。
	runOnceClock(t, shop, func() time.Time { return now.Add(time.Second) }, newRunner(shop, model).Run)
	if model.Calls() != 2 {
		t.Fatalf("model calls = %d, want 2 (one answer for both messages)", model.Calls())
	}
	last := model.Request(2).Messages
	if m := last[len(last)-1]; m.Role != ai.RoleUser || m.Content != "只看本周的" {
		t.Fatalf("last message of the second call = %+v", m)
	}
	assertSummary(t, shop, token, conversationID, "user:查营业额", "user:只看本周的", "assistant:本周的在这里")
}

func TestSteeredWordsAuthorizeADirectAction(t *testing.T) {
	shop, queue, wang := rotationShop(t)
	_, token := shop.Hire("店长戊", "305", "manager-e", shop.Role("店长"))
	now := at("2026-11-27", 10, 0)
	var conversationID string
	model := aitest.NewModel(func(_ context.Context, call int, _ []ai.Message, _ []ops.Tool) (ai.Message, error) {
		switch call {
		case 1:
			mustSend(t, shop, token, "小王先休息二十分钟", map[string]any{"conversation_id": conversationID})
			return toolTurn(ai.ToolSearchName, map[string]any{"names": []string{"rest_staff"}}), nil
		case 2:
			return toolTurn("rest_staff", map[string]any{"queue_id": queue, "staff_id": wang, "minutes": 20}), nil
		}
		return finalTurn("好了"), nil
	})
	shop.SetAIModel(model)
	conversationID, _ = mustSend(t, shop, token, "看看轮牌", nil)
	runner := newRunner(shop, model)
	runner.Classifier = func() ai.Model { return directClassifierModel("小王先休息二十分钟") }
	runOnce(t, shop, now, runner.Run)
	if got := rotationStatus(t, shop, queue); got != "resting" {
		t.Fatalf("status = %s, want resting", got)
	}
}

// 补充的话并进这次运行后，首句被撤回、回答作废：补充的那句不能没有下文。
func TestSteeredWordsAreNotLostWhenTheAnswerIsDiscarded(t *testing.T) {
	var shop *optest.Shop
	var token, conversationID, first string
	model := aitest.NewModel(func(_ context.Context, call int, _ []ai.Message, _ []ops.Tool) (ai.Message, error) {
		if call == 1 {
			mustSend(t, shop, token, "补一句", map[string]any{"conversation_id": conversationID})
			return toolTurn("get_store", map[string]any{}), nil
		}
		// 只删第一句（撤回接口会连后面的一起删，这里直接改库造出「首句没了、补充的还在」）。
		dbtest.ExecTenant(t, shop.Pool, shop.Res.TenantID, "DELETE FROM ai_conversation_messages WHERE id = $1", uuid.MustParse(first))
		return finalTurn("作废的回答"), nil
	})
	var now time.Time
	shop, now, _, token = chatShop(t, model)
	conversationID, first = mustSend(t, shop, token, "第一句", nil)
	runOnce(t, shop, now, newRunner(shop, model).Run)
	assertSummary(t, shop, token, conversationID, "user:补一句", "assistant!:AI 暂时不可用，请稍后再试")
}

// 首句在回答途中被撤回：这次回答注定作废，之后说的话不并进来，由下一次运行好好回答。
func TestWordsAfterAWithdrawnMessageGetTheirOwnAnswer(t *testing.T) {
	var shop *optest.Shop
	var token, conversationID, first string
	model := aitest.NewModel(func(_ context.Context, call int, _ []ai.Message, _ []ops.Tool) (ai.Message, error) {
		if call == 1 {
			mustSend(t, shop, token, "换一句", map[string]any{"conversation_id": conversationID})
			dbtest.ExecTenant(t, shop.Pool, shop.Res.TenantID, "DELETE FROM ai_conversation_messages WHERE id = $1", uuid.MustParse(first))
			return toolTurn("get_store", map[string]any{}), nil
		}
		return finalTurn("答完了"), nil
	})
	var now time.Time
	shop, now, _, token = chatShop(t, model)
	conversationID, first = mustSend(t, shop, token, "第一句", nil)
	runner := newRunner(shop, model)
	runOnce(t, shop, now, runner.Run)
	runOnce(t, shop, now, runner.Run)
	assertSummary(t, shop, token, conversationID, "user:换一句", "assistant:答完了")
}

func TestReplaceMessageIsOneSubmission(t *testing.T) {
	model := aitest.Const("好")
	shop, now, _, token := chatShop(t, model)
	conversationID, first := mustSend(t, shop, token, "第一句", nil)
	runner := newRunner(shop, model)
	replace := func(content, messageID string, want int) optest.Result {
		return shop.Call(t, token, "send_ai_message", map[string]any{"content": content, "conversation_id": conversationID, "replace_message_id": messageID}, want)
	}
	if r := replace("改了", first, 409); r.Detail() != "AI 正在处理，请先停止再修改" {
		t.Fatalf("detail = %q", r.Detail())
	}
	runOnce(t, shop, now, runner.Run)
	_, second := mustSend(t, shop, token, "第二句", map[string]any{"conversation_id": conversationID})
	runOnce(t, shop, now, runner.Run)

	// 改第二句：第一问一答留着，标题不变。
	r := replace("第二句改", second, 200)
	if r.Body["title"] != "第一句" || r.Body["conversation_id"] != conversationID {
		t.Fatalf("result = %v", r.Body)
	}
	runOnce(t, shop, now, runner.Run)
	conversation := assertSummary(t, shop, token, conversationID, "user:第一句", "assistant:好", "user:第二句改", "assistant:好")
	answerID := conversation["messages"].([]any)[1].(map[string]any)["id"].(string)
	if r := replace("改了", answerID, 409); r.Detail() != "只能修改自己说的话" {
		t.Fatalf("detail = %q", r.Detail())
	}

	// 改第一句：对话还是同一个，标题换成新内容。
	if r := replace("第一句改", first, 200); r.Body["title"] != "第一句改" {
		t.Fatalf("title = %v", r.Body["title"])
	}
	runOnce(t, shop, now, runner.Run)
	assertSummary(t, shop, token, conversationID, "user:第一句改", "assistant:好")

	if r := shop.Call(t, token, "send_ai_message", map[string]any{"content": "改", "replace_message_id": first}, 409); r.Detail() != "修改一句话时要指明它在哪个对话" {
		t.Fatalf("detail = %q", r.Detail())
	}
	_, other := shop.Hire("小张", "003", "zhang01", shop.Role("发型师"))
	shop.Call(t, other, "send_ai_message", map[string]any{"content": "改", "conversation_id": conversationID, "replace_message_id": first}, 404)
	assertSummary(t, shop, token, conversationID, "user:第一句改", "assistant:好")
}

// 改的那句原来是在修改一张草稿：改完仍然带着那张草稿，AI 才许改它。
func TestReplaceKeepsTheDraftBeingEdited(t *testing.T) {
	shop, now, _, _ := chatShop(t, aitest.Const("好"))
	draft := shop.Call(t, shop.Owner, "create_draft", map[string]any{
		"operation": "create_customer", "params": map[string]any{"name": "王姐"}, "summary": "新建顾客王姐", "utterance": "建个顾客",
	}, 200).Body
	conversationID, messageID := mustSend(t, shop, shop.Owner, "叫王大", map[string]any{
		"draft_id": draft["id"], "editing": "新建顾客王姐", "sent": "请修改草稿 甲（新建顾客王姐）：叫王大",
	})
	runOnce(t, shop, now, newRunner(shop, aitest.Const("好")).Run)
	model := &scriptedModel{turns: []ai.Message{
		toolTurn("update_draft_params", map[string]any{"id": draft["id"], "params": map[string]any{"name": "王大姐"}, "summary": "新建顾客王大姐"}),
		finalTurn("改好了"),
	}}
	mustSend(t, shop, shop.Owner, "叫王大姐", map[string]any{"conversation_id": conversationID, "replace_message_id": messageID})
	runOnce(t, shop, now, newRunner(shop, model).Run)
	if asked := userAssistantLines(model.messages[0]); !sameStrings(asked, []string{"user:请修改草稿 甲（新建顾客人物A）：叫王大姐"}) {
		t.Fatalf("asked = %q", asked)
	}
	if got := shop.Call(t, shop.Owner, "get_draft", map[string]any{"id": draft["id"]}, 200).Body; got["summary"] != "新建顾客王大姐" {
		t.Fatalf("draft = %v", got)
	}
	conversation := assertSummary(t, shop, shop.Owner, conversationID, "user:叫王大姐", "assistant:改好了")
	if conversation["messages"].([]any)[0].(map[string]any)["editing"] != "新建顾客王姐" {
		t.Fatalf("conversation = %v", conversation)
	}
}
