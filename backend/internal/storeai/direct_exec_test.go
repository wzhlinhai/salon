package storeai_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

// directClassifier 是放行并引用员工原话的分类器模型；calls 记下它被问了几次。
type directClassifier struct {
	quote string
	calls int
}

func (c *directClassifier) Chat(context.Context, []ai.Message, []ops.Tool) (ai.Message, error) {
	c.calls++
	return ai.Message{Role: ai.RoleAssistant, Content: `{"decision":"allow","quote":"` + c.quote + `"}`}, nil
}

// rotationShop 开一家有轮牌队列的店：小王在「剪发牌」里，已加入当天轮牌。
func rotationShop(t *testing.T) (shop *optest.Shop, queue, wang uuid.UUID) {
	t.Helper()
	shop = open(t)
	shop.SetNow(at("2026-11-27", 10, 0))
	wang, _ = shop.Hire("小王", "301", "wang", shop.Role("发型师"))
	queue = uuid.MustParse(shop.Call(t, shop.Owner, "create_rotation_queue", map[string]any{"name": "剪发牌"}, 200).Body["id"].(string))
	shop.Call(t, shop.Owner, "set_queue_members", map[string]any{"queue_id": queue, "staff_ids": []uuid.UUID{wang}}, 200)
	shop.Call(t, shop.Owner, "join_rotation", map[string]any{"queue_id": queue, "staff_id": wang}, 200)
	return shop, queue, wang
}

func rotationStatus(t *testing.T, shop *optest.Shop, queue uuid.UUID) string {
	t.Helper()
	view := shop.Call(t, shop.Owner, "get_rotation", map[string]any{"queue_id": queue, "date": "2026-11-27"}, 200).Body
	for _, entry := range view["entries"].([]any) {
		e := entry.(map[string]any)
		if e["staff"].(map[string]any)["name"] == "小王" {
			return e["status"].(string)
		}
	}
	t.Fatal("小王不在轮牌里")
	return ""
}

func TestStaffConversationExecutesDirectlyAndAttachesTheActionToTheAnswer(t *testing.T) {
	shop, queue, wang := rotationShop(t)
	_, token := shop.Hire("店长乙", "302", "manager-b", shop.Role("店长"))
	model := &scriptedModel{turns: []ai.Message{
		toolTurn(ai.ToolSearchName, map[string]any{"names": []string{"rest_staff"}}),
		toolTurn("rest_staff", map[string]any{"queue_id": queue, "staff_id": wang, "minutes": 20}),
		finalTurn("已让小王休息 20 分钟，当天营业日内可以撤回。"),
	}}
	classifier := &directClassifier{quote: "小王先休息二十分钟"}
	shop.SetAIModel(model)
	conversationID, _ := mustSend(t, shop, token, "小王先休息二十分钟", nil)
	runner := newRunner(shop, model)
	runner.Classifier = func() ai.Model { return classifier }
	runOnce(t, shop, at("2026-11-27", 10, 0), runner.Run)

	if classifier.calls != 1 {
		t.Fatalf("classifier calls = %d, want 1", classifier.calls)
	}
	if got := rotationStatus(t, shop, queue); got != "resting" {
		t.Fatalf("status = %s, want resting (executed directly)", got)
	}
	conversation := getConversation(t, shop, token, conversationID)
	messages := conversation["messages"].([]any)
	answer := messages[len(messages)-1].(map[string]any)
	actions := answer["actions"].([]any)
	if answer["role"] != "assistant" || len(actions) != 1 {
		t.Fatalf("answer = %v, want one action attached", answer)
	}
	action := actions[0].(map[string]any)
	if action["operation"] != "rest_staff" || action["undoable"] != true || action["undone"] != false || action["undo_deadline"] == "" {
		t.Fatalf("action = %v", action)
	}
	if n := countRows(t, shop, "SELECT count(*) FROM ai_direct_actions WHERE message_id IS NOT NULL"); n != 1 {
		t.Fatalf("attached actions = %d, want 1", n)
	}
	// 撤回走反向操作，回到等待状态。
	shop.Call(t, token, "undo_ai_action", map[string]any{"id": action["id"]}, 200)
	if got := rotationStatus(t, shop, queue); got != "waiting" {
		t.Fatalf("status after undo = %s, want waiting", got)
	}
}

