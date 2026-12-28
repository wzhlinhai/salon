package storeai_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ai/aitest"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/perm"
	"github.com/wzhlinhai/salon/backend/internal/aimemory"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

func TestStoreRunPromptStartsWithFixedInstructions(t *testing.T) {
	shop := open(t)
	prompts := make([]string, 0, 2)
	for _, day := range []string{"2026-11-27", "2026-12-03"} {
		now := at(day, 10, 0)
		id := insertCouponRedemption(t, shop, now)
		emitCouponEventForTest(t, shop, now, storeai.EventFollowUpDue, "coupon_redeemed:"+id.String(), id, "{}")
		model := &scriptedModel{turns: []ai.Message{finalTurn("安静")}}
		runOnce(t, shop, now, newRunner(shop, model).Run)
		prompts = append(prompts, model.systemPrompt())
	}
	storeai.AssertSharedPrefixForTest(t, storeai.StoreRunFixedPrompt, prompts[0], prompts[1], "2026-11-27", "2026-12-03")
}

func TestEmployeeRunPromptStartsWithFixedInstructions(t *testing.T) {
	shop := open(t)
	people := []struct{ name, number, account, role, day string }{
		{"王小明", "002", "wang01", "发型师", "2026-11-27"},
		{"李助理", "003", "li02", "助理", "2026-12-03"},
	}
	prompts := make([]string, 0, len(people))
	for _, p := range people {
		now := at(p.day, 10, 0)
		id := insertCouponRedemption(t, shop, now)
		staff, _ := shop.Hire(p.name, p.number, p.account, shop.Role(p.role))
		createRequest(t, shop, now, storeai.CreateRequestInput{StoreID: shop.Res.StoreID, ToStaffID: staff, Kind: "inform", Subject: storeai.Subject{Kind: storeai.SubjectCouponRedemption, ID: id}})
		// 第二天到了门店的定时检查，门店收件箱会和员工收件箱同一轮并发跑，所以给两轮回答、按开头取员工那份。
		model := &scriptedModel{turns: []ai.Message{finalTurn("安静"), finalTurn("安静")}}
		runOnce(t, shop, now, newRunner(shop, model).Run)
		prompts = append(prompts, model.systemPromptWith(storeai.EmployeeRunFixedPrompt))
		if !strings.Contains(prompts[len(prompts)-1], "员工："+p.name+"；角色："+p.role) {
			t.Fatalf("prompt lacks employee identity: %s", prompts[len(prompts)-1])
		}
	}
	storeai.AssertSharedPrefixForTest(t, storeai.EmployeeRunFixedPrompt, prompts[0], prompts[1],
		"王小明", "李助理", "发型师", "助理", "2026-11-27", "2026-12-03")
}

func TestRunToolOrderIsStable(t *testing.T) {
	shop := open(t)
	runTools := map[string]bool{"schedule_follow_up": true, "create_request": true, "hand_over": true, "cancel_request": true, "assign_revisit": true, "plan_update": true, "finish": true, "load_skill": true, "delegate": true, "read_tool_result": true, "compact": true,
		"memory_list": true, "memory_read": true, "memory_write": true, "memory_delete": true, aimemory.SearchKnowledgeName: true}
	var first []string
	for i, day := range []string{"2026-11-27", "2026-11-28"} {
		now := at(day, 10, 0)
		id := insertCouponRedemption(t, shop, now)
		emitCouponEventForTest(t, shop, now, storeai.EventFollowUpDue, "coupon_redeemed:"+id.String(), id, "{}")
		// 第二天 10:00 老板的日报定时器（第一天那轮建的，09:30 到期）也到了，前一天的券未入账让日报不为空、会调模型；
		// 它和门店收件箱并发跑、共用这个模型，谁先调不固定。所以多备一轮回答，并按门店运行的提示词挑出门店那次调用。
		model := &scriptedModel{turns: []ai.Message{finalTurn("安静"), finalTurn("安静")}}
		runOnce(t, shop, now, newRunner(shop, model).Run)
		names := model.toolNamesWithPrompt(storeai.StoreRunFixedPrompt)
		if len(names) == 0 {
			t.Fatalf("day %s: no store run model call", day)
		}
		if i == 0 {
			first = names
			// 趋势简报和名单起草的工具只在带趋势事件的运行里才有（#641）。
			for _, name := range names {
				if name == "save_trend_brief" || name == "add_trend_keywords" || name == "add_trend_accounts" {
					t.Fatalf("trend tool %s in an ordinary store run: %v", name, names)
				}
			}
			read := []string{}
			for _, name := range names {
				if !runTools[name] {
					read = append(read, name)
				}
			}
			if len(read) == 0 || !sort.StringsAreSorted(read) {
				t.Fatalf("read tools are not sorted by name: %v", read)
			}
			continue
		}
		if strings.Join(names, ",") != strings.Join(first, ",") {
			t.Fatalf("tool order changed between runs:\n%v\n%v", first, names)
		}
	}
}

