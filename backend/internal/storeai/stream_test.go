package storeai_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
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
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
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
	// pause 是交出文字之后、返回回复之前停的时间，用来拉开首个回复和整次运行的间隔。
	pause time.Duration
	// err 不为空时交出文字后返回这个错误，不返回 reply。
	err error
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
	time.Sleep(step.pause)
	if step.err != nil {
		return ai.Message{}, step.err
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
	if want := []string{`done:{"outcome":"failed","reason":"AI 暂时不可用，请稍后再试"}`}; !w.sawDone || !sameStrings(w.events, want) {
		t.Fatalf("events = %q, want only a failed done", w.events)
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
	if body != "event: done\ndata: {\"outcome\":\"ok\",\"run_id\":\"\"}\n\n" {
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
		want := "event: delta\ndata: {\"run_id\":\"R\",\"text\":\"你\"}\n\nevent: delta\ndata: {\"run_id\":\"R\",\"text\":\"好\"}\n\nevent: done\ndata: {\"outcome\":\"ok\",\"run_id\":\"R\"}\n\n"
		if body = anyRunID(body); body != want {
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
		want := "event: delta\ndata: {\"run_id\":\"R\",\"text\":\"你好\"}\n\n" +
			"event: plan\ndata: {\"items\":[{\"step\":\"问候\",\"status\":\"in_progress\"}],\"run_id\":\"R\"}\n\n" +
			"event: done\ndata: {\"outcome\":\"ok\",\"run_id\":\"R\"}\n\n"
		if body = anyRunID(body); body != want {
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

// collectStream 订阅会话流，后台读到 done 为止，返回读到的全部原始事件。
func collectStream(t *testing.T, conversationID uuid.UUID) (result func() []aiconversations.StreamEvent) {
	t.Helper()
	events, cancel := aiconversations.SubscribeStream(conversationID)
	finished := make(chan []aiconversations.StreamEvent, 1)
	go func() {
		var got []aiconversations.StreamEvent
		for event := range events {
			got = append(got, event)
			if event.Kind == aiconversations.StreamDone {
				break
			}
		}
		finished <- got
	}()
	t.Cleanup(cancel)
	return func() []aiconversations.StreamEvent {
		select {
		case got := <-finished:
			return got
		case <-time.After(10 * time.Second):
			t.Fatal("stream subscriber never finished")
			return nil
		}
	}
}

// doneOf 取一轮事件的最后一条（必须是 done）和它的内容。
func doneOf(t *testing.T, events []aiconversations.StreamEvent) (aiconversations.StreamEvent, map[string]any) {
	t.Helper()
	if len(events) == 0 || events[len(events)-1].Kind != aiconversations.StreamDone {
		t.Fatalf("events = %+v, want the last one to be done", events)
	}
	done := events[len(events)-1]
	body := map[string]any{}
	if done.Text != "" {
		if err := json.Unmarshal([]byte(done.Text), &body); err != nil {
			t.Fatalf("done text %q: %v", done.Text, err)
		}
	}
	return done, body
}

// retryOnceModel 第一次调用交出半截文字后报 500（会被重试），之后正常回答。
type retryOnceModel struct {
	mu    sync.Mutex
	calls int
}

func (m *retryOnceModel) Chat(ctx context.Context, _ []ai.Message, _ []ops.Tool) (ai.Message, error) {
	m.mu.Lock()
	m.calls++
	first := m.calls == 1
	m.mu.Unlock()
	if onDelta := ai.DeltaFrom(ctx); onDelta != nil {
		onDelta("半截")
	}
	if first {
		return ai.Message{}, &ai.ModelError{Status: http.StatusInternalServerError}
	}
	return finalTurn("好了"), nil
}

// 同一轮的每个事件（delta、tool、reset、done）run_id 相同，同一会话的下一轮不同；reset 带本轮的 run_id。
func TestConversationStreamRunIDIsPerAsk(t *testing.T) {
	model := &streamScript{}
	shop, now, _, token := chatShop(t, model)
	name, _ := firstReadTool(shop, token)
	model.steps = []streamStep{
		{deltas: []string{"我先"}, reply: toolTurn(name, map[string]any{})},
		{deltas: []string{"查到了"}, reply: finalTurn("查到了")},
	}
	conversationID, _ := mustSend(t, shop, token, "查一下", nil)
	id := uuid.MustParse(conversationID)
	first := collectStream(t, id)
	runOnce(t, shop, now, newRunner(shop, model).Run)
	firstEvents := first()

	// 第二轮：模型先报 500 触发重试（reset），再回答。
	retry := &retryOnceModel{}
	shop.SetAIModel(retry)
	mustSend(t, shop, token, "再说一遍", map[string]any{"conversation_id": conversationID})
	second := collectStream(t, id)
	runner := newRunner(shop, retry)
	runner.Sleep = func(context.Context, time.Duration) error { return nil }
	runOnce(t, shop, now.Add(time.Minute), runner.Run)
	secondEvents := second()

	kinds := func(events []aiconversations.StreamEvent) []string {
		var out []string
		for _, e := range events {
			out = append(out, e.Kind)
		}
		return out
	}
	if want := []string{"delta", "tool", "delta", "done"}; !sameStrings(kinds(firstEvents), want) {
		t.Fatalf("first ask events = %v, want %v", kinds(firstEvents), want)
	}
	if want := []string{"delta", "reset", "delta", "done"}; !sameStrings(kinds(secondEvents), want) {
		t.Fatalf("second ask events = %v, want %v", kinds(secondEvents), want)
	}
	runID := func(events []aiconversations.StreamEvent) string {
		t.Helper()
		want := events[0].RunID
		if want == "" {
			t.Fatalf("events carry no run_id: %+v", events)
		}
		for _, e := range events {
			if e.RunID != want {
				t.Fatalf("event %+v has run_id %q, want %q on every event of the ask", e, e.RunID, want)
			}
		}
		return want
	}
	if runID(firstEvents) == runID(secondEvents) {
		t.Fatalf("two asks in one conversation share run_id %q", firstEvents[0].RunID)
	}
}

// done 的结果类型：普通回答 ok；这一轮起草了草稿是 drafts，编号和对话里存下的草稿一致。
func TestConversationStreamDoneOutcomeOKAndDrafts(t *testing.T) {
	model := &streamScript{steps: []streamStep{{reply: finalTurn("你好")}}}
	shop, now, _, token := chatShop(t, model)
	conversationID, _ := mustSend(t, shop, token, "在吗", nil)
	id := uuid.MustParse(conversationID)
	plain := collectStream(t, id)
	runOnce(t, shop, now, newRunner(shop, model).Run)
	_, body := doneOf(t, plain())
	if body["outcome"] != nil && body["outcome"] != "ok" || body["draft_ids"] != nil || body["reason"] != nil {
		t.Fatalf("plain reply done = %v, want outcome ok without draft_ids or reason", body)
	}

	drafting := &scriptedModel{turns: []ai.Message{
		toolTurn("tool_search", map[string]any{"names": []string{"create_customer"}}),
		toolTurn("create_customer", map[string]any{"name": "测试顾客甲", "summary": "新建顾客测试顾客甲"}),
		finalTurn("已起草，请确认"),
	}}
	shop.SetAIModel(drafting)
	mustSend(t, shop, token, "建个顾客", map[string]any{"conversation_id": conversationID})
	withDrafts := collectStream(t, id)
	runOnce(t, shop, now.Add(time.Minute), newRunner(shop, drafting).Run)
	done, body := doneOf(t, withDrafts())
	if body["outcome"] != "drafts" {
		t.Fatalf("done = %s, want outcome drafts", done.Text)
	}
	conversation := getConversation(t, shop, token, conversationID)
	messages := conversation["messages"].([]any)
	last := messages[len(messages)-1].(map[string]any)
	stored := last["drafts"].([]any)
	if len(stored) != 1 {
		t.Fatalf("stored drafts = %v, want 1", stored)
	}
	ids, _ := body["draft_ids"].([]any)
	if len(ids) != 1 || ids[0] != stored[0].(map[string]any)["id"] {
		t.Fatalf("done draft_ids = %v, want the stored draft %v", ids, stored[0].(map[string]any)["id"])
	}
}

// 每种失败都恰好发一条 done：outcome failed，reason 是存进对话的那句失败说明；5xx 和内部错误只给固定说明。
func TestConversationStreamDoneFailedCarriesStoredReason(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		want string
	}{
		"模型出错":  {fmt.Errorf("boom secret-host:9999"), "AI 暂时不可用，请稍后再试"},
		"运行超时":  {ai.ErrTimeout, "AI 对话超时，请稍后再试"},
		"用量上限":  {&ai.DailyLimitError{}, "今天的 AI 额度用完了，明天再试或请老板在设置里调高上限。"},
		"被取消":   {context.Canceled, "AI 暂时不可用，请稍后再试"},
		"超过期限":  {context.DeadlineExceeded, "AI 对话超时，请稍后再试"},
		"上下文超长": {ai.ErrContextTooLong, "这个对话的上下文太长，压缩后仍然超长，请新开一个对话再问"},
	} {
		t.Run(name, func(t *testing.T) {
			shop, now, _, token := chatShop(t, &scriptedModel{})
			conversationID, _ := mustSend(t, shop, token, "你好", nil)
			result := collectStream(t, uuid.MustParse(conversationID))
			failing := func(context.Context, storeai.RunInput) (storeai.RunResult, error) { return storeai.RunResult{}, tc.err }
			runOnce(t, shop, now, failing)
			events := result()
			if len(events) != 1 {
				t.Fatalf("events = %+v, want exactly one done", events)
			}
			done, body := doneOf(t, events)
			if body["outcome"] != "failed" || body["reason"] != tc.want || done.RunID == "" {
				t.Fatalf("done = %+v %v, want failed with reason %q and a run_id", done, body, tc.want)
			}
			stored := messageSummary(getConversation(t, shop, token, conversationID))
			if len(stored) != 2 || stored[1] != "assistant!:"+tc.want {
				t.Fatalf("conversation = %v, want the failure note %q", stored, tc.want)
			}
		})
	}
}

// 订阅时不在运行：done 照旧直接发，outcome ok，没有 run_id；SSE 的每个事件都带 run_id，done 带 outcome。
func TestConversationStreamSSEWireFormat(t *testing.T) {
	model := &streamScript{steps: []streamStep{{deltas: []string{"你好"}, reply: finalTurn("你好")}}}
	shop, now, _, token := chatShop(t, model)
	conversationID, _ := mustSend(t, shop, token, "在吗", nil)
	resp := openStream(t, streamServer(t, shop), token, conversationID)
	bodies := make(chan string, 1)
	go func() {
		body, _ := readAll(resp)
		bodies <- body
	}()
	runOnce(t, shop, now, newRunner(shop, model).Run)
	select {
	case body := <-bodies:
		runID := ""
		for _, line := range strings.Split(body, "\n") {
			if rest, ok := strings.CutPrefix(line, "data: "); ok {
				var data map[string]any
				if err := json.Unmarshal([]byte(rest), &data); err != nil {
					t.Fatal(err)
				}
				got, _ := data["run_id"].(string)
				if got == "" || runID != "" && got != runID {
					t.Fatalf("data %s: run_id %q, want one non-empty run_id on every event", rest, got)
				}
				runID = got
			}
		}
		if !strings.Contains(body, `"outcome":"ok"`) || runID == "" {
			t.Fatalf("body = %q, want a done with outcome ok", body)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the stream did not end after done")
	}
}

var runIDValue = regexp.MustCompile(`"run_id":"[^"]*"`)

// anyRunID 把 SSE 文本里的 run_id 取值统一成 R：这些用例只看事件和其余字段，run_id 由别的用例专门验。
func anyRunID(body string) string { return runIDValue.ReplaceAllString(body, `"run_id":"R"`) }

// 回答存不下时也发 done：outcome failed，reason 是存进对话的失败说明。
func TestConversationStreamDoneFailedWhenSaveFails(t *testing.T) {
	shop, now, _, token := chatShop(t, &scriptedModel{})
	conversationID, _ := mustSend(t, shop, token, "查一下", nil)
	result := collectStream(t, uuid.MustParse(conversationID))
	run := func(context.Context, storeai.RunInput) (storeai.RunResult, error) {
		return storeai.RunResult{Commit: func(context.Context, *dbgen.Queries) error { return fmt.Errorf("存不下") }}, nil
	}
	runOnce(t, shop, now, run)
	events := result()
	if len(events) != 1 {
		t.Fatalf("events = %+v, want exactly one done", events)
	}
	done, body := doneOf(t, events)
	if body["outcome"] != "failed" || body["reason"] != "AI 暂时不可用，请稍后再试" || done.RunID == "" {
		t.Fatalf("done = %+v %v", done, body)
	}
}

// 租约在运行中被别人拿走：这一轮的 done 是 ok（不是 failed），run_id 保留，别的 worker 会接手重跑。
func TestConversationStreamDoneOKWhenLeaseIsLost(t *testing.T) {
	shop, now, _, token := chatShop(t, &scriptedModel{})
	conversationID, _ := mustSend(t, shop, token, "你好", nil)
	result := collectStream(t, uuid.MustParse(conversationID))
	run := func(_ context.Context, in storeai.RunInput) (storeai.RunResult, error) {
		tx := dbtest.AppTx(t, shop.Pool, shop.Res.TenantID)
		dbtest.Exec(t, tx, "UPDATE ai_inboxes SET lease_token = gen_random_uuid() WHERE id = $1", in.Inbox.ID)
		dbtest.Commit(t, tx)
		return storeai.RunResult{}, nil
	}
	runOnce(t, shop, now, run)
	events := result()
	if len(events) != 1 {
		t.Fatalf("events = %+v, want exactly one done", events)
	}
	done, body := doneOf(t, events)
	if body["outcome"] != nil && body["outcome"] != "ok" || body["reason"] != nil || done.RunID == "" {
		t.Fatalf("done = %+v %v, want outcome ok with the run_id kept", done, body)
	}
}

// 运行失败、但 failGroup 续租时发现租约已丢（失败说明没存进库，别的 worker 会重跑）：done 是 ok，不是 failed。
func TestConversationStreamDoneOKWhenLeaseIsLostWhileFailing(t *testing.T) {
	shop, now, _, token := chatShop(t, &scriptedModel{})
	conversationID, _ := mustSend(t, shop, token, "你好", nil)
	result := collectStream(t, uuid.MustParse(conversationID))
	run := func(_ context.Context, in storeai.RunInput) (storeai.RunResult, error) {
		tx := dbtest.AppTx(t, shop.Pool, shop.Res.TenantID)
		dbtest.Exec(t, tx, "UPDATE ai_inboxes SET lease_token = gen_random_uuid() WHERE id = $1", in.Inbox.ID)
		dbtest.Commit(t, tx)
		return storeai.RunResult{}, fmt.Errorf("boom")
	}
	runOnce(t, shop, now, run)
	events := result()
	if len(events) != 1 {
		t.Fatalf("events = %+v, want exactly one done", events)
	}
	done, body := doneOf(t, events)
	if body["outcome"] != nil && body["outcome"] != "ok" || body["reason"] != nil || done.RunID == "" {
		t.Fatalf("done = %+v %v, want outcome ok with the run_id kept", done, body)
	}
}

// 模型先流出一段文字再返回解析失败、重试后正常：事件流里有一个 reset，前面那段不进最终回复。
func TestConversationStreamResetsOnAMalformedRetry(t *testing.T) {
	model := &streamScript{}
	shop, now, _, token := chatShop(t, model)
	model.steps = []streamStep{
		{deltas: []string{"半截的话"}, err: &ai.ModelError{Err: ai.ErrMalformedResponse}},
		{deltas: []string{"完整回答"}, reply: finalTurn("完整回答")},
	}
	conversationID, _ := mustSend(t, shop, token, "查一下", nil)
	result := watchStream(t, shop, uuid.MustParse(conversationID))
	runner := newRunner(shop, model)
	runner.Sleep = func(context.Context, time.Duration) error { return nil }
	runOnce(t, shop, now, runner.Run)

	w := result()
	want := []string{"delta:半截的话", "reset:", "delta:完整回答", "done:"}
	if !sameStrings(w.events, want) {
		t.Fatalf("events = %q, want %q", w.events, want)
	}
	if got := messageSummary(getConversation(t, shop, token, conversationID)); !sameStrings(got, []string{"user:查一下", "assistant:完整回答"}) {
		t.Fatalf("conversation = %v", got)
	}
}
