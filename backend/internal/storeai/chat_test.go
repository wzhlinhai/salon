package storeai_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/aiconversations"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/drafts"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/staff"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

type modelFunc func(ctx context.Context, messages []ai.Message, tools []ops.Tool) (ai.Message, error)

func (f modelFunc) Chat(ctx context.Context, messages []ai.Message, tools []ops.Tool) (ai.Message, error) {
	return f(ctx, messages, tools)
}

// chatShop 开一家店，固定营业时刻，雇一名员工；返回店、员工编号和员工凭证。
func chatShop(t *testing.T, model ai.Model) (*optest.Shop, time.Time, uuid.UUID, string) {
	t.Helper()
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	shop.SetNow(now)
	if model != nil {
		shop.SetAIModel(model)
	}
	staffID, token := shop.Hire("小李", "002", "li01", shop.Role("发型师"))
	return shop, now, staffID, token
}

func sendChat(t *testing.T, shop *optest.Shop, token, content string, extra map[string]any) optest.Result {
	t.Helper()
	body := map[string]any{"content": content}
	for key, value := range extra {
		body[key] = value
	}
	return shop.Call(t, token, "send_ai_message", body, 0)
}

func mustSend(t *testing.T, shop *optest.Shop, token, content string, extra map[string]any) (conversationID, messageID string) {
	t.Helper()
	r := sendChat(t, shop, token, content, extra)
	if r.Status != 200 {
		t.Fatalf("send_ai_message: %d %s", r.Status, r.Detail())
	}
	return r.Body["conversation_id"].(string), r.Body["message_id"].(string)
}

func getConversation(t *testing.T, shop *optest.Shop, token, id string) map[string]any {
	t.Helper()
	return shop.Call(t, token, "get_ai_conversation", map[string]any{"id": id}, 200).Body
}

// messageSummary 把会话消息摘成「角色:内容」，失败说明加 !。
func messageSummary(conversation map[string]any) []string {
	var out []string
	for _, item := range conversation["messages"].([]any) {
		m := item.(map[string]any)
		role := m["role"].(string)
		if m["failed"] == true {
			role += "!"
		}
		out = append(out, role+":"+m["content"].(string))
	}
	return out
}