type counterArgs struct {
	Key  string `json:"key"`
	Note string `json:"note,omitempty"`
}

// limitFixture 是撞上限测试的公共准备：一个门店运行事件、一个调用计数的只读工具、一位被通知的老板。
type limitFixture struct {
	shop    *optest.Shop
	now     time.Time
	id      uuid.UUID
	counter *atomic.Int32
}

func newLimitFixture(t *testing.T) *limitFixture {
	t.Helper()
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	counter := &atomic.Int32{}
	ops.Register(shop.Registry, ops.Operation[counterArgs, struct{}]{
		Name: "test_counter", Summary: "测试计数", Kind: ops.Read,
		Permission: perm.GroupBuyRedeem, AI: ops.AIDirect,
		Handle: func(context.Context, ops.Env, *counterArgs) (*struct{}, error) {
			counter.Add(1)
			return &struct{}{}, nil
		},
	})
	id := insertCouponRedemption(t, shop, now)
	// 跟进到点而券仍未关联：这样的事件按规则办不了，才会交给模型（coupon_redeemed 等由系统办，不调模型）。
	emitCouponEventForTest(t, shop, now, storeai.EventFollowUpDue, "follow_up_due:"+id.String(), id, "{}")
	return &limitFixture{shop: shop, now: now, id: id, counter: counter}
}

func countTurn(args string) ai.Message {
	return ai.Message{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{{ID: "c" + uuid.NewString(), Name: "test_counter", Arguments: args}}}
}

// failureRows 返回收件人名下的「AI 没办成」提醒。
func failureRows(t *testing.T, shop *optest.Shop, recipient uuid.UUID) []string {
	t.Helper()
	var bodies []string
	for _, row := range outboxRows(t, shop, recipient) {
		if row.SubjectKind == storeai.SubjectAIFailure {
			if row.Tier != "now" {
				t.Fatalf("failure reminder tier = %s", row.Tier)
			}
			bodies = append(bodies, row.Body)
		}
	}
	return bodies
}

// requireRunFailed 断言事件一次就置 failed（没有重试）、失败原因含 reason、老板收到一条含同样原因的提醒，会话消息已存。
func (f *limitFixture) requireRunFailed(t *testing.T, model *scriptedModel, wantCalls int, reason string) {
	t.Helper()
	inbox := storeInbox(t, f.shop)
	events := allEvents(t, f.shop, inbox.ID)
	if len(events) != 1 || events[0].Status != "failed" || events[0].Attempts != 1 {
		t.Fatalf("events = %+v", events)
	}
	if events[0].LastError == nil || !strings.Contains(*events[0].LastError, reason) {
		t.Fatalf("last_error = %v, want %q", events[0].LastError, reason)
	}
	bodies := failureRows(t, f.shop, f.shop.Res.OwnerID)
	if len(bodies) != 1 || !strings.Contains(bodies[0], "撞上运行上限："+reason) || !strings.Contains(bodies[0], "跟进到点") {
		t.Fatalf("owner reminders = %v", bodies)
	}
	sessions := allSessions(t, f.shop, inbox.ID)
	if len(sessions) != 1 || string(sessions[0].Messages) == "[]" {
		t.Fatalf("sessions = %+v", sessions)
	}
	// 失败的事件不再重试：之后的几轮都不会再调模型。
	runOnce(t, f.shop, f.now.Add(10*time.Minute), newRunner(f.shop, model).Run)
	runOnce(t, f.shop, f.now.Add(time.Hour), newRunner(f.shop, model).Run)
	if model.calls != wantCalls {
		t.Fatalf("model calls = %d, want %d (event was retried)", model.calls, wantCalls)
	}
}

