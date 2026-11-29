package storeai_test

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/perm"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

func TestStoreRunPromptStartsWithFixedInstructions(t *testing.T) {
	shop := open(t)
	prompts := make([]string, 0, 2)
	for _, day := range []string{"2026-11-27", "2026-12-03"} {
		now := at(day, 10, 0)
		id := insertCouponRedemption(t, shop, now)
		emitCouponEventForTest(t, shop, now, storeai.EventCouponRedeemed, "coupon_redeemed:"+id.String(), id, "{}")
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
		model := &scriptedModel{turns: []ai.Message{finalTurn("安静")}}
		runOnce(t, shop, now, newRunner(shop, model).Run)
		prompts = append(prompts, model.systemPrompt())
		if !strings.Contains(prompts[len(prompts)-1], "员工："+p.name+"；角色："+p.role) {
			t.Fatalf("prompt lacks employee identity: %s", prompts[len(prompts)-1])
		}
	}
	storeai.AssertSharedPrefixForTest(t, storeai.EmployeeRunFixedPrompt, prompts[0], prompts[1],
		"王小明", "李助理", "发型师", "助理", "2026-11-27", "2026-12-03")
}

func TestRunToolOrderIsStable(t *testing.T) {
	shop := open(t)
	runTools := map[string]bool{"schedule_follow_up": true, "create_request": true, "hand_over": true, "cancel_request": true, "assign_revisit": true, "finish": true,
		"memory_list": true, "memory_read": true, "memory_write": true, "memory_delete": true}
	var first []string
	for i, day := range []string{"2026-11-27", "2026-11-28"} {
		now := at(day, 10, 0)
		id := insertCouponRedemption(t, shop, now)
		emitCouponEventForTest(t, shop, now, storeai.EventCouponRedeemed, "coupon_redeemed:"+id.String(), id, "{}")
		model := &scriptedModel{turns: []ai.Message{finalTurn("安静")}}
		runOnce(t, shop, now, newRunner(shop, model).Run)
		names := model.toolNames(0)
		if i == 0 {
			first = names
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
	emitCouponEventForTest(t, shop, now, storeai.EventCouponRedeemed, "coupon_redeemed:"+id.String(), id, "{}")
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
	if len(bodies) != 1 || !strings.Contains(bodies[0], "撞上运行上限："+reason) || !strings.Contains(bodies[0], "团购券核销") {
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

func TestRunModelCallLimitFailsAndNotifies(t *testing.T) {
	f := newLimitFixture(t)
	turns := []ai.Message{}
	for i := range storeai.MaxRunModelCalls {
		turns = append(turns, countTurn(fmt.Sprintf(`{"key":"k%d"}`, i)))
	}
	turns = append(turns, finalTurn("多余的一次"))
	model := &scriptedModel{turns: turns}
	runOnce(t, f.shop, f.now, newRunner(f.shop, model).Run)
	f.requireRunFailed(t, model, storeai.MaxRunModelCalls, "调模型次数用完")
}

func TestRunTokenLimitFailsAndNotifies(t *testing.T) {
	f := newLimitFixture(t)
	in, out := int64(storeai.MaxRunTokens), int64(1)
	heavy := countTurn(`{"key":"a"}`)
	heavy.Usage = &ai.Usage{InputTokens: &in, OutputTokens: &out}
	model := &scriptedModel{turns: []ai.Message{heavy, finalTurn("不应到这里")}}
	runOnce(t, f.shop, f.now, newRunner(f.shop, model).Run)
	f.requireRunFailed(t, model, 1, "token 累计")
	if f.counter.Load() != 0 {
		t.Fatalf("tool ran %d times after the token limit", f.counter.Load())
	}
}

func TestRunTokenLimitSumsAcrossCalls(t *testing.T) {
	f := newLimitFixture(t)
	third, one := int64(storeai.MaxRunTokens/3), int64(1)
	turns := []ai.Message{}
	for _, key := range []string{"a", "b", "c"} {
		turn := countTurn(`{"key":"` + key + `"}`)
		turn.Usage = &ai.Usage{InputTokens: &third, OutputTokens: &one}
		turns = append(turns, turn)
	}
	model := &scriptedModel{turns: turns}
	runOnce(t, f.shop, f.now, newRunner(f.shop, model).Run)
	f.requireRunFailed(t, model, 3, "token 累计")
}

func TestRunUnknownUsageDoesNotCountTokens(t *testing.T) {
	f := newLimitFixture(t)
	cached := int64(storeai.MaxRunTokens) * 10
	first := countTurn(`{"key":"a"}`)
	first.Usage = &ai.Usage{CachedInputTokens: &cached}
	second := countTurn(`{"key":"b"}`)
	model := &scriptedModel{turns: []ai.Message{first, second, finalTurn("办完")}}
	runOnce(t, f.shop, f.now, newRunner(f.shop, model).Run)
	events := allEvents(t, f.shop, storeInbox(t, f.shop).ID)
	if len(events) != 1 || events[0].Status != "done" || model.calls != 3 {
		t.Fatalf("events = %+v, calls = %d", events, model.calls)
	}
	if bodies := failureRows(t, f.shop, f.shop.Res.OwnerID); len(bodies) != 0 {
		t.Fatalf("unexpected failure reminders: %v", bodies)
	}
}

func TestRunConsecutiveSameCallStops(t *testing.T) {
	f := newLimitFixture(t)
	// 参数键的顺序和空白不同，规范化后相同。
	model := &scriptedModel{turns: []ai.Message{
		countTurn(`{"key":"a","note":"x"}`),
		countTurn(` {"note": "x", "key": "a"} `),
		finalTurn("不应到这里"),
	}}
	runOnce(t, f.shop, f.now, newRunner(f.shop, model).Run)
	f.requireRunFailed(t, model, 2, "重复调用 test_counter")
	if f.counter.Load() != 1 {
		t.Fatalf("tool ran %d times, want 1 (second call must not execute)", f.counter.Load())
	}
	var saved []ai.Message
	sessions := allSessions(t, f.shop, storeInbox(t, f.shop).ID)
	if err := json.Unmarshal(sessions[0].Messages, &saved); err != nil {
		t.Fatal(err)
	}
	last := saved[len(saved)-1]
	if last.Role != ai.RoleTool || !strings.Contains(last.Content, "重复调用") {
		t.Fatalf("saved history ends with %+v, want the stop notice as the last tool result", last)
	}
}

func TestRunSeparatedSameCallIsAllowed(t *testing.T) {
	f := newLimitFixture(t)
	model := &scriptedModel{turns: []ai.Message{
		countTurn(`{"key":"a"}`), countTurn(`{"key":"b"}`), countTurn(`{"key":"a"}`), finalTurn("办完"),
	}}
	runOnce(t, f.shop, f.now, newRunner(f.shop, model).Run)
	events := allEvents(t, f.shop, storeInbox(t, f.shop).ID)
	if len(events) != 1 || events[0].Status != "done" || f.counter.Load() != 3 {
		t.Fatalf("events = %+v, tool runs = %d", events, f.counter.Load())
	}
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
		multiTurn(counterCall("c1", "a"), counterCall("c2", "b"), counterCall("c3", "b"), counterCall("c4", "c")),
		finalTurn("不应到这里"),
	}}
	runOnce(t, f.shop, f.now, newRunner(f.shop, model).Run)
	f.requireRunFailed(t, model, 1, "重复调用 test_counter")
	if f.counter.Load() != 2 {
		t.Fatalf("tool ran %d times, want 2 (the repeat and the call after it must not execute)", f.counter.Load())
	}
	var saved []ai.Message
	if err := json.Unmarshal(allSessions(t, f.shop, storeInbox(t, f.shop).ID)[0].Messages, &saved); err != nil {
		t.Fatal(err)
	}
	requireEveryToolCallAnswered(t, saved)
}

func TestRunTokenLimitIsInclusive(t *testing.T) {
	f := newLimitFixture(t)
	in, out := int64(storeai.MaxRunTokens-1), int64(1)
	exact := countTurn(`{"key":"a"}`)
	exact.Usage = &ai.Usage{InputTokens: &in, OutputTokens: &out}
	model := &scriptedModel{turns: []ai.Message{exact, finalTurn("办完")}}
	runOnce(t, f.shop, f.now, newRunner(f.shop, model).Run)
	events := allEvents(t, f.shop, storeInbox(t, f.shop).ID)
	if len(events) != 1 || events[0].Status != "done" || f.counter.Load() != 1 {
		t.Fatalf("events = %+v, tool runs = %d", events, f.counter.Load())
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
	var saved []ai.Message
	if err := json.Unmarshal(allSessions(t, f.shop, storeInbox(t, f.shop).ID)[0].Messages, &saved); err != nil {
		t.Fatal(err)
	}
	last := saved[len(saved)-1]
	if last.Role != ai.RoleTool || strings.Contains(last.Content, "张三丰") {
		t.Fatalf("stop notice = %+v", last)
	}
}

// 撞上限后同一会话再来一个事件：模型收到的历史里每个 tool_call 都有 tool 消息。
func TestRunResumesSessionAfterLimitWithCompleteHistory(t *testing.T) {
	cases := map[string]func() []ai.Message{
		"repeat": func() []ai.Message {
			return []ai.Message{multiTurn(counterCall("c1", "a"), counterCall("c2", "a"), counterCall("c3", "b"))}
		},
		"calls": func() []ai.Message {
			turns := []ai.Message{}
			for i := range storeai.MaxRunModelCalls {
				turns = append(turns, countTurn(fmt.Sprintf(`{"key":"k%d"}`, i)))
			}
			return turns
		},
	}
	for name, turns := range cases {
		t.Run(name, func(t *testing.T) {
			f := newLimitFixture(t)
			first := &scriptedModel{turns: turns()}
			runOnce(t, f.shop, f.now, newRunner(f.shop, first).Run)
			later := f.now.Add(time.Hour)
			emitCouponEventForTest(t, f.shop, later, storeai.EventCouponUnlinked, "coupon_unlinked:"+f.id.String(), f.id, "{}")
			second := &scriptedModel{turns: []ai.Message{finalTurn("接上了")}}
			runOnce(t, f.shop, later, newRunner(f.shop, second).Run)
			if second.calls != 1 {
				t.Fatalf("second run model calls = %d", second.calls)
			}
			requireEveryToolCallAnswered(t, second.messages[0])
		})
	}
}