func sameStrings(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

func countRows(t *testing.T, shop *optest.Shop, sql string, args ...any) int {
	t.Helper()
	tx := dbtest.AppTx(t, shop.Pool, shop.Res.TenantID)
	var n int
	if err := tx.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	dbtest.Rollback(t, tx)
	return n
}

func staffEvents(t *testing.T, shop *optest.Shop, staffID uuid.UUID) []dbgen.AiInboxEvent {
	t.Helper()
	return allEvents(t, shop, staffInbox(t, shop, staffID).ID)
}

func TestSendAIMessageWritesMessageAndEvent(t *testing.T) {
	shop, now, staffID, token := chatShop(t, &scriptedModel{})
	conversationID, messageID := mustSend(t, shop, token, "  今天营业额多少  ", map[string]any{"sent": "今天营业额多少（带编号）", "editing": "新建顾客"})
	events := staffEvents(t, shop, staffID)
	if len(events) != 1 {
		t.Fatalf("events = %+v", events)
	}
	event := events[0]
	if event.Kind != storeai.EventChatMessage || event.SourceKey != messageID || event.Status != "pending" ||
		event.SubjectKind == nil || *event.SubjectKind != storeai.SubjectAIConversation ||
		event.SubjectID == nil || event.SubjectID.String() != conversationID || !event.CreatedAt.Time.Equal(now) {
		t.Fatalf("event = %+v", event)
	}
	var payload map[string]any
	if err := json.Unmarshal(event.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload) != 1 || payload["message_id"] != messageID {
		t.Fatalf("payload = %v, want only message_id", payload)
	}
	conversation := getConversation(t, shop, token, conversationID)
	if !sameStrings(messageSummary(conversation), []string{"user:今天营业额多少"}) || conversation["pending"] != true {
		t.Fatalf("conversation = %v", conversation)
	}
	if storeEvents := allEvents(t, shop, storeInbox(t, shop).ID); len(storeEvents) != 0 {
		t.Fatalf("store inbox events = %+v", storeEvents)
	}
}

func TestSendAIMessageRejectsWithoutAIAndWritesNothing(t *testing.T) {
	shop, _, _, token := chatShop(t, nil)
	r := sendChat(t, shop, token, "你好", nil)
	if r.Status != 503 || !strings.Contains(r.Detail(), "AI 未启用") {
		t.Fatalf("got %d %s", r.Status, r.Detail())
	}
	for _, table := range []string{"ai_conversations", "ai_conversation_messages", "ai_inbox_events"} {
		if n := countRows(t, shop, "SELECT count(*) FROM "+table); n != 0 {
			t.Fatalf("%s has %d rows after a rejected send", table, n)
		}
	}
}

func TestSendAIMessageRejectsWhenAgentLoopOff(t *testing.T) {
	shop, _, _, token := chatShop(t, &scriptedModel{})
	shop.DisableAIAgent()
	r := sendChat(t, shop, token, "你好", nil)
	if r.Status != 503 || !strings.Contains(r.Detail(), "AI 未启用") {
		t.Fatalf("got %d %s", r.Status, r.Detail())
	}
	for _, table := range []string{"ai_conversations", "ai_conversation_messages", "ai_inbox_events"} {
		if n := countRows(t, shop, "SELECT count(*) FROM "+table); n != 0 {
			t.Fatalf("%s has %d rows after a rejected send", table, n)
		}
	}
}

func TestSendAIMessageValidatesContent(t *testing.T) {
	shop, _, _, token := chatShop(t, &scriptedModel{})
	for _, tc := range []struct {
		name    string
		content string
		extra   map[string]any
		detail  string
	}{
		{"empty", "   ", nil, "消息内容不能为空"},
		{"too long", strings.Repeat("长", 4001), nil, "单条消息最多 4000 字"},
		{"sent too long", "好", map[string]any{"sent": strings.Repeat("长", 4001)}, "单条消息最多 4000 字"},
	} {
		r := sendChat(t, shop, token, tc.content, tc.extra)
		if r.Status != 422 || !strings.Contains(r.Detail(), tc.detail) {
			t.Fatalf("%s: got %d %s", tc.name, r.Status, r.Detail())
		}
	}
	if n := countRows(t, shop, "SELECT count(*) FROM ai_conversation_messages"); n != 0 {
		t.Fatalf("messages = %d", n)
	}
}

func TestSendAIMessageRejectsCustomerAndForeignConversation(t *testing.T) {
	shop, _, _, token := chatShop(t, &scriptedModel{})
	customer := uuid.New()
	r := shop.HTTP(t, &ops.Caller{TenantID: shop.Res.TenantID, StoreID: shop.Res.StoreID, CustomerID: &customer}, "send_ai_message", map[string]any{"content": "你好"})
	if r.Status != 403 || !strings.Contains(r.Detail(), ops.ErrForbidden.Error()) {
		t.Fatalf("customer: got %d %s", r.Status, r.Detail())
	}
	if n := countRows(t, shop, "SELECT count(*) FROM ai_inbox_events"); n != 0 {
		t.Fatalf("events = %d", n)
	}
	// 没登录：401，什么都不写。
	if r := shop.HTTPWithToken(t, "", "send_ai_message", map[string]any{"content": "你好"}); r.Status != 401 {
		t.Fatalf("unauthenticated: got %d %s", r.Status, r.Detail())
	}
	if n := countRows(t, shop, "SELECT count(*) FROM ai_inbox_events"); n != 0 {
		t.Fatalf("events = %d", n)
	}
	// 别人的会话：404，不写事件。
	otherConversation, _ := mustSend(t, shop, shop.Owner, "老板的话", nil)
	before := countRows(t, shop, "SELECT count(*) FROM ai_inbox_events")
	r = sendChat(t, shop, token, "插话", map[string]any{"conversation_id": otherConversation})
	if r.Status != 404 {
		t.Fatalf("foreign conversation: got %d %s", r.Status, r.Detail())
	}
	if after := countRows(t, shop, "SELECT count(*) FROM ai_inbox_events"); after != before {
		t.Fatalf("events %d -> %d", before, after)
	}
}

func TestConsecutiveMessagesShareOneRun(t *testing.T) {
	model := &scriptedModel{turns: []ai.Message{finalTurn("一起回答")}}
	shop, now, staffID, token := chatShop(t, model)
	conversationID, _ := mustSend(t, shop, token, "第一句", nil)
	mustSend(t, shop, token, "第二句", map[string]any{"conversation_id": conversationID})
	runOnce(t, shop, now, newRunner(shop, model).Run)

	if model.calls != 1 {
		t.Fatalf("model calls = %d, want one run", model.calls)
	}
	last := model.messages[0]
	var asked []string
	for _, m := range last {
		if m.Role == ai.RoleUser {
			asked = append(asked, m.Content)
		}
	}
	if !sameStrings(asked, []string{"第一句", "第二句"}) {
		t.Fatalf("history sent to the model = %v", asked)
	}
	conversation := getConversation(t, shop, token, conversationID)
	if !sameStrings(messageSummary(conversation), []string{"user:第一句", "user:第二句", "assistant:一起回答"}) || conversation["pending"] != false {
		t.Fatalf("conversation = %v", conversation)
	}
	for _, event := range staffEvents(t, shop, staffID) {
		if event.Status != "done" {
			t.Fatalf("event = %+v", event)
		}
	}
	if n := countRows(t, shop, "SELECT count(*) FROM ai_sessions"); n != 0 {
		t.Fatalf("conversation runs must not create sessions, got %d", n)
	}
}

func TestRunUsesTheEmployeesOwnPermissions(t *testing.T) {
	var tools []string
	model := modelFunc(func(_ context.Context, _ []ai.Message, offered []ops.Tool) (ai.Message, error) {
		for _, tool := range offered {
			tools = append(tools, tool.Name)
		}
		return finalTurn("好"), nil
	})
	shop, now, _, token := chatShop(t, model)
	mustSend(t, shop, token, "查一下", nil)
	runOnce(t, shop, now, newRunner(shop, model).Run)
	want, deferred := ai.SplitChatTools(shop.Registry, shop.MustCaller(token), nil)
	if len(deferred) == 0 {
		t.Fatal("the default tool set must hold some draft tools back (tool-trim)")
	}
	if len(tools) != len(want)+4+1+1+1+1+1+len(ai.LoopTools) {
		t.Fatalf("tools offered = %d, want the employee's %d default chat tools plus 4 memory tools, plan_update, search_knowledge, escalate_to_store, load_skill, tool_search and the loop tools", len(tools), len(want))
	}
	owner, _ := ai.SplitChatTools(shop.Registry, shop.MustCaller(shop.Owner), nil)
	if len(owner) == len(want) {
		t.Fatal("test needs an owner with more tools than the stylist")
	}
}

func TestRewindDuringRunDiscardsAnswer(t *testing.T) {
	var shop *optest.Shop
	var token, conversationID, messageID string
	model := modelFunc(func(context.Context, []ai.Message, []ops.Tool) (ai.Message, error) {
		shop.Call(t, token, "rewind_ai_conversation", map[string]any{"id": conversationID, "message_id": messageID}, 200)
		return finalTurn("这句话会被丢弃"), nil
	})
	var now time.Time
	var staffID uuid.UUID
	shop, now, staffID, token = chatShop(t, model)
	conversationID, _ = mustSend(t, shop, token, "第一句", nil)
	_, messageID = mustSend(t, shop, token, "第二句", map[string]any{"conversation_id": conversationID})
	runOnce(t, shop, now, newRunner(shop, model).Run)

	conversation := getConversation(t, shop, token, conversationID)
	if !sameStrings(messageSummary(conversation), []string{"user:第一句"}) || conversation["pending"] != false {
		t.Fatalf("conversation = %v", conversation)
	}
	for _, event := range staffEvents(t, shop, staffID) {
		if event.Status != "done" {
			t.Fatalf("event = %+v", event)
		}
	}
}

func TestRewindEmptiesConversationDuringRun(t *testing.T) {
	var shop *optest.Shop
	var token, conversationID, messageID string
	model := modelFunc(func(context.Context, []ai.Message, []ops.Tool) (ai.Message, error) {
		shop.Call(t, token, "rewind_ai_conversation", map[string]any{"id": conversationID, "message_id": messageID}, 200)
		return finalTurn("丢弃"), nil
	})
	var now time.Time
	shop, now, _, token = chatShop(t, model)
	conversationID, messageID = mustSend(t, shop, token, "只有这句", nil)
	runOnce(t, shop, now, newRunner(shop, model).Run)
	if n := countRows(t, shop, "SELECT count(*) FROM ai_conversation_messages"); n != 0 {
		t.Fatalf("messages = %d", n)
	}
	if n := countRows(t, shop, "SELECT count(*) FROM ai_inbox_events WHERE status <> 'done'"); n != 0 {
		t.Fatalf("unfinished events = %d", n)
	}
}

func TestArchivedOrDeletedConversationIsNotRun(t *testing.T) {
	model := &scriptedModel{turns: []ai.Message{finalTurn("不该被问到")}}
	shop, now, staffID, token := chatShop(t, model)
	archived, _ := mustSend(t, shop, token, "会被归档", nil)
	deleted, deletedMessage := mustSend(t, shop, token, "会被删除", nil)
	shop.Call(t, token, "archive_ai_conversation", map[string]any{"id": archived}, 200)
	shop.Call(t, token, "rewind_ai_conversation", map[string]any{"id": deleted, "message_id": deletedMessage}, 200)
	runOnce(t, shop, now, newRunner(shop, model).Run)
	if model.calls != 0 {
		t.Fatalf("model was called %d times for an archived or deleted conversation", model.calls)
	}
	for _, event := range staffEvents(t, shop, staffID) {
		if event.Status != "done" {
			t.Fatalf("event = %+v", event)
		}
	}
	if got := messageSummary(getConversation(t, shop, token, archived)); !sameStrings(got, []string{"user:会被归档"}) {
		t.Fatalf("archived conversation = %v", got)
	}
}

func TestChatFailureStoresFailureMessageAtOnce(t *testing.T) {
	calls := 0
	model := modelFunc(func(context.Context, []ai.Message, []ops.Tool) (ai.Message, error) {
		calls++
		return ai.Message{}, errors.New("内部错误：顾客张三丰 13800001111")
	})
	shop, t0, staffID, token := chatShop(t, model)
	conversationID, _ := mustSend(t, shop, token, "查一下", nil)
	runner := newRunner(shop, model)
	runOnce(t, shop, t0, runner.Run)
	// 对话事件不走 1、2 分钟的退避重试：之后再怎么跑也不会重跑。
	runOnce(t, shop, t0.Add(2*time.Minute), runner.Run)
	runOnce(t, shop, t0.Add(5*time.Minute), runner.Run)

	if calls != 1 {
		t.Fatalf("model calls = %d, a failed chat event must not be retried", calls)
	}
	conversation := getConversation(t, shop, token, conversationID)
	if !sameStrings(messageSummary(conversation), []string{"user:查一下", "assistant!:AI 暂时不可用，请稍后再试"}) || conversation["pending"] != false {
		t.Fatalf("conversation = %v", conversation)
	}
	if events := staffEvents(t, shop, staffID); len(events) != 1 || events[0].Status != "failed" || events[0].Attempts != 1 {
		t.Fatalf("events = %+v", events)
	}
	for _, owner := range []uuid.UUID{shop.Res.OwnerID, staffID} {
		if rows := outboxRows(t, shop, owner); len(rows) != 0 {
			t.Fatalf("failed chat event notified %s: %+v", owner, rows)
		}
	}
	// 失败说明不进下一次的历史。
	history := captureHistory(t, shop, token, conversationID, t0.Add(time.Hour), "再来一次")
	if !sameStrings(history, []string{"user:查一下", "user:再来一次"}) {
		t.Fatalf("history after a failure = %v", history)
	}
}

func TestChatTimeoutFailsAtOnceWithOneMessage(t *testing.T) {
	calls := 0
	model := modelFunc(func(context.Context, []ai.Message, []ops.Tool) (ai.Message, error) {
		calls++
		return ai.Message{}, ai.ErrTimeout
	})
	shop, t0, staffID, token := chatShop(t, model)
	conversationID, _ := mustSend(t, shop, token, "查一下", nil)
	runner := newRunner(shop, model)
	for _, offset := range []time.Duration{0, 2 * time.Minute, 5 * time.Minute} {
		runOnce(t, shop, t0.Add(offset), runner.Run)
	}
	if calls != 1 {
		t.Fatalf("model calls = %d, a timed out chat event must not be retried", calls)
	}
	conversation := getConversation(t, shop, token, conversationID)
	if !sameStrings(messageSummary(conversation), []string{"user:查一下", "assistant!:AI 对话超时，请稍后再试"}) || conversation["pending"] != false {
		t.Fatalf("conversation = %v", conversation)
	}
	if events := staffEvents(t, shop, staffID); len(events) != 1 || events[0].Status != "failed" {
		t.Fatalf("events = %+v", events)
	}
}

// captureHistory 在会话里再发一句，跑一次，返回这次发给模型的 user 和 assistant 消息（带角色）。
func captureHistory(t *testing.T, shop *optest.Shop, token, conversationID string, now time.Time, content string) []string {
	t.Helper()
	var asked []string
	model := modelFunc(func(_ context.Context, messages []ai.Message, _ []ops.Tool) (ai.Message, error) {
		for _, m := range messages {
			if m.Role == ai.RoleUser || m.Role == ai.RoleAssistant {
				asked = append(asked, m.Role+":"+m.Content)
			}
		}
		return finalTurn("好"), nil
	})
	shop.SetNow(now)
	mustSend(t, shop, token, content, map[string]any{"conversation_id": conversationID})
	runOnce(t, shop, now, newRunner(shop, model).Run)
	return asked
}

func TestChatFailureWithoutModelFailsAtOnce(t *testing.T) {
	shop, t0, _, token := chatShop(t, &scriptedModel{})
	conversationID, _ := mustSend(t, shop, token, "查一下", nil)
	runner := newRunner(shop, nil)
	runner.Model = func() ai.Model { return nil }
	runOnce(t, shop, t0, runner.Run)
	conversation := getConversation(t, shop, token, conversationID)
	if !sameStrings(messageSummary(conversation), []string{"user:查一下", "assistant!:AI 未启用"}) || conversation["pending"] != false {
		t.Fatalf("conversation = %v", conversation)
	}
}

func TestChatFailureStoresOneNotePerConversation(t *testing.T) {
	model := modelFunc(func(context.Context, []ai.Message, []ops.Tool) (ai.Message, error) {
		return ai.Message{}, errors.New("boom")
	})
	shop, t0, _, token := chatShop(t, model)
	conversationID, _ := mustSend(t, shop, token, "查一下", map[string]any{})
	mustSend(t, shop, token, "再查一下", map[string]any{"conversation_id": conversationID})
	runOnce(t, shop, t0, newRunner(shop, model).Run)
	// 同一会话的两条话一起失败，只存一条失败说明。
	conversation := getConversation(t, shop, token, conversationID)
	if !sameStrings(messageSummary(conversation), []string{"user:查一下", "user:再查一下", "assistant!:AI 暂时不可用，请稍后再试"}) || conversation["pending"] != false {
		t.Fatalf("conversation = %v", conversation)
	}
}

func TestSlowInboxDoesNotHoldUpChat(t *testing.T) {
	model := &scriptedModel{turns: []ai.Message{finalTurn("我在")}}
	shop, now, _, token := chatShop(t, model)
	runner := newRunner(shop, model)
	started, release := make(chan struct{}, 1), make(chan struct{})
	run := func(ctx context.Context, in storeai.RunInput) (storeai.RunResult, error) {
		if in.Inbox.StaffID != nil {
			return runner.Run(ctx, in)
		}
		started <- struct{}{}
		select {
		case <-release:
		case <-ctx.Done():
		}
		return storeai.RunResult{Status: "active"}, nil
	}
	emitEvent(t, shop, storeInbox(t, shop), now, storeai.EventFollowUpDue, source("slow"),
		storeai.Subject{Kind: storeai.SubjectCouponRedemption, ID: uuid.New()}, "{}")

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		storeai.RunLoop(ctx, shop.Pool, func() time.Time { return now }, run, discardLogger())
	}()
	defer func() {
		close(release)
		cancel()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Error("RunLoop did not stop")
		}
	}()
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("the store inbox run never started")
	}
	conversationID, _ := mustSend(t, shop, token, "你在吗", nil)
	deadline := time.Now().Add(10 * time.Second)
	for {
		if got := messageSummary(getConversation(t, shop, token, conversationID)); len(got) == 2 {
			if got[1] != "assistant:我在" {
				t.Fatalf("answer = %v", got)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("chat was not answered while the store inbox run was blocked")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestPendingOnlyForOpenChatEvents(t *testing.T) {
	model := &scriptedModel{turns: []ai.Message{finalTurn("好")}}
	shop, now, _, token := chatShop(t, model)
	first, _ := mustSend(t, shop, token, "第一个会话", nil)
	second, _ := mustSend(t, shop, token, "第二个会话", nil)
	// 门店收件箱里的别的事件不算。
	emitEvent(t, shop, storeInbox(t, shop), now, storeai.EventFollowUpDue, source("pending"),
		storeai.Subject{Kind: storeai.SubjectCouponRedemption, ID: uuid.New()}, "{}")
	// 同一个会话对象上别的种类的事件也不算。
	third, _ := mustSend(t, shop, token, "第三个会话", nil)
	emitEvent(t, shop, storeInbox(t, shop), now, storeai.EventFollowUpDue, source("other-kind"),
		storeai.Subject{Kind: storeai.SubjectAIConversation, ID: uuid.MustParse(third)}, "{}")
	if _, err := shop.Pool.Exec(context.Background(), "UPDATE ai_inbox_events SET status='done' WHERE subject_id=$1 AND kind='chat_message'", third); err != nil {
		t.Fatal(err)
	}
	if got := getConversation(t, shop, token, third); got["pending"] != false {
		t.Fatalf("pending = %v with only another kind of event open", got["pending"])
	}
	for _, id := range []string{first, second} {
		if got := getConversation(t, shop, token, id); got["pending"] != true {
			t.Fatalf("pending = %v before the run", got["pending"])
		}
	}
	// 事件正在跑也算排队中。
	if _, err := shop.Pool.Exec(context.Background(), "UPDATE ai_inbox_events SET status='running' WHERE subject_id=$1", first); err != nil {
		t.Fatal(err)
	}
	if got := getConversation(t, shop, token, first); got["pending"] != true {
		t.Fatalf("pending = %v while running", got["pending"])
	}
	if _, err := shop.Pool.Exec(context.Background(), "UPDATE ai_inbox_events SET status='done' WHERE subject_id=$1", first); err != nil {
		t.Fatal(err)
	}
	if got := getConversation(t, shop, token, first); got["pending"] != false || getConversation(t, shop, token, second)["pending"] != true {
		t.Fatalf("pending after finishing only the first conversation: %v / %v", got["pending"], getConversation(t, shop, token, second)["pending"])
	}
}

// draftedConversation 让 owner 起一张草稿，并放进一个 owner 名下、里面有这张草稿的会话。
func draftedConversation(t *testing.T, shop *optest.Shop, drafter uuid.UUID, token string, at time.Time) (conversationID, draftID uuid.UUID, draft map[string]any) {
	t.Helper()
	draft = shop.Call(t, token, "create_draft", map[string]any{
		"operation": "create_customer", "params": map[string]any{"name": "王姐"}, "summary": "新建顾客王姐", "utterance": "建个顾客",
	}, 200).Body
	conversationID, draftID = conversationForDraft(t, shop, drafter, at, draft)
	return conversationID, draftID, draft
}

// conversationForDraft 放进一个 owner 名下、里面有这张草稿的会话。
func conversationForDraft(t *testing.T, shop *optest.Shop, drafter uuid.UUID, at time.Time, draft map[string]any) (conversationID, draftID uuid.UUID) {
	t.Helper()
	draftID = uuid.MustParse(draft["id"].(string))
	caller := ops.Caller{TenantID: shop.Res.TenantID, StoreID: shop.Res.StoreID, StaffID: drafter}
	err := db.InTenant(context.Background(), shop.Pool, shop.Res.TenantID, func(q *dbgen.Queries) error {
		conversation, err := aiconversations.OpenConversation(context.Background(), q, caller, at, nil, "建个顾客")
		if err != nil {
			return err
		}
		conversationID = conversation.ID
		if _, err := aiconversations.AddUserMessage(context.Background(), q, caller, conversation.ID, at, "建个顾客", nil, nil, nil); err != nil {
			return err
		}
		_, err = aiconversations.AddAssistantMessage(context.Background(), q, caller, conversation.ID, uuid.New(), at,
			ai.Answer{Reply: "已起草，请确认", Drafts: []ai.DraftView{{Draft: drafts.Draft{ID: draftID}}}})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return conversationID, draftID
}

// withoutResults 去掉草稿确认说明末尾的「。执行结果：…」：结果编号每次不同，这些断言只看前面的固定部分。
func withoutResults(lines []string) []string {
	out := make([]string, len(lines))
	for i, line := range lines {
		out[i], _, _ = strings.Cut(line, "。执行结果：")
	}
	return out
}

func resolvedEvents(t *testing.T, shop *optest.Shop, staffID uuid.UUID) []dbgen.AiInboxEvent {
	t.Helper()
	var out []dbgen.AiInboxEvent
	for _, event := range staffEvents(t, shop, staffID) {
		if event.Kind == storeai.EventDraftResolved {
			out = append(out, event)
		}
	}
	return out
}

func TestDraftConfirmedByAnotherStaffReachesDrafter(t *testing.T) {
	shop, now, _, _ := chatShop(t, &scriptedModel{})
	drafter, drafterToken := shop.Hire("店长小王", "003", "wang01", shop.Role("店长"))
	conversationID, draftID, draft := draftedConversation(t, shop, drafter, drafterToken, now)
	shop.Call(t, shop.Owner, "confirm_draft", map[string]any{"id": draft["id"], "version": draft["version"]}, 200)

	events := resolvedEvents(t, shop, drafter)
	if len(events) != 1 {
		t.Fatalf("events = %+v", events)
	}
	event := events[0]
	if event.SourceKey != "draft:"+draftID.String()+":confirmed" || event.SubjectKind == nil || *event.SubjectKind != storeai.SubjectAIConversation ||
		event.SubjectID == nil || *event.SubjectID != conversationID || event.Status != "pending" {
		t.Fatalf("event = %+v", event)
	}
	var payload map[string]any
	if err := json.Unmarshal(event.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if payload["draft_id"] != draftID.String() || payload["outcome"] != "confirmed" || payload["reason"] != "" {
		t.Fatalf("payload = %v", payload)
	}
	if got := resolvedEvents(t, shop, shop.Res.OwnerID); len(got) != 0 {
		t.Fatalf("the confirmer received the event: %+v", got)
	}
	if got := getConversation(t, shop, drafterToken, conversationID.String()); got["pending"] != true {
		t.Fatalf("pending = %v", got["pending"])
	}
}

func TestDraftRejectedCarriesTruncatedReason(t *testing.T) {
	shop, now, _, _ := chatShop(t, &scriptedModel{})
	drafter, drafterToken := shop.Hire("店长小王", "003", "wang01", shop.Role("店长"))
	_, draftID, draft := draftedConversation(t, shop, drafter, drafterToken, now)
	shop.Call(t, shop.Owner, "reject_draft", map[string]any{"id": draft["id"], "reason": strings.Repeat("拒", 300)}, 200)
	events := resolvedEvents(t, shop, drafter)
	if len(events) != 1 || events[0].SourceKey != "draft:"+draftID.String()+":rejected" {
		t.Fatalf("events = %+v", events)
	}
	var payload map[string]any
	if err := json.Unmarshal(events[0].Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if payload["outcome"] != "rejected" || payload["reason"] != strings.Repeat("拒", 100) {
		t.Fatalf("payload = %v", payload)
	}
}

func TestDraftResolvedReplayWritesOneEvent(t *testing.T) {
	shop, now, _, _ := chatShop(t, &scriptedModel{})
	drafter, drafterToken := shop.Hire("店长小王", "003", "wang01", shop.Role("店长"))
	_, draftID, draft := draftedConversation(t, shop, drafter, drafterToken, now)
	shop.Call(t, shop.Owner, "confirm_draft", map[string]any{"id": draft["id"], "version": draft["version"]}, 200)
	// 同一人重放确认返回当前草稿，不再执行；同一结果直接再送一次也只有一条。
	shop.Call(t, shop.Owner, "confirm_draft", map[string]any{"id": draft["id"], "version": draft["version"]}, 200)
	err := db.InTenant(context.Background(), shop.Pool, shop.Res.TenantID, func(q *dbgen.Queries) error {
		return storeai.DraftResolved(context.Background(), q, now.Add(time.Minute), shop.Res.StoreID, draftID, "confirmed", "")
	})
	if err != nil {
		t.Fatal(err)
	}
	if events := resolvedEvents(t, shop, drafter); len(events) != 1 {
		t.Fatalf("events = %+v", events)
	}
}

func TestDraftOutsideConversationWritesNothing(t *testing.T) {
	shop, _, _, _ := chatShop(t, &scriptedModel{})
	draft := shop.Call(t, shop.Owner, "create_draft", map[string]any{
		"operation": "create_customer", "params": map[string]any{"name": "王姐"}, "summary": "新建顾客王姐", "utterance": "建个顾客",
	}, 200).Body
	shop.Call(t, shop.Owner, "confirm_draft", map[string]any{"id": draft["id"], "version": draft["version"]}, 200)
	other := shop.Call(t, shop.Owner, "create_draft", map[string]any{
		"operation": "create_customer", "params": map[string]any{"name": "李姐"}, "summary": "新建顾客李姐", "utterance": "再建一个",
	}, 200).Body
	shop.Call(t, shop.Owner, "reject_draft", map[string]any{"id": other["id"], "reason": "不要了"}, 200)
	if n := countRows(t, shop, "SELECT count(*) FROM ai_inbox_events"); n != 0 {
		t.Fatalf("events = %d", n)
	}
	if n := countRows(t, shop, "SELECT count(*) FROM ai_inboxes"); n != 0 {
		t.Fatalf("inboxes = %d", n)
	}
}

func TestDraftResolvedRunStoresNoteAndAnswer(t *testing.T) {
	var asked []ai.Message
	model := modelFunc(func(_ context.Context, messages []ai.Message, _ []ops.Tool) (ai.Message, error) {
		asked = messages
		return finalTurn("顾客建好了，要给她开单吗？"), nil
	})
	shop, now, _, _ := chatShop(t, model)
	drafter, drafterToken := shop.Hire("店长小王", "003", "wang01", shop.Role("店长"))
	conversationID, _, draft := draftedConversation(t, shop, drafter, drafterToken, now)
	shop.Call(t, shop.Owner, "confirm_draft", map[string]any{"id": draft["id"], "version": draft["version"]}, 200)
	runOnce(t, shop, now, newRunner(shop, model).Run)

	conversation := getConversation(t, shop, drafterToken, conversationID.String())
	want := []string{"user:建个顾客", "assistant:已起草，请确认", "event:草稿「新建顾客王姐」已确认", "assistant:顾客建好了，要给她开单吗？"}
	if !sameStrings(withoutResults(messageSummary(conversation)), want) || conversation["pending"] != false {
		t.Fatalf("conversation = %v", conversation)
	}
	last := asked[len(asked)-1]
	// 模型看到的是代号：新建出来的顾客在这次请求里有编号，姓名换成「顾客A」（工单 #491）；会话里存的和人看到的仍是真名。
	if last.Role != ai.RoleUser || !strings.HasPrefix(last.Content, aiconversations.EventPrefix+"草稿「新建顾客顾客A」已确认。执行结果：create_customer 结果编号 ") {
		t.Fatalf("last history message = %+v", last)
	}
	if !strings.Contains(asked[0].Content, aiconversations.EventPrefix) {
		t.Fatal("the system prompt must explain the draft result marker")
	}
	if !strings.Contains(ai.PromptTemplate(), aiconversations.EventPrefix) {
		t.Fatal("ai.PromptTemplate must mention aiconversations.EventPrefix")
	}
}

func TestDraftResolvedEmptyAnswerStoresOnlyNote(t *testing.T) {
	model := &scriptedModel{turns: []ai.Message{finalTurn("   ")}}
	shop, now, _, _ := chatShop(t, model)
	drafter, drafterToken := shop.Hire("店长小王", "003", "wang01", shop.Role("店长"))
	conversationID, _, draft := draftedConversation(t, shop, drafter, drafterToken, now)
	shop.Call(t, shop.Owner, "reject_draft", map[string]any{"id": draft["id"], "reason": "名字不对"}, 200)
	runOnce(t, shop, now, newRunner(shop, model).Run)
	conversation := getConversation(t, shop, drafterToken, conversationID.String())
	want := []string{"user:建个顾客", "assistant:已起草，请确认", "event:草稿「新建顾客王姐」被拒绝，原因：名字不对"}
	if !sameStrings(messageSummary(conversation), want) || conversation["pending"] != false {
		t.Fatalf("conversation = %v", conversation)
	}
}

func TestComposeDraftResolvedNoteCarriesEveryStepResult(t *testing.T) {
	var asked []ai.Message
	model := modelFunc(func(_ context.Context, messages []ai.Message, _ []ops.Tool) (ai.Message, error) {
		asked = messages
		return finalTurn("两位顾客都建好了"), nil
	})
	shop, now, _, _ := chatShop(t, model)
	drafter, drafterToken := shop.Hire("店长小王", "003", "wang01", shop.Role("店长"))
	draft := shop.Call(t, drafterToken, "compose_draft", map[string]any{
		"steps": []any{
			map[string]any{"operation": "create_customer", "params": map[string]any{"name": "王姐"}},
			map[string]any{"operation": "create_customer", "params": map[string]any{"name": "李姐"}},
		},
		"summary": "建两位顾客", "utterance": "建两位顾客",
	}, 200).Body
	conversationID, _ := conversationForDraft(t, shop, drafter, now, draft)
	confirmed := shop.Call(t, shop.Owner, "confirm_draft", map[string]any{"id": draft["id"], "version": draft["version"]}, 200).Body
	var ids []string
	for _, step := range confirmed["steps"].([]any) {
		ids = append(ids, step.(map[string]any)["result"].(map[string]any)["customer"].(map[string]any)["id"].(string))
	}
	runOnce(t, shop, now, newRunner(shop, model).Run)
	want := aiconversations.EventPrefix + "草稿「建两位顾客」已确认。执行结果：第 1 步 create_customer 结果编号 " + ids[0] + "；第 2 步 create_customer 结果编号 " + ids[1]
	if got := asked[len(asked)-1].Content; got != want {
		t.Fatalf("note = %q, want %q", got, want)
	}
	if conversation := getConversation(t, shop, drafterToken, conversationID.String()); conversation["pending"] != false {
		t.Fatalf("conversation = %v", conversation)
	}
}

func TestSingleDraftResolvedNoteCarriesResultID(t *testing.T) {
	var asked []ai.Message
	model := modelFunc(func(_ context.Context, messages []ai.Message, _ []ops.Tool) (ai.Message, error) {
		asked = messages
		return finalTurn("好"), nil
	})
	shop, now, _, _ := chatShop(t, model)
	drafter, drafterToken := shop.Hire("店长小王", "003", "wang01", shop.Role("店长"))
	_, draftID, draft := draftedConversation(t, shop, drafter, drafterToken, now)
	shop.Call(t, shop.Owner, "confirm_draft", map[string]any{"id": draft["id"], "version": draft["version"]}, 200)
	runOnce(t, shop, now, newRunner(shop, model).Run)
	var customerID string
	tx := dbtest.AppTx(t, shop.Pool, shop.Res.TenantID)
	if err := tx.QueryRow(context.Background(), `SELECT id::text FROM customers WHERE name='王姐'`).Scan(&customerID); err != nil {
		t.Fatal(err)
	}
	dbtest.Rollback(t, tx)
	want := aiconversations.EventPrefix + "草稿「新建顾客顾客A」已确认。执行结果：create_customer 结果编号 " + customerID
	if got := asked[len(asked)-1].Content; got != want {
		t.Fatalf("note for %s = %q, want %q", draftID, got, want)
	}
}

func TestDraftResolvedAndChatMessageShareOneRun(t *testing.T) {
	model := &scriptedModel{turns: []ai.Message{finalTurn("合并后的回答")}}
	shop, now, _, _ := chatShop(t, model)
	drafter, drafterToken := shop.Hire("店长小王", "003", "wang01", shop.Role("店长"))
	conversationID, _, draft := draftedConversation(t, shop, drafter, drafterToken, now)
	mustSend(t, shop, drafterToken, "顺便查下余额", map[string]any{"conversation_id": conversationID.String()})
	shop.Call(t, shop.Owner, "confirm_draft", map[string]any{"id": draft["id"], "version": draft["version"]}, 200)
	runOnce(t, shop, now, newRunner(shop, model).Run)
	if model.calls != 1 {
		t.Fatalf("model calls = %d, want one merged run", model.calls)
	}
	conversation := getConversation(t, shop, drafterToken, conversationID.String())
	want := []string{"user:建个顾客", "assistant:已起草，请确认", "user:顺便查下余额", "event:草稿「新建顾客王姐」已确认", "assistant:合并后的回答"}
	if !sameStrings(withoutResults(messageSummary(conversation)), want) || conversation["pending"] != false {
		t.Fatalf("conversation = %v", conversation)
	}
}

func TestChatEventsStayInTheirOwnTenant(t *testing.T) {
	model := &scriptedModel{turns: []ai.Message{finalTurn("答A"), finalTurn("答B")}}
	shop, now, _, token := chatShop(t, model)
	conversationA, _ := mustSend(t, shop, token, "A 店的话", nil)

	res, err := staff.Bootstrap(context.Background(), shop.Pool, staff.BootstrapInput{
		TenantName: "第二家", StoreName: "第二家", OwnerName: "李老板", OwnerNumber: "001", OwnerAccount: "other", OwnerPassword: "other-password",
	})
	if err != nil {
		t.Fatal(err)
	}
	caller := ops.Caller{TenantID: res.TenantID, StoreID: res.StoreID, StaffID: res.OwnerID}
	var conversationB uuid.UUID
	err = db.InTenant(context.Background(), shop.Pool, res.TenantID, func(q *dbgen.Queries) error {
		c, err := aiconversations.OpenConversation(context.Background(), q, caller, now, nil, "B 店的话")
		if err != nil {
			return err
		}
		conversationB = c.ID
		message, err := aiconversations.AddUserMessage(context.Background(), q, caller, c.ID, now, "B 店的话", nil, nil, nil)
		if err != nil {
			return err
		}
		inbox, err := storeai.EnsureInbox(context.Background(), q, res.StoreID, &res.OwnerID)
		if err != nil {
			return err
		}
		_, err = storeai.Emit(context.Background(), q, now, storeai.EmitInput{
			TenantID: res.TenantID, StoreID: res.StoreID, InboxID: inbox.ID, Kind: storeai.EventChatMessage,
			SourceKey: message.ID.String(), Subject: storeai.Subject{Kind: storeai.SubjectAIConversation, ID: c.ID},
			Payload: []byte(`{"message_id":"` + message.ID.String() + `"}`),
		})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	runOnce(t, shop, now, newRunner(shop, model).Run)
	if model.calls != 2 {
		t.Fatalf("model calls = %d, want one run per tenant", model.calls)
	}
	if got := messageSummary(getConversation(t, shop, token, conversationA)); len(got) != 2 || !strings.HasPrefix(got[1], "assistant:答") {
		t.Fatalf("tenant A conversation = %v", got)
	}
	rows := countRows(t, shop, "SELECT count(*) FROM ai_conversation_messages WHERE conversation_id=$1", conversationB)
	if rows != 0 {
		t.Fatalf("tenant A can see %d of tenant B's messages", rows)
	}
	var answers int
	err = db.InTenant(context.Background(), shop.Pool, res.TenantID, func(q *dbgen.Queries) error {
		messages, err := q.ListAIConversationMessages(context.Background(), dbgen.ListAIConversationMessagesParams{StoreID: res.StoreID, ConversationID: conversationB})
		answers = len(messages)
		return err
	})
	if err != nil || answers != 2 {
		t.Fatalf("tenant B messages = %d (%v), want its own question and answer", answers, err)
	}
}

func TestFollowUpDuringRunSeesThePreviousAnswer(t *testing.T) {
	var shop *optest.Shop
	var token, conversationID string
	var now time.Time
	calls := 0
	var asked []string
	model := modelFunc(func(_ context.Context, messages []ai.Message, _ []ops.Tool) (ai.Message, error) {
		calls++
		if calls == 1 {
			// A 运行中员工又发了 B；A 的回答比 B 晚入库，序号更大。
			shop.SetNow(now.Add(time.Minute))
			mustSend(t, shop, token, "B", map[string]any{"conversation_id": conversationID})
			return finalTurn("答A"), nil
		}
		for _, m := range messages {
			if m.Role == ai.RoleUser || m.Role == ai.RoleAssistant {
				asked = append(asked, m.Role+":"+m.Content)
			}
		}
		return finalTurn("答B"), nil
	})
	shop, now, _, token = chatShop(t, model)
	conversationID, _ = mustSend(t, shop, token, "A", nil)
	runner := newRunner(shop, model)
	runOnce(t, shop, now, runner.Run)
	runOnce(t, shop, now.Add(time.Minute), runner.Run)

	if !sameStrings(asked, []string{"user:A", "assistant:答A", "user:B"}) {
		t.Fatalf("history of the second run = %v", asked)
	}
	conversation := getConversation(t, shop, token, conversationID)
	if !sameStrings(messageSummary(conversation), []string{"user:A", "user:B", "assistant:答A", "assistant:答B"}) || conversation["pending"] != false {
		t.Fatalf("conversation = %v", conversation)
	}
}

func TestDraftOnlyRunLeavesLaterMessagesToTheirOwnRun(t *testing.T) {
	var asked []string
	model := modelFunc(func(_ context.Context, messages []ai.Message, _ []ops.Tool) (ai.Message, error) {
		asked = nil
		for _, m := range messages {
			if m.Role == ai.RoleUser || m.Role == ai.RoleAssistant {
				asked = append(asked, m.Role+":"+m.Content)
			}
		}
		return finalTurn("好"), nil
	})
	shop, now, _, _ := chatShop(t, model)
	drafter, drafterToken := shop.Hire("店长小王", "003", "wang01", shop.Role("店长"))
	conversationID, _, draft := draftedConversation(t, shop, drafter, drafterToken, now)
	shop.Call(t, shop.Owner, "confirm_draft", map[string]any{"id": draft["id"], "version": draft["version"]}, 200)
	// 草稿结果之后才发的话有自己的事件，这次运行不看它。
	shop.SetNow(now.Add(time.Minute))
	mustSend(t, shop, drafterToken, "后来的话", map[string]any{"conversation_id": conversationID.String()})
	runner := newRunner(shop, model)
	runOnce(t, shop, now, runner.Run)
	want := []string{"user:建个顾客", "assistant:已起草，请确认", "user:" + aiconversations.EventPrefix + "草稿「新建顾客顾客A」已确认"}
	if !sameStrings(withoutResults(asked), want) {
		t.Fatalf("history of the draft-only run = %v", asked)
	}
	runOnce(t, shop, now.Add(time.Minute), runner.Run)
	if len(asked) != 5 || asked[4] != "user:后来的话" {
		t.Fatalf("history of the later run = %v", asked)
	}
}

func TestRewoundMessageKeepsTheDraftNote(t *testing.T) {
	var shop *optest.Shop
	var drafterToken, conversationID, messageID string
	model := modelFunc(func(context.Context, []ai.Message, []ops.Tool) (ai.Message, error) {
		shop.Call(t, drafterToken, "rewind_ai_conversation", map[string]any{"id": conversationID, "message_id": messageID}, 200)
		return finalTurn("这句话会被丢弃"), nil
	})
	var now time.Time
	shop, now, _, _ = chatShop(t, model)
	drafter, token := shop.Hire("店长小王", "003", "wang01", shop.Role("店长"))
	drafterToken = token
	id, _, draft := draftedConversation(t, shop, drafter, drafterToken, now)
	conversationID = id.String()
	_, messageID = mustSend(t, shop, drafterToken, "顺便查下余额", map[string]any{"conversation_id": conversationID})
	shop.Call(t, shop.Owner, "confirm_draft", map[string]any{"id": draft["id"], "version": draft["version"]}, 200)
	runOnce(t, shop, now, newRunner(shop, model).Run)

	// 撤回只丢回答，草稿已确认的说明照样存下。
	conversation := getConversation(t, shop, drafterToken, conversationID)
	want := []string{"user:建个顾客", "assistant:已起草，请确认", "event:草稿「新建顾客王姐」已确认"}
	if !sameStrings(withoutResults(messageSummary(conversation)), want) || conversation["pending"] != false {
		t.Fatalf("conversation = %v", conversation)
	}
}

func TestFailedRunStoresTheDraftNoteBeforeTheFailure(t *testing.T) {
	model := modelFunc(func(context.Context, []ai.Message, []ops.Tool) (ai.Message, error) {
		return ai.Message{}, errors.New("模型坏了")
	})
	shop, now, _, _ := chatShop(t, model)
	drafter, drafterToken := shop.Hire("店长小王", "003", "wang01", shop.Role("店长"))
	conversationID, _, draft := draftedConversation(t, shop, drafter, drafterToken, now)
	shop.Call(t, shop.Owner, "reject_draft", map[string]any{"id": draft["id"], "reason": "名字不对"}, 200)
	runOnce(t, shop, now, newRunner(shop, model).Run)

	conversation := getConversation(t, shop, drafterToken, conversationID.String())
	want := []string{"user:建个顾客", "assistant:已起草，请确认", "event:草稿「新建顾客王姐」被拒绝，原因：名字不对", "assistant!:AI 暂时不可用，请稍后再试"}
	if !sameStrings(messageSummary(conversation), want) || conversation["pending"] != false {
		t.Fatalf("conversation = %v", conversation)
	}
}

func TestFailedRunOnArchivedConversationStoresNoDraftNote(t *testing.T) {
	var shop *optest.Shop
	var drafterToken, conversationID string
	model := modelFunc(func(context.Context, []ai.Message, []ops.Tool) (ai.Message, error) {
		// 运行中会话被归档，随后运行失败：草稿说明不再存进对话。
		shop.Call(t, drafterToken, "archive_ai_conversation", map[string]any{"id": conversationID}, 200)
		return ai.Message{}, errors.New("模型坏了")
	})
	var now time.Time
	shop, now, _, _ = chatShop(t, model)
	drafter, token := shop.Hire("店长小王", "003", "wang01", shop.Role("店长"))
	drafterToken = token
	id, _, draft := draftedConversation(t, shop, drafter, drafterToken, now)
	conversationID = id.String()
	shop.Call(t, shop.Owner, "confirm_draft", map[string]any{"id": draft["id"], "version": draft["version"]}, 200)
	runOnce(t, shop, now, newRunner(shop, model).Run)
	for _, line := range messageSummary(getConversation(t, shop, drafterToken, conversationID)) {
		if strings.HasPrefix(line, "event:") {
			t.Fatalf("an archived conversation got a draft note: %s", line)
		}
	}
}

func TestSendEventDraftIDReachesAsk(t *testing.T) {
	shop, now, _, _ := chatShop(t, &scriptedModel{})
	draft := shop.Call(t, shop.Owner, "create_draft", map[string]any{
		"operation": "create_customer", "params": map[string]any{"name": "王姐"}, "summary": "新建顾客王姐", "utterance": "建个顾客",
	}, 200).Body
	model := &scriptedModel{turns: []ai.Message{
		toolTurn("update_draft_params", map[string]any{"id": draft["id"], "params": map[string]any{"name": "王大姐"}, "summary": "新建顾客王大姐"}),
		finalTurn("改好了"),
	}}
	shop.SetAIModel(model)
	conversationID, _ := mustSend(t, shop, shop.Owner, "把名字改成王大姐", map[string]any{"draft_id": draft["id"]})
	runOnce(t, shop, now, newRunner(shop, model).Run)

	// 带了 draft_id 才许改这张草稿；去掉透传，改草稿的工具调用会被拒绝，草稿原样不动。
	got := shop.Call(t, shop.Owner, "get_draft", map[string]any{"id": draft["id"]}, 200).Body
	if got["summary"] != "新建顾客王大姐" || len(got["events"].([]any)) != 2 {
		t.Fatalf("draft = %v", got)
	}
	if conversation := getConversation(t, shop, shop.Owner, conversationID); !sameStrings(messageSummary(conversation), []string{"user:把名字改成王大姐", "assistant:改好了"}) {
		t.Fatalf("conversation = %v", conversation)
	}
}

func TestChatSaveFailureIsNotRetried(t *testing.T) {
	shop, t0, staffID, token := chatShop(t, &scriptedModel{})
	conversationID, _ := mustSend(t, shop, token, "查一下", nil)
	runs := 0
	run := func(context.Context, storeai.RunInput) (storeai.RunResult, error) {
		runs++
		return storeai.RunResult{Commit: func(context.Context, *dbgen.Queries) error { return errors.New("存不下") }}, nil
	}
	for _, offset := range []time.Duration{0, 2 * time.Minute, 5 * time.Minute} {
		runOnce(t, shop, t0.Add(offset), run)
	}
	// 保存回答失败也不重跑：重跑会再起草一遍。
	if runs != 1 {
		t.Fatalf("runs = %d, a conversation whose save failed must not be retried", runs)
	}
	conversation := getConversation(t, shop, token, conversationID)
	if !sameStrings(messageSummary(conversation), []string{"user:查一下", "assistant!:AI 暂时不可用，请稍后再试"}) {
		t.Fatalf("conversation = %v", conversation)
	}
	if events := staffEvents(t, shop, staffID); len(events) != 1 || events[0].Status != "failed" {
		t.Fatalf("events = %+v", events)
	}
}

// 模型接口返回 500 或出错文字里带密钥、内部地址时，存进对话的失败说明只能是固定的中文说明。
func TestChatModelErrorDoesNotLeakKey(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":{"message":"boom","type":"server_error","param":null,"code":null}}`))
	}))
	defer server.Close()
	for _, tc := range []struct {
		name  string
		model ai.Model
	}{
		{"http 500", ai.NewOpenAIModel(ai.OpenAIConfig{BaseURL: server.URL, APIKey: "super-secret-key"})},
		{"error text", modelFunc(func(context.Context, []ai.Message, []ops.Tool) (ai.Message, error) {
			return ai.Message{}, errors.New("super-secret-key /internal-url")
		})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			shop, now, _, token := chatShop(t, tc.model)
			conversationID, _ := mustSend(t, shop, token, "查业绩", nil)
			runner := newRunner(shop, tc.model)
			runner.Sleep = func(context.Context, time.Duration) error { return nil }
			runOnce(t, shop, now, runner.Run)
			conversation := getConversation(t, shop, token, conversationID)
			if !sameStrings(messageSummary(conversation), []string{"user:查业绩", "assistant!:AI 暂时不可用，请稍后再试"}) {
				t.Fatalf("conversation = %v", conversation)
			}
			raw, err := json.Marshal(conversation)
			if err != nil {
				t.Fatal(err)
			}
			for _, secret := range []string{"super-secret-key", server.URL, "/internal-url"} {
				if strings.Contains(string(raw), secret) {
					t.Fatalf("conversation leaked %q: %s", secret, raw)
				}
			}
		})
	}
}

func TestChatContextTooLongFailsAtOnceWithOneMessage(t *testing.T) {
	calls := 0
	model := modelFunc(func(context.Context, []ai.Message, []ops.Tool) (ai.Message, error) {
		calls++
		return ai.Message{}, &ai.ModelError{Status: 400, ContextTooLong: true}
	})
	shop, t0, staffID, token := chatShop(t, model)
	conversationID, _ := mustSend(t, shop, token, "查一下", nil)
	runner := newRunner(shop, model)
	for _, offset := range []time.Duration{0, 2 * time.Minute, 5 * time.Minute} {
		runOnce(t, shop, t0.Add(offset), runner.Run)
	}
	conversation := getConversation(t, shop, token, conversationID)
	summary := messageSummary(conversation)
	if len(summary) != 2 || summary[0] != "user:查一下" || !strings.HasPrefix(summary[1], "assistant!:这个对话") || conversation["pending"] != false {
		t.Fatalf("calls = %d, conversation = %v", calls, conversation)
	}
	if events := staffEvents(t, shop, staffID); len(events) != 1 || events[0].Status != "failed" {
		t.Fatalf("events = %+v", events)
	}
}