func TestRunConsecutiveSameCallStops(t *testing.T) {
	f := newLimitFixture(t)
	// 会改数据的工具：参数键的顺序和空白不同，规范化后相同。
	first := f.followUpCall("c1", 30)
	second := ai.ToolCall{ID: "c2", Name: "schedule_follow_up", Arguments: ` {"minutes": 1030, "subject_id": "` + f.id.String() + `", "subject_kind": "` + storeai.SubjectCouponRedemption + `"} `}
	model := &scriptedModel{turns: []ai.Message{multiTurn(first), multiTurn(second), finalTurn("不应到这里")}}
	runOnce(t, f.shop, f.now, newRunner(f.shop, model).Run)
	f.requireRunFailed(t, model, 2, "重复调用 schedule_follow_up")
	saved := sessionMessages(t, allSessions(t, f.shop, storeInbox(t, f.shop).ID)[0].Messages)
	results := toolResultsByCall(saved)
	if strings.Contains(results["c1"], "重复调用") || results["c2"] != "已停止：重复调用 schedule_follow_up" {
		t.Fatalf("tool results = %v, want the first call to run and the second to be stopped", results)
	}
	if last := saved[len(saved)-1]; last.Role != ai.RoleTool || !strings.Contains(last.Content, "重复调用") {
		t.Fatalf("saved history ends with %+v, want the stop notice as the last tool result", last)
	}
}

func TestRunSeparatedSameCallIsAllowed(t *testing.T) {
	f := newLimitFixture(t)
	// 会改数据的工具：中间隔了别的调用，同一调用再来一次不算重复。
	model := &scriptedModel{turns: []ai.Message{
		multiTurn(f.followUpCall("c1", 30)), multiTurn(f.followUpCall("c2", 31)), multiTurn(f.followUpCall("c3", 30)), finalTurn("办完"),
	}}
	runOnce(t, f.shop, f.now, newRunner(f.shop, model).Run)
	events := allEvents(t, f.shop, storeInbox(t, f.shop).ID)
	if len(events) != 1 || events[0].Status != "done" || model.calls != 4 {
		t.Fatalf("events = %+v, model calls = %d", events, model.calls)
	}
}

// followUpCall 是对这个事件对象的一次 schedule_follow_up 调用（会改数据的工具，同一调用连续重复仍然中止）；minutes 不同就是不同的调用。
// 跟进时刻定在十几个小时以后，不会在测试的几轮运行里到期而再触发一次运行。
func (f *limitFixture) followUpCall(id string, minutes int) ai.ToolCall {
	args, _ := json.Marshal(map[string]any{"subject_kind": storeai.SubjectCouponRedemption, "subject_id": f.id, "minutes": 1000 + minutes})
	return ai.ToolCall{ID: id, Name: "schedule_follow_up", Arguments: string(args)}
}

func multiTurn(calls ...ai.ToolCall) ai.Message {
	return ai.Message{Role: ai.RoleAssistant, ToolCalls: calls}
}

func counterCall(id, key string) ai.ToolCall {
	return ai.ToolCall{ID: id, Name: "test_counter", Arguments: `{"key":"` + key + `"}`}
}

// requireEveryToolCallAnswered 断言消息里每个 assistant 的 tool_call 都有对应的 tool 消息。
func requireEveryToolCallAnswered(t *testing.T, messages []ai.Message) {
	t.Helper()
	answered := map[string]bool{}
	for _, message := range messages {
		if message.Role == ai.RoleTool {
			answered[message.ToolCallID] = true
		}
	}
	calls := 0
	for _, message := range messages {
		for _, call := range message.ToolCalls {
			calls++
			if !answered[call.ID] {
				t.Fatalf("tool call %s has no tool message in %+v", call.ID, messages)
			}
		}
	}
	if calls == 0 {
		t.Fatalf("no tool calls in %+v", messages)
	}
}

func TestRunRepeatInsideOneResponseAnswersEveryCall(t *testing.T) {
	f := newLimitFixture(t)
	model := &scriptedModel{turns: []ai.Message{
		multiTurn(f.followUpCall("c1", 30), f.followUpCall("c2", 45), f.followUpCall("c3", 45), f.followUpCall("c4", 60)),
		finalTurn("不应到这里"),
	}}
	runOnce(t, f.shop, f.now, newRunner(f.shop, model).Run)
	f.requireRunFailed(t, model, 1, "重复调用 schedule_follow_up")
	saved := sessionMessages(t, allSessions(t, f.shop, storeInbox(t, f.shop).ID)[0].Messages)
	requireEveryToolCallAnswered(t, saved)
	stopped := "已停止：重复调用 schedule_follow_up"
	results := toolResultsByCall(saved)
	if results["c1"] == stopped || results["c2"] == stopped || results["c3"] != stopped || results["c4"] != stopped {
		t.Fatalf("tool results = %v, want only the repeat and the call after it stopped", results)
	}
}

