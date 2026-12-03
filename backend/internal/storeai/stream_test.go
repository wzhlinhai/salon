package storeai_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/aiconversations"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

// streamScript 是员工对话流式测试用的假模型：每一步先经 ctx 里的增量回调交出文字，再返回这一步的回复。
type streamScript struct {
	mu    sync.Mutex
	steps []streamStep
	calls int
	// 第一次调用时模型看到的工具名和系统提示。
	tools  []string
	system string
}

type streamStep struct {
	deltas []string
	reply  ai.Message
}

func (m *streamScript) Chat(ctx context.Context, messages []ai.Message, tools []ops.Tool) (ai.Message, error) {
	m.mu.Lock()
	if m.calls == 0 {
		for _, tool := range tools {
			m.tools = append(m.tools, tool.Name)
		}
		if len(messages) > 0 && messages[0].Role == ai.RoleSystem {
			m.system = messages[0].Content
		}
	}
	step := m.steps[min(m.calls, len(m.steps)-1)]
	m.calls++
	m.mu.Unlock()
	if onDelta := ai.DeltaFrom(ctx); onDelta != nil {
		for _, text := range step.deltas {
			onDelta(text)
		}
	}
	return step.reply, nil
}

// firstReadTool 是这位员工的对话里第一个读工具的名字和中文名。
func firstReadTool(shop *optest.Shop, token string) (name, label string) {
	tools := shop.Registry.ChatTools(shop.MustCaller(token))
	for _, tool := range tools {
		if !tool.Draft {
			return tool.Name, ai.ToolLabel(tools, tool.Name)
		}
	}
	return "", ""
}

// watched 是一个会话流订阅者收到的事件，和收到 done 的那一刻对话表里已有几条 AI 回答。
type watched struct {
	events          []string
	answersAtDone   int
	sawDone, closed bool
}

// watchStream 订阅会话流，在后台读事件，收到 done 时立刻查对话表里的 AI 回答条数；通道被关时记下 closed。
func watchStream(t *testing.T, shop *optest.Shop, conversationID uuid.UUID) (result func() watched) {
	t.Helper()
	events, cancel := aiconversations.SubscribeStream(conversationID)
	finished := make(chan watched, 1)
	go func() {
		var w watched
		for event := range events {
			w.events = append(w.events, event.Kind+":"+event.Text)
			if event.Kind != aiconversations.StreamDone {
				continue
			}
			w.sawDone = true
			err := db.InTenantReadOnly(context.Background(), shop.Pool, shop.Res.TenantID, func(q *dbgen.Queries) error {
				rows, err := q.ListAIConversationMessages(context.Background(), dbgen.ListAIConversationMessagesParams{StoreID: shop.Res.StoreID, ConversationID: conversationID})
				for _, row := range rows {
					if row.Role == ai.RoleAssistant {
						w.answersAtDone++
					}
				}
				return err
			})
			if err != nil {
				t.Errorf("read conversation at done: %v", err)
			}
			break
		}
		w.closed = !w.sawDone
		finished <- w
	}()
	t.Cleanup(cancel)
	return func() watched {
		select {
		case w := <-finished:
			return w
		case <-time.After(10 * time.Second):
			t.Fatal("stream subscriber never finished")
			return watched{}
		}
	}
}