func TestActionOfAFailedRunStillShowsAndCanBeUndone(t *testing.T) {
	shop, queue, wang := rotationShop(t)
	_, token := shop.Hire("店长丙", "303", "manager-c", shop.Role("店长"))
	// 办完之后模型再调用就报错：这一轮失败，记录没有挂上回答，但数据已经改了，对话里要能看到、能撤回。
	model := &scriptedModel{
		turns: []ai.Message{
			toolTurn(ai.ToolSearchName, map[string]any{"names": []string{"rest_staff"}}),
			toolTurn("rest_staff", map[string]any{"queue_id": queue, "staff_id": wang, "minutes": 20}),
		},
		errAlways: false, errAt: 3, err: errors.New("上游报错"),
	}
	classifier := &directClassifier{quote: "小王先休息二十分钟"}
	shop.SetAIModel(model)
	conversationID, _ := mustSend(t, shop, token, "小王先休息二十分钟", nil)
	runner := newRunner(shop, model)
	runner.Classifier = func() ai.Model { return classifier }
	runOnce(t, shop, at("2026-11-27", 10, 0), runner.Run)

	if got := rotationStatus(t, shop, queue); got != "resting" {
		t.Fatalf("status = %s, want resting (executed before the failure)", got)
	}
	if n := countRows(t, shop, "SELECT count(*) FROM ai_direct_actions WHERE message_id IS NULL"); n != 1 {
		t.Fatalf("orphan records = %d, want 1", n)
	}
	conversation := getConversation(t, shop, token, conversationID)
	messages := conversation["messages"].([]any)
	var shown []any
	for _, m := range messages {
		shown = append(shown, m.(map[string]any)["actions"].([]any)...)
	}
	if len(shown) != 1 {
		t.Fatalf("actions shown = %d, want 1 (messages %v)", len(shown), messages)
	}
	action := shown[0].(map[string]any)
	if action["operation"] != "rest_staff" || action["undoable"] != true {
		t.Fatalf("action = %v", action)
	}
	shop.Call(t, token, "undo_ai_action", map[string]any{"id": action["id"]}, 200)
	if got := rotationStatus(t, shop, queue); got != "waiting" {
		t.Fatalf("status after undo = %s, want waiting", got)
	}
}

func TestStoreRunOffersNoLowRiskOperationAndNeverExecutes(t *testing.T) {
	shop, queue, _ := rotationShop(t)
	now := at("2026-11-27", 10, 0)
	id := insertCouponRedemption(t, shop, now)
	emitCouponEventForTest(t, shop, now, storeai.EventFollowUpDue, "coupon_redeemed:"+id.String(), id, "{}")
	model := &scriptedModel{turns: []ai.Message{finalTurn("安静")}}
	runOnce(t, shop, now, newRunner(shop, model).Run)
	names := model.toolNames(0)
	for _, info := range shop.Registry.LowRiskOperations() {
		if contains(names, info.Name) {
			t.Fatalf("the store AI run offers %s: it may only draft", info.Name)
		}
	}
	if n := countRows(t, shop, "SELECT count(*) FROM ai_direct_actions"); n != 0 || rotationStatus(t, shop, queue) != "waiting" {
		t.Fatalf("a store run changed data directly (actions %d)", n)
	}
}

func TestEmployeeInboxRunOnlyDraftsEvenWhenTheStaffWordsLookLikeAnOrder(t *testing.T) {
	shop, queue, wang := rotationShop(t)
	now := at("2026-11-27", 10, 0)
	id := insertCouponRedemption(t, shop, now)
	staff, _ := shop.Hire("店长乙", "302", "manager-b", shop.Role("店长"))
	createRequest(t, shop, now, storeai.CreateRequestInput{StoreID: shop.Res.StoreID, ToStaffID: staff, Kind: "inform", Subject: storeai.Subject{Kind: storeai.SubjectCouponRedemption, ID: id}})
	model := &scriptedModel{turns: []ai.Message{
		toolTurn("rest_staff", map[string]any{"queue_id": queue, "staff_id": wang, "minutes": 20}),
		finalTurn("好"),
	}}
	classifier := &directClassifier{quote: "小王先休息二十分钟"}
	runner := newRunner(shop, model)
	runner.Classifier = func() ai.Model { return classifier }
	runOnce(t, shop, now, runner.Run)
	if classifier.calls != 0 {
		t.Fatalf("the direct-execution classifier ran %d times in an inbox run", classifier.calls)
	}
	if n := countRows(t, shop, "SELECT count(*) FROM ai_direct_actions"); n != 0 {
		t.Fatalf("direct actions = %d, want 0", n)
	}
	if got := rotationStatus(t, shop, queue); got != "waiting" {
		t.Fatalf("status = %s: an inbox run must not change data", got)
	}
}

func TestDirectExecutionStreamsAnActionEventAndListsItInDone(t *testing.T) {
	shop, queue, wang := rotationShop(t)
	_, token := shop.Hire("店长乙", "302", "manager-b", shop.Role("店长"))
	model := &scriptedModel{turns: []ai.Message{
		toolTurn(ai.ToolSearchName, map[string]any{"names": []string{"rest_staff"}}),
		toolTurn("rest_staff", map[string]any{"queue_id": queue, "staff_id": wang, "minutes": 20}),
		finalTurn("好了"),
	}}
	shop.SetAIModel(model)
	conversationID, _ := mustSend(t, shop, token, "小王先休息二十分钟", nil)
	resp := openStream(t, streamServer(t, shop), token, conversationID)
	bodies := make(chan string, 1)
	go func() {
		body, _ := readAll(resp)
		bodies <- body
	}()
	runner := newRunner(shop, model)
	runner.Classifier = func() ai.Model { return &directClassifier{quote: "小王先休息二十分钟"} }
	runOnce(t, shop, at("2026-11-27", 10, 0), runner.Run)
	select {
	case body := <-bodies:
		if !strings.Contains(body, "event: action\ndata: {\"action\":{\"id\":\"") || !strings.Contains(body, `"operation":"rest_staff"`) {
			t.Fatalf("stream has no action event: %q", body)
		}
		if !strings.Contains(body, `event: done`) || !strings.Contains(body, `"action_ids":["`) {
			t.Fatalf("done does not list the action ids: %q", body)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the stream did not end after done")
	}
}