func TestRunUnknownToolNameIsNotEchoedInFailure(t *testing.T) {
	f := newLimitFixture(t)
	evil := ai.ToolCall{ID: "c1", Name: "evil_张三丰13800001111", Arguments: `{}`}
	again := evil
	again.ID = "c2"
	model := &scriptedModel{turns: []ai.Message{multiTurn(evil), multiTurn(again), finalTurn("不应到这里")}}
	runOnce(t, f.shop, f.now, newRunner(f.shop, model).Run)
	events := allEvents(t, f.shop, storeInbox(t, f.shop).ID)
	if len(events) != 1 || events[0].Status != "failed" || events[0].LastError == nil {
		t.Fatalf("events = %+v", events)
	}
	if want := "撞上运行上限：重复调用 未知工具"; *events[0].LastError != want {
		t.Fatalf("last_error = %q, want %q", *events[0].LastError, want)
	}
	bodies := failureRows(t, f.shop, f.shop.Res.OwnerID)
	if len(bodies) != 1 || !strings.Contains(bodies[0], "重复调用 未知工具") || strings.Contains(bodies[0], "张三丰") {
		t.Fatalf("reminders = %v", bodies)
	}
	saved := sessionMessages(t, allSessions(t, f.shop, storeInbox(t, f.shop).ID)[0].Messages)
	last := saved[len(saved)-1]
	if last.Role != ai.RoleTool || strings.Contains(last.Content, "张三丰") {
		t.Fatalf("stop notice = %+v", last)
	}
}

// 被中止后同一会话再来一个事件：模型收到的历史里每个 tool_call 都有 tool 消息。
func TestRunResumesSessionAfterLimitWithCompleteHistory(t *testing.T) {
	cases := map[string]func(f *limitFixture) []ai.Message{
		"repeat": func(f *limitFixture) []ai.Message {
			return []ai.Message{multiTurn(f.followUpCall("c1", 30), f.followUpCall("c2", 30), f.followUpCall("c3", 45))}
		},
	}
	for name, turns := range cases {
		t.Run(name, func(t *testing.T) {
			f := newLimitFixture(t)
			first := &scriptedModel{turns: turns(f)}
			runOnce(t, f.shop, f.now, newRunner(f.shop, first).Run)
			later := f.now.Add(time.Hour)
			emitCouponEventForTest(t, f.shop, later, storeai.EventFollowUpDue, "coupon_unlinked:"+f.id.String(), f.id, "{}")
			second := &scriptedModel{turns: []ai.Message{finalTurn("接上了")}}
			runOnce(t, f.shop, later, newRunner(f.shop, second).Run)
			if second.calls != 1 {
				t.Fatalf("second run model calls = %d", second.calls)
			}
			requireEveryToolCallAnswered(t, second.messages[0])
		})
	}
}

// logBuffer 是并发安全的日志缓冲，用来断言原错误只进日志。
type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *logBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// 轮数上限以内的长任务照常办完。
func TestRunWithinRoundLimitCompletes(t *testing.T) {
	f := newLimitFixture(t)
	turns := []ai.Message{}
	for i := range 20 {
		turns = append(turns, countTurn(fmt.Sprintf(`{"key":"k%d"}`, i)))
	}
	turns = append(turns, finalTurn("办完"))
	model := &scriptedModel{turns: turns}
	runOnce(t, f.shop, f.now, newRunner(f.shop, model).Run)
	events := allEvents(t, f.shop, storeInbox(t, f.shop).ID)
	if len(events) != 1 || events[0].Status != "done" || model.calls != 21 || f.counter.Load() != 20 {
		t.Fatalf("events = %+v, calls = %d, tool runs = %d", events, model.calls, f.counter.Load())
	}
}