// 一次运行里：文字增量、开始调工具、再来的文字依次送出，最后是 done；done 到的时候回答已经在对话表里。
func TestConversationStreamEventsInOrderAndDoneAfterSave(t *testing.T) {
	model := &streamScript{}
	shop, now, _, token := chatShop(t, model)
	name, label := firstReadTool(shop, token)
	model.steps = []streamStep{
		{deltas: []string{"我先", "查一下"}, reply: toolTurn(name, map[string]any{})},
		{deltas: []string{"查到了"}, reply: finalTurn("查到了")},
	}
	conversationID, _ := mustSend(t, shop, token, "查一下", nil)
	result := watchStream(t, shop, uuid.MustParse(conversationID))
	run := newRunner(shop, model).Run
	// 让存库慢一点：如果 done 在存库之前发出，订阅者查对话表时回答一定还没有。
	slowSave := func(ctx context.Context, in storeai.RunInput) (storeai.RunResult, error) {
		res, err := run(ctx, in)
		if commit := res.Commit; commit != nil {
			res.Commit = func(ctx context.Context, q *dbgen.Queries) error {
				time.Sleep(300 * time.Millisecond)
				return commit(ctx, q)
			}
		}
		return res, err
	}
	runOnce(t, shop, now, slowSave)

	w := result()
	want := []string{"delta:我先", "delta:查一下", "tool:" + label, "delta:查到了", "done:"}
	if !sameStrings(w.events, want) {
		t.Fatalf("events = %q, want %q", w.events, want)
	}
	if w.answersAtDone != 1 {
		t.Fatalf("answers in the conversation when done arrived = %d, want 1 (done must follow the save)", w.answersAtDone)
	}
	if got := messageSummary(getConversation(t, shop, token, conversationID)); !sameStrings(got, []string{"user:查一下", "assistant:查到了"}) {
		t.Fatalf("conversation = %v", got)
	}
}

// 工具事件只有中文名：参数里的内容不会出现在任何事件里。
func TestConversationStreamToolEventCarriesNoArguments(t *testing.T) {
	model := &streamScript{}
	shop, now, _, token := chatShop(t, model)
	name, label := firstReadTool(shop, token)
	const secret = "不该出现在流里的参数"
	model.steps = []streamStep{
		{reply: toolTurn(name, map[string]any{"q": secret})},
		{reply: finalTurn("好")},
	}
	conversationID, _ := mustSend(t, shop, token, "查一下", nil)
	result := watchStream(t, shop, uuid.MustParse(conversationID))
	runOnce(t, shop, now, newRunner(shop, model).Run)
	w := result()
	if !sameStrings(w.events, []string{"tool:" + label, "done:"}) {
		t.Fatalf("events = %q", w.events)
	}
	for _, event := range w.events {
		if strings.Contains(event, secret) || strings.Contains(event, name) && name != label {
			t.Fatalf("event %q leaks tool arguments", event)
		}
	}
}

// 运行失败也发 done（失败说明已存库），前端重新取会话就能看到。
func TestConversationStreamDoneAfterFailure(t *testing.T) {
	model := &scriptedModel{errAt: 1, err: fmt.Errorf("boom")}
	shop, now, _, token := chatShop(t, model)
	conversationID, _ := mustSend(t, shop, token, "你好", nil)
	result := watchStream(t, shop, uuid.MustParse(conversationID))
	runOnce(t, shop, now, newRunner(shop, model).Run)
	w := result()
	if !w.sawDone || !sameStrings(w.events, []string{"done:"}) {
		t.Fatalf("events = %q, want only done", w.events)
	}
	if got := messageSummary(getConversation(t, shop, token, conversationID)); len(got) != 2 || !strings.HasPrefix(got[1], "assistant!:") {
		t.Fatalf("conversation = %v, want the failure note", got)
	}
}

// 撤回提交之后发 done：流里还没存库的内容作废，前端重新取会话自然没有。
func TestRewindPublishesDoneToStreamSubscribers(t *testing.T) {
	shop, _, _, token := chatShop(t, &scriptedModel{})
	conversationID, messageID := mustSend(t, shop, token, "说错了", nil)
	events, cancel := aiconversations.SubscribeStream(uuid.MustParse(conversationID))
	defer cancel()
	shop.Call(t, token, "rewind_ai_conversation", map[string]any{"id": conversationID, "message_id": messageID}, 200)
	select {
	case event := <-events:
		if event.Kind != aiconversations.StreamDone {
			t.Fatalf("event = %+v, want done", event)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("rewind did not publish done")
	}
}

// 没人订阅、或订阅者一直不读（缓冲满了），运行照常完成、回答照常存库。
func TestConversationRunIsNotBlockedByStreamSubscribers(t *testing.T) {
	deltas := make([]string, 2000)
	for i := range deltas {
		deltas[i] = "字"
	}
	for _, subscribed := range []bool{false, true} {
		model := &streamScript{steps: []streamStep{{deltas: deltas, reply: finalTurn("答完了")}}}
		shop, now, _, token := chatShop(t, model)
		conversationID, _ := mustSend(t, shop, token, "你好", nil)
		var events <-chan aiconversations.StreamEvent
		if subscribed {
			var cancel func()
			events, cancel = aiconversations.SubscribeStream(uuid.MustParse(conversationID))
			defer cancel()
		}
		finished := make(chan struct{})
		go func() {
			defer close(finished)
			runOnce(t, shop, now, newRunner(shop, model).Run)
		}()
		select {
		case <-finished:
		case <-time.After(30 * time.Second):
			t.Fatalf("subscribed=%v: the run blocked on the stream", subscribed)
		}
		if got := messageSummary(getConversation(t, shop, token, conversationID)); !sameStrings(got, []string{"user:你好", "assistant:答完了"}) {
			t.Fatalf("subscribed=%v: conversation = %v", subscribed, got)
		}
		if subscribed {
			count := 0
			for range events {
				count++
			}
			if count == 0 || count > 2000 {
				t.Fatalf("slow subscriber got %d events, want its buffer then a closed channel", count)
			}
		}
	}
}

func streamServer(t *testing.T, shop *optest.Shop) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(shop.Handler)
	t.Cleanup(server.Close)
	return server
}