// 撞上轮数上限按运行上限失败：事件不重试，老板收到提醒，已做的工具调用留在会话里。
func TestRunRoundLimitFailsWithoutRetry(t *testing.T) {
	f := newLimitFixture(t)
	turns := []ai.Message{}
	for i := range ai.DefaultMaxRounds + 1 {
		turns = append(turns, countTurn(fmt.Sprintf(`{"key":"k%d"}`, i)))
	}
	model := &scriptedModel{turns: turns}
	runOnce(t, f.shop, f.now, newRunner(f.shop, model).Run)
	f.requireRunFailed(t, model, ai.DefaultMaxRounds, "模型调用满 32 轮还没办完")
	requireEveryToolCallAnswered(t, sessionMessages(t, allSessions(t, f.shop, storeInbox(t, f.shop).ID)[0].Messages))
}

func TestRunFinishHookStopsLoop(t *testing.T) {
	f := newLimitFixture(t)
	// finish 之后不再调模型：第二个回合不会被取用。
	model := &scriptedModel{turns: []ai.Message{
		toolTurn("finish", map[string]any{"status": "closed"}), finalTurn("多余的一次"),
	}}
	runOnce(t, f.shop, f.now, newRunner(f.shop, model).Run)
	events := allEvents(t, f.shop, storeInbox(t, f.shop).ID)
	if len(events) != 1 || events[0].Status != "done" || model.calls != 1 {
		t.Fatalf("events = %+v, calls = %d", events, model.calls)
	}
}

func TestRunToolServerErrorGoesToModelAndLogOnly(t *testing.T) {
	f := newLimitFixture(t)
	ops.Register(f.shop.Registry, ops.Operation[counterArgs, struct{}]{
		Name: "test_broken", Summary: "测试内部错误", Kind: ops.Read,
		Permission: perm.GroupBuyRedeem, AI: ops.AIDirect,
		Handle: func(context.Context, ops.Env, *counterArgs) (*struct{}, error) {
			return nil, errors.New("database connection failed: password=secret")
		},
	})
	model := &scriptedModel{turns: []ai.Message{
		{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{{ID: "b1", Name: "test_broken", Arguments: `{"key":"a"}`}}},
		finalTurn("知道了"),
	}}
	logs := &logBuffer{}
	runner := newRunner(f.shop, model)
	runner.Logger = slog.New(slog.NewTextHandler(logs, nil))
	runOnce(t, f.shop, f.now, runner.Run)
	events := allEvents(t, f.shop, storeInbox(t, f.shop).ID)
	if len(events) != 1 || events[0].Status != "done" || model.calls != 2 {
		t.Fatalf("events = %+v, calls = %d", events, model.calls)
	}
	second := model.messages[1]
	if got := second[len(second)-1]; got.Role != ai.RoleTool || got.Content != ai.InternalToolError {
		t.Fatalf("model saw %+v, want %q", got, ai.InternalToolError)
	}
	if !strings.Contains(logs.String(), "password=secret") || !strings.Contains(logs.String(), "test_broken") {
		t.Fatalf("log lacks the original error: %s", logs.String())
	}
	for _, message := range second {
		if strings.Contains(message.Content, "password=secret") {
			t.Fatalf("original error reached the model: %+v", message)
		}
	}
}

// newBlockingModel 第一次调用返回 first，之后每次调用都阻塞到 ctx 结束；onBlock 在阻塞前调用。
func newBlockingModel(first ai.Message, onBlock func()) *aitest.Model {
	return aitest.NewModel(func(ctx context.Context, call int, _ []ai.Message, _ []ops.Tool) (ai.Message, error) {
		if call == 1 {
			return first, nil
		}
		if onBlock != nil {
			onBlock()
		}
		<-ctx.Done()
		return ai.Message{}, ctx.Err()
	})
}

func shortenRunTimeout(t *testing.T, d time.Duration) {
	t.Helper()
	old := storeai.RunTimeout
	storeai.RunTimeout = d
	t.Cleanup(func() { storeai.RunTimeout = old })
}

// requireTimeoutAborted 断言事件一次就置 failed、不重试，老板收到含「运行超时，已中止」的提醒，会话消息已存且每个工具调用都有结果。
func requireTimeoutAborted(t *testing.T, f *limitFixture) {
	t.Helper()
	inbox := storeInbox(t, f.shop)
	events := allEvents(t, f.shop, inbox.ID)
	if len(events) != 1 || events[0].Status != "failed" || events[0].Attempts != 1 {
		t.Fatalf("events = %+v", events)
	}
	if events[0].LastError == nil || !strings.Contains(*events[0].LastError, "运行超时，已中止") {
		t.Fatalf("last_error = %v", events[0].LastError)
	}
	bodies := failureRows(t, f.shop, f.shop.Res.OwnerID)
	if len(bodies) != 1 || !strings.Contains(bodies[0], "运行超时，已中止") {
		t.Fatalf("owner reminders = %v", bodies)
	}
	sessions := allSessions(t, f.shop, inbox.ID)
	if len(sessions) != 1 {
		t.Fatalf("sessions = %+v", sessions)
	}
	requireEveryToolCallAnswered(t, sessionMessages(t, sessions[0].Messages))
}