func openStream(t *testing.T, server *httptest.Server, token, conversationID string) *http.Response {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	t.Cleanup(cancel)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/api/ai/conversations/"+conversationID+"/stream", nil)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

// 只能订阅本人的会话：别人的会话和不存在的一样 404，没登录 401。
func TestConversationStreamOnlyForTheOwner(t *testing.T) {
	shop, _, _, token := chatShop(t, &scriptedModel{})
	_, otherToken := shop.Hire("小王", "003", "wang01", shop.Role("发型师"))
	conversationID, _ := mustSend(t, shop, token, "你好", nil)
	server := streamServer(t, shop)
	for name, tc := range map[string]struct {
		token, id string
		status    int
	}{
		"别人的会话":  {otherToken, conversationID, http.StatusNotFound},
		"不存在的会话": {token, uuid.NewString(), http.StatusNotFound},
		"编号不合法":  {token, "abc", http.StatusNotFound},
		"没登录":    {"", conversationID, http.StatusUnauthorized},
	} {
		resp := openStream(t, server, tc.token, tc.id)
		if resp.StatusCode != tc.status {
			t.Errorf("%s: status = %d, want %d", name, resp.StatusCode, tc.status)
		}
	}
}

// 连上时会话不在排队或运行中，直接发 done 并结束。
func TestConversationStreamNotPendingSendsDoneAtOnce(t *testing.T) {
	model := &streamScript{steps: []streamStep{{reply: finalTurn("好")}}}
	shop, now, _, token := chatShop(t, model)
	conversationID, _ := mustSend(t, shop, token, "你好", nil)
	runOnce(t, shop, now, newRunner(shop, model).Run)
	resp := openStream(t, streamServer(t, shop), token, conversationID)
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("status = %d, content-type = %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	body, err := readAll(resp)
	if err != nil {
		t.Fatal(err)
	}
	if body != "event: done\ndata: {}\n\n" {
		t.Fatalf("body = %q, want a single done event", body)
	}
}

func readAll(resp *http.Response) (string, error) {
	body, err := io.ReadAll(resp.Body)
	return string(body), err
}

// 排队中的会话连上后，运行产生的文字和 done 经 SSE 送到前端，done 之后流结束。
func TestConversationStreamOverHTTPCarriesDeltasThenDone(t *testing.T) {
	model := &streamScript{steps: []streamStep{{deltas: []string{"你", "好"}, reply: finalTurn("你好")}}}
	shop, now, _, token := chatShop(t, model)
	conversationID, _ := mustSend(t, shop, token, "在吗", nil)
	resp := openStream(t, streamServer(t, shop), token, conversationID)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	bodies := make(chan string, 1)
	go func() {
		body, _ := readAll(resp)
		bodies <- body
	}()
	// 订阅在处理器里建立之后再跑：响应头已经发出时订阅已在。
	runOnce(t, shop, now, newRunner(shop, model).Run)
	select {
	case body := <-bodies:
		want := "event: delta\ndata: {\"text\":\"你\"}\n\nevent: delta\ndata: {\"text\":\"好\"}\n\nevent: done\ndata: {}\n\n"
		if body != want {
			t.Fatalf("body = %q, want %q", body, want)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the stream did not end after done")
	}
}

func convPlanTurn(args string) ai.Message {
	return ai.Message{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{{ID: "plan-" + args, Name: "plan_update", Arguments: args}}}
}

const (
	planArgs1 = `{"items":[{"step":"查库存","status":"in_progress"},{"step":"写回复","status":"pending"}]}`
	planArgs2 = `{"items":[{"step":"查库存","status":"done"},{"step":"写回复","status":"in_progress"}]}`
)

// 员工对话也带 plan_update 工具和计划清单说明；plan_update 不再另发 tool 事件，每次成功后流里发整份清单，出错的那次不发。
func TestConversationRunOffersPlanUpdateAndStreamsPlans(t *testing.T) {
	model := &streamScript{}
	shop, now, _, token := chatShop(t, model)
	model.steps = []streamStep{
		{reply: convPlanTurn(planArgs1)},
		{reply: convPlanTurn(`{"items":[{"step":"","status":"done"}]}`)},
		{reply: convPlanTurn(planArgs2)},
		{deltas: []string{"好了"}, reply: finalTurn("好了")},
	}
	conversationID, _ := mustSend(t, shop, token, "分几步办", nil)
	result := watchStream(t, shop, uuid.MustParse(conversationID))
	runOnce(t, shop, now, newRunner(shop, model).Run)
	w := result()
	want := []string{
		`plan:{"items":[{"step":"查库存","status":"in_progress"},{"step":"写回复","status":"pending"}]}`,
		`plan:{"items":[{"step":"查库存","status":"done"},{"step":"写回复","status":"in_progress"}]}`,
		"delta:好了", "done:",
	}
	if !sameStrings(w.events, want) {
		t.Fatalf("events = %q, want %q", w.events, want)
	}
	if !slices.Contains(model.tools, "plan_update") {
		t.Fatalf("tools the model saw = %v, want plan_update among them", model.tools)
	}
	if !strings.Contains(model.system, "plan_update 列出步骤") {
		t.Fatalf("system prompt lacks the plan guide: %q", model.system)
	}
}

// 晚到的订阅者（前端等 send_ai_message 返回才订阅）先补上本轮已发的全部文字和最新清单，再接实时事件；done 之后补发的状态丢掉。
func TestConversationStreamLateSubscriberGetsTextAndPlanOverHTTP(t *testing.T) {
	model := &streamScript{steps: []streamStep{{reply: finalTurn("你好")}}}
	shop, now, _, token := chatShop(t, model)
	conversationID, _ := mustSend(t, shop, token, "在吗", nil)
	id := uuid.MustParse(conversationID)
	for _, event := range []aiconversations.StreamEvent{
		{Kind: aiconversations.StreamDelta, Text: "你"},
		{Kind: aiconversations.StreamDelta, Text: "好"},
		{Kind: aiconversations.StreamPlan, Text: `{"items":[{"step":"问候","status":"in_progress"}]}`},
	} {
		aiconversations.PublishStream(id, event)
	}
	resp := openStream(t, streamServer(t, shop), token, conversationID)
	bodies := make(chan string, 1)
	go func() {
		body, _ := readAll(resp)
		bodies <- body
	}()
	runOnce(t, shop, now, newRunner(shop, model).Run)
	select {
	case body := <-bodies:
		want := "event: delta\ndata: {\"text\":\"你好\"}\n\n" +
			"event: plan\ndata: {\"items\":[{\"step\":\"问候\",\"status\":\"in_progress\"}]}\n\n" +
			"event: done\ndata: {}\n\n"
		if body != want {
			t.Fatalf("body = %q, want %q", body, want)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the stream did not end after done")
	}
	// done 之后状态已丢：再订阅什么都补不到。
	events, cancel := aiconversations.SubscribeStream(id)
	defer cancel()
	select {
	case got := <-events:
		t.Fatalf("late subscriber after done got %+v", got)
	default:
	}
}