func TestRunDeadlineAbortsAndSavesMessages(t *testing.T) {
	f := newLimitFixture(t)
	shortenRunTimeout(t, time.Second)
	model := newBlockingModel(countTurn(`{"key":"a"}`), nil)
	runOnce(t, f.shop, f.now, newRunner(f.shop, model).Run)
	requireTimeoutAborted(t, f)
	if f.counter.Load() != 1 {
		t.Fatalf("tool ran %d times, want 1 (finished before the deadline)", f.counter.Load())
	}
	// 失败的事件不再重试。
	storeai.RunOnce(t.Context(), f.shop.Pool, func() time.Time { return f.now.Add(time.Hour) }, newRunner(f.shop, model).Run, discardLogger())
	if model.Calls() != 2 {
		t.Fatalf("model calls = %d, want 2 (event was retried)", model.Calls())
	}
}

func TestRunDeadlineDuringToolCompletesEveryCall(t *testing.T) {
	// 阻塞的工具在期限到时返回错误，或者返回成功：两种情况之后的调用都不执行。
	for _, slowFails := range []bool{true, false} {
		t.Run(fmt.Sprintf("slow_fails_%v", slowFails), func(t *testing.T) {
			f := newLimitFixture(t)
			shortenRunTimeout(t, time.Second)
			ops.Register(f.shop.Registry, ops.Operation[counterArgs, struct{}]{
				Name: "test_slow", Summary: "测试阻塞到期限", Kind: ops.Read,
				Permission: perm.GroupBuyRedeem, AI: ops.AIDirect,
				Handle: func(ctx context.Context, _ ops.Env, _ *counterArgs) (*struct{}, error) {
					<-ctx.Done()
					if slowFails {
						return nil, ctx.Err()
					}
					return &struct{}{}, nil
				},
			})
			model := &scriptedModel{turns: []ai.Message{multiTurn(
				ai.ToolCall{ID: "s1", Name: "test_slow", Arguments: `{"key":"a"}`}, counterCall("s2", "b"),
			), finalTurn("不应到这里")}}
			runOnce(t, f.shop, f.now, newRunner(f.shop, model).Run)
			requireTimeoutAborted(t, f)
			if f.counter.Load() != 0 || model.calls != 1 {
				t.Fatalf("tool runs = %d, model calls = %d; calls after the deadline must not run", f.counter.Load(), model.calls)
			}
			if slowFails {
				// 被期限打断的调用不当作工具错误：模型和会话里看到的是中止说明，不是 context 错误原文。
				var saved []ai.Message
				if err := json.Unmarshal(allSessions(t, f.shop, storeInbox(t, f.shop).ID)[0].Messages, &saved); err != nil {
					t.Fatal(err)
				}
				found := false
				for _, message := range saved {
					if message.ToolCallID == "s1" {
						found = true
						if !strings.Contains(message.Content, "已中止") {
							t.Fatalf("interrupted call result = %q", message.Content)
						}
					}
				}
				if !found {
					t.Fatalf("saved history %+v has no tool message for s1", saved)
				}
			}
		})
	}
}

func TestRunParentCancelIsNotAnAbort(t *testing.T) {
	f := newLimitFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	model := newBlockingModel(countTurn(`{"key":"a"}`), cancel)
	runner := newRunner(f.shop, model)
	var runErr error
	run := func(ctx context.Context, in storeai.RunInput) (storeai.RunResult, error) {
		result, err := runner.Run(ctx, in)
		runErr = err
		return result, err
	}
	storeai.RunOnce(ctx, f.shop.Pool, func() time.Time { return f.now }, run, discardLogger())
	if runErr == nil || errors.Is(runErr, storeai.ErrRunLimit) {
		t.Fatalf("run error = %v, want a plain retryable error", runErr)
	}
	for _, event := range allEvents(t, f.shop, storeInbox(t, f.shop).ID) {
		if event.Status == "failed" {
			t.Fatalf("event failed after the parent was cancelled: %+v", event)
		}
	}
}
