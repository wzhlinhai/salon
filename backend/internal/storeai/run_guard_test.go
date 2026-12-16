package storeai_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ai/aitest"
	"github.com/wzhlinhai/salon/backend/internal/aiusage"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/perm"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

// 这个文件测运行护栏（#495）：软收尾（时间、循环、预算）、重复查询、子运行的期限和花费、对话的收尾、结束原因。

// offsetClock 是运行护栏用的假时钟：真实时间加一个可调的偏移，模型调用之间把偏移拨快就等于「离期限只剩一点了」。
type offsetClock struct{ offset atomic.Int64 }

func (c *offsetClock) now() time.Time { return time.Now().Add(time.Duration(c.offset.Load())) }

// jumpToDeadline 把时钟拨到离运行期限只剩 left。
func (c *offsetClock) jumpToDeadline(left time.Duration) {
	c.offset.Store(int64(storeai.RunTimeout - left))
}

// afterCall 在每次模型调用返回后调用 after（参数是已经调了几次），测试借它在两次调用之间做事。
func afterCall(inner ai.Model, after func(call int)) ai.Model {
	return aitest.NewModel(func(ctx context.Context, call int, messages []ai.Message, tools []ops.Tool) (ai.Message, error) {
		message, err := inner.Chat(ctx, messages, tools)
		if after != nil {
			after(call)
		}
		return message, err
	})
}

func (m *scriptedModel) callCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.calls
}

// setRunSetting 把门店设置从 2026-11-27 起改成 value。
func setRunSetting(t *testing.T, shop *optest.Shop, key string, value int) {
	t.Helper()
	shop.SetNow(at("2026-11-27", 9, 0))
	shop.Call(t, shop.Owner, "change_setting", map[string]any{"key": key, "value": value, "effective_from": "2026-11-27"}, 200)
}

func waitingTurn(waitingFor string) ai.Message {
	return toolTurn("finish", map[string]any{"status": "waiting", "waiting_for": waitingFor})
}

// requireRunEnded 断言事件做完（不是失败）、老板没收到「AI 没办成」提醒，返回会话的结束原因。
func requireRunEnded(t *testing.T, f *limitFixture) (reason string, messages []ai.Message) {
	t.Helper()
	inbox := storeInbox(t, f.shop)
	if events := allEvents(t, f.shop, inbox.ID); len(events) != 1 || events[0].Status != "done" {
		t.Fatalf("events = %+v, want one done event", events)
	}
	if bodies := failureRows(t, f.shop, f.shop.Res.OwnerID); len(bodies) != 0 {
		t.Fatalf("failure reminders = %v, a wrap-up is not a failure", bodies)
	}
	sessions := allSessions(t, f.shop, inbox.ID)
	if len(sessions) != 1 || sessions[0].EndReason == nil {
		t.Fatalf("sessions = %+v", sessions)
	}
	return *sessions[0].EndReason, sessionMessages(t, sessions[0].Messages)
}

// noticeCount 数发给模型的这份消息里开头是 prefix 的提醒（user 消息）有几条。
func noticeCount(messages []ai.Message, contains string) int {
	n := 0
	for _, message := range messages {
		if message.Role == ai.RoleUser && strings.HasPrefix(message.Content, ai.NoticePrefix) && strings.Contains(message.Content, contains) {
			n++
		}
	}
	return n
}

func endingOnly(t *testing.T, names []string) {
	t.Helper()
	got := slices.Clone(names)
	slices.Sort(got)
	if !slices.Equal(got, []string{"finish", "hand_over"}) {
		t.Fatalf("tools after the wrap-up = %v, want only finish and hand_over", names)
	}
}

func TestStoreRunTimeWrapUpLeavesOnlyEndingToolsAndIsNotAFailure(t *testing.T) {
	f := newLimitFixture(t)
	clock := &offsetClock{}
	model := &scriptedModel{turns: []ai.Message{
		countTurn(`{"key":"a"}`),
		countTurn(`{"key":"b"}`), // 收尾后还调别的工具：不执行
		waitingTurn("等老板回电话"),
	}}
	runner := newRunner(f.shop, afterCall(model, func(call int) {
		if call == 1 {
			clock.jumpToDeadline(30 * time.Second)
		}
	}))
	runner.Clock = clock.now
	runOnce(t, f.shop, f.now, runner.Run)

	reason, saved := requireRunEnded(t, f)
	if reason != storeai.EndWrapUpTime {
		t.Fatalf("end reason = %q", reason)
	}
	if len(model.toolNames(0)) <= 2 || !slices.Contains(model.toolNames(0), "test_counter") {
		t.Fatalf("tools before the wrap-up = %v", model.toolNames(0))
	}
	endingOnly(t, model.toolNames(1))
	endingOnly(t, model.toolNames(2))
	if n := noticeCount(model.messages[1], "时间快到了"); n != 1 {
		t.Fatalf("wrap-up notices before the second call = %d, want 1", n)
	}
	if n := noticeCount(model.messages[2], "时间快到了"); n != 1 {
		t.Fatalf("wrap-up notices before the third call = %d, want it said once only", n)
	}
	if f.counter.Load() != 1 {
		t.Fatalf("tool ran %d times, want 1 (the call after the wrap-up must not run)", f.counter.Load())
	}
	blocked := 0
	for _, text := range toolResultsByCall(saved) {
		if text == ai.WrapUpToolBlocked {
			blocked++
		}
	}
	if blocked != 1 {
		t.Fatalf("blocked tool results = %d in %+v", blocked, saved)
	}
	sessions := allSessions(t, f.shop, storeInbox(t, f.shop).ID)
	if sessions[0].Status != "waiting" || sessions[0].WaitingFor == nil || *sessions[0].WaitingFor != "等老板回电话" {
		t.Fatalf("session = %+v, want waiting with the reason the model wrote", sessions[0])
	}
}

func TestStoreRunRepeatedReadReturnsTheEarlierResultThenWrapsUp(t *testing.T) {
	f := newLimitFixture(t)
	model := &scriptedModel{turns: []ai.Message{
		countTurn(`{"key":"a"}`),
		multiTurn(counterCall("r2", "a")), // 第 2 次：不执行，返回上次的结果
		multiTurn(counterCall("r3", "a")), // 第 3 次：进软收尾
		waitingTurn("同一个查询查了三次"),
	}}
	runOnce(t, f.shop, f.now, newRunner(f.shop, model).Run)

	reason, saved := requireRunEnded(t, f)
	if reason != storeai.EndWrapUpLoop {
		t.Fatalf("end reason = %q", reason)
	}
	if f.counter.Load() != 1 {
		t.Fatalf("tool ran %d times, want 1 (repeats return the earlier result)", f.counter.Load())
	}
	results := toolResultsByCall(saved)
	if got := results["r2"]; got != "{}"+ai.RepeatedReadNotice {
		t.Fatalf("second result = %q, want the cached result and the repeat notice", got)
	}
	if !strings.HasSuffix(results["r3"], ai.RepeatedReadNotice) {
		t.Fatalf("third result = %q", results["r3"])
	}
	if n := noticeCount(model.messages[3], "打转"); n != 1 {
		t.Fatalf("loop notices before the last call = %d, want 1", n)
	}
	endingOnly(t, model.toolNames(3))
}

func TestStoreRunCycleOfReadsEntersWrapUp(t *testing.T) {
	// a b a b：每个查询只出现两次（不到重复上限），但来回打转。
	f := newLimitFixture(t)
	model := &scriptedModel{turns: []ai.Message{
		multiTurn(counterCall("c1", "a")), multiTurn(counterCall("c2", "b")), multiTurn(counterCall("c3", "a")), multiTurn(counterCall("c4", "b")),
		waitingTurn("在两个查询之间打转"),
	}}
	runOnce(t, f.shop, f.now, newRunner(f.shop, model).Run)

	reason, _ := requireRunEnded(t, f)
	if reason != storeai.EndWrapUpLoop {
		t.Fatalf("end reason = %q", reason)
	}
	if f.counter.Load() != 2 {
		t.Fatalf("tool ran %d times, want 2", f.counter.Load())
	}
	endingOnly(t, model.toolNames(4))
}

func TestStoreRunDifferentReadsAreNotACycle(t *testing.T) {
	f := newLimitFixture(t)
	model := &scriptedModel{turns: []ai.Message{
		multiTurn(counterCall("c1", "a")), multiTurn(counterCall("c2", "b")), multiTurn(counterCall("c3", "c")), multiTurn(counterCall("c4", "d")),
		multiTurn(counterCall("c5", "a")), multiTurn(counterCall("c6", "e")), finishTurn(),
	}}
	runOnce(t, f.shop, f.now, newRunner(f.shop, model).Run)
	if reason, _ := requireRunEnded(t, f); reason != storeai.EndNatural {
		t.Fatalf("end reason = %q", reason)
	}
}

func TestStoreRunWriteBetweenReadsAllowsReadingAgain(t *testing.T) {
	// 写操作成功后，之前查过的结果作废：再查一次是正当的，照样执行。
	f := newLimitFixture(t)
	model := &scriptedModel{turns: []ai.Message{
		multiTurn(counterCall("c1", "a")), multiTurn(ai.ToolCall{ID: "w1", Name: "schedule_follow_up", Arguments: `{"minutes": 5, "subject_id": "` + f.id.String() + `", "subject_kind": "` + storeai.SubjectCouponRedemption + `"}`}), multiTurn(counterCall("c2", "a")), finishTurn(),
	}}
	runOnce(t, f.shop, f.now, newRunner(f.shop, model).Run)
	if reason, _ := requireRunEnded(t, f); reason != storeai.EndNatural {
		t.Fatalf("end reason = %q", reason)
	}
	if f.counter.Load() != 2 {
		_, dbg := requireRunEnded(t, f)
		t.Fatalf("tool ran %d times, want 2 (the write made the first result stale): %v", f.counter.Load(), toolResultsByCall(dbg))
	}
}

func TestStoreRunBudgetWrapUp(t *testing.T) {
	f := newLimitFixture(t)
	setRunSetting(t, f.shop, "ai_budget_store_run_cents", 50)
	model := &scriptedModel{turns: []ai.Message{
		withUsage(countTurn(`{"key":"a"}`), 100_000, 0, 0), // 1 元，超过 0.5 元
		waitingTurn("预算用完了"),
	}}
	runner := limitedRunner(t, f.shop, model, f.now)
	runOnce(t, f.shop, f.now, runner.Run)

	reason, _ := requireRunEnded(t, f)
	if reason != storeai.EndWrapUpBudget {
		t.Fatalf("end reason = %q", reason)
	}
	endingOnly(t, model.toolNames(1))
	if n := noticeCount(model.messages[1], "预算"); n != 1 {
		t.Fatalf("budget notices = %d, want 1", n)
	}
}

func TestStoreRunBudgetNotReachedKeepsGoing(t *testing.T) {
	f := newLimitFixture(t)
	setRunSetting(t, f.shop, "ai_budget_store_run_cents", 300)
	model := &scriptedModel{turns: []ai.Message{
		withUsage(countTurn(`{"key":"a"}`), 100_000, 0, 0), // 1 元，没到 3 元
		countTurn(`{"key":"b"}`), finishTurn(),
	}}
	runOnce(t, f.shop, f.now, limitedRunner(t, f.shop, model, f.now).Run)
	if reason, _ := requireRunEnded(t, f); reason != storeai.EndNatural {
		t.Fatalf("end reason = %q", reason)
	}
}

func TestStoreRunBudgetIsNotCheckedWithoutPrice(t *testing.T) {
	// 没配这个模型的单价就算不出花费：不查预算，运行照常走完。
	f := newLimitFixture(t)
	setRunSetting(t, f.shop, "ai_budget_store_run_cents", 1)
	model := &scriptedModel{turns: []ai.Message{
		withUsage(countTurn(`{"key":"a"}`), 100_000, 0, 0), countTurn(`{"key":"b"}`), finishTurn(),
	}}
	runOnce(t, f.shop, f.now, newRunner(f.shop, model).Run)
	if reason, _ := requireRunEnded(t, f); reason != storeai.EndNatural {
		t.Fatalf("end reason = %q", reason)
	}
	if !slices.Contains(model.toolNames(1), "test_counter") {
		t.Fatalf("tools = %v", model.toolNames(1))
	}
}

func TestSubRunDeadlineLeavesTheParentItsWrapUpMargin(t *testing.T) {
	f := newLimitFixture(t)
	// 运行期限 30 秒，收尾余量取期限的四分之一（7.5 秒）：子运行最多用到「离父运行期限还剩 7.5 秒」，让父运行有时间收尾。
	shortenRunTimeout(t, 30*time.Second)
	parent := &scriptedModel{turns: []ai.Message{delegateTurn("查"), waitingTurn("等")}}
	var leftNs atomic.Int64
	child := &scriptedModel{turns: []ai.Message{finalTurn("查完了")}}
	wrappedChild := aitest.Func(func(ctx context.Context, messages []ai.Message, tools []ops.Tool) (ai.Message, error) {
		if deadline, ok := ctx.Deadline(); ok {
			leftNs.Store(int64(time.Until(deadline)))
		}
		return child.Chat(ctx, messages, tools)
	})
	runOnce(t, f.shop, f.now, runnerWithSubModel(f.shop, parent, wrappedChild).Run)
	left := time.Duration(leftNs.Load())
	if left <= 0 || left > 22500*time.Millisecond {
		t.Fatalf("sub run had %v left, want at most the parent's remaining time minus the margin (22.5s)", left)
	}
}

func TestSubRunCostCountsTowardTheParentAndLaterDelegateIsRejected(t *testing.T) {
	f := newLimitFixture(t)
	setRunSetting(t, f.shop, "ai_budget_store_run_cents", 50)
	setRunSetting(t, f.shop, "ai_budget_subrun_cents", 1000)
	parent := &scriptedModel{turns: []ai.Message{
		multiTurn(ai.ToolCall{ID: "d1", Name: ai.DelegateName, Arguments: `{"task":"查甲"}`}, ai.ToolCall{ID: "d2", Name: ai.DelegateName, Arguments: `{"task":"查乙"}`}),
		waitingTurn("子运行花光了预算"),
	}}
	child := &scriptedModel{turns: []ai.Message{withUsage(finalTurn("甲没问题"), 100_000, 0, 0)}}
	runner := runnerWithSubModel(f.shop, parent, child)
	runner.Classifier = func() ai.Model {
		return namedModel{aitest.Func(func(ctx context.Context, messages []ai.Message, tools []ops.Tool) (ai.Message, error) {
			if len(tools) == 0 {
				return aitest.Assistant(`{"decision":"allow","done":true}`), nil
			}
			return child.Chat(ctx, messages, tools)
		})}
	}
	runner.Limit = aiusage.NewLimiter(limitPrices(t), func() time.Time { return f.now })
	runOnce(t, f.shop, f.now, runner.Run)

	reason, saved := requireRunEnded(t, f)
	if reason != storeai.EndWrapUpBudget {
		t.Fatalf("end reason = %q, want the sub run's cost to count toward the parent's budget", reason)
	}
	results := toolResultsByCall(saved)
	if results["d1"] != "甲没问题" || !strings.Contains(results["d2"], "已经在收尾，不再派子运行") {
		t.Fatalf("delegate results = %v", results)
	}
	if rows := subRunRows(t, f.shop); len(rows) != 1 {
		t.Fatalf("sub runs = %+v, want only the first", rows)
	}
	endingOnly(t, parent.toolNames(1))
}

func TestStoreRunSubRunHasItsOwnBudget(t *testing.T) {
	// 子运行自己的预算用完就收尾给结论，不影响父运行。
	f := newLimitFixture(t)
	setRunSetting(t, f.shop, "ai_budget_subrun_cents", 50)
	parent := &scriptedModel{turns: []ai.Message{delegateTurn("查"), finishTurn()}}
	child := &scriptedModel{turns: []ai.Message{
		withUsage(counterToolTurn("a"), 100_000, 0, 0), // 1 元，超过子运行预算 0.5 元
		finalTurn("先查到这里"),
	}}
	runner := runnerWithSubModel(f.shop, parent, child)
	runner.Classifier = func() ai.Model {
		return namedModel{aitest.Func(func(ctx context.Context, messages []ai.Message, tools []ops.Tool) (ai.Message, error) {
			if len(tools) == 0 {
				return aitest.Assistant(`{"decision":"allow","done":true}`), nil
			}
			return child.Chat(ctx, messages, tools)
		})}
	}
	runner.Limit = aiusage.NewLimiter(limitPrices(t), func() time.Time { return f.now })
	runOnce(t, f.shop, f.now, runner.Run)
	if reason, _ := requireRunEnded(t, f); reason != storeai.EndNatural {
		t.Fatalf("end reason = %q, a sub run hitting its own budget must not wrap up the parent", reason)
	}
	if rows := subRunRows(t, f.shop); len(rows) != 1 || rows[0].Conclusion != ai.IncompletePrefix+"先查到这里" || child.calls != 2 {
		t.Fatalf("sub runs = %+v", rows)
	}
}

func counterToolTurn(key string) ai.Message { return countTurn(`{"key":"` + key + `"}`) }

func TestStoreRunDelegateHintComesOnceAfterManyDirectReads(t *testing.T) {
	f := newLimitFixture(t)
	setRunSetting(t, f.shop, "ai_delegate_hint_reads", 2)
	model := &scriptedModel{turns: []ai.Message{
		counterToolTurn("a"), counterToolTurn("b"), counterToolTurn("c"), counterToolTurn("d"), finishTurn(),
	}}
	runOnce(t, f.shop, f.now, newRunner(f.shop, model).Run)
	if reason, _ := requireRunEnded(t, f); reason != storeai.EndNatural {
		t.Fatalf("end reason = %q", reason)
	}
	// 直接查了 3 次（超过 2）才提醒：第 3 次调用前还没有，第 4 次调用前有一条，之后也只有这一条。
	if n := noticeCount(model.messages[2], "派子运行"); n != 0 {
		t.Fatalf("hints before the third call = %d", n)
	}
	if n := noticeCount(model.messages[3], "派子运行"); n != 1 {
		t.Fatalf("hints before the fourth call = %d, want 1", n)
	}
	if n := noticeCount(model.messages[4], "派子运行"); n != 1 {
		t.Fatalf("hints before the last call = %d, want it said once only", n)
	}
}

func TestStoreRunRepeatedReadsAreNotCountedAsDirectReads(t *testing.T) {
	f := newLimitFixture(t)
	setRunSetting(t, f.shop, "ai_delegate_hint_reads", 2)
	// a 查了一次、重复一次（没真查）、再查 b：真正直接查的只有 2 次，不超过设置，不提醒。
	model := &scriptedModel{turns: []ai.Message{
		counterToolTurn("a"), multiTurn(counterCall("r2", "a")), counterToolTurn("b"), finishTurn(),
	}}
	runOnce(t, f.shop, f.now, newRunner(f.shop, model).Run)
	if n := noticeCount(model.messages[3], "派子运行"); n != 0 {
		t.Fatalf("hints = %d, a replayed read is not a direct read", n)
	}
}

func TestStoreRunDelegateHintIsNotGivenWhenDelegating(t *testing.T) {
	f := newLimitFixture(t)
	setRunSetting(t, f.shop, "ai_delegate_hint_reads", 2)
	model := &scriptedModel{turns: []ai.Message{counterToolTurn("a"), counterToolTurn("b"), finishTurn()}}
	runOnce(t, f.shop, f.now, newRunner(f.shop, model).Run)
	if n := noticeCount(model.messages[2], "派子运行"); n != 0 {
		t.Fatalf("hints = %d, want none while direct reads are within the setting", n)
	}
}

func TestEndReasonsAreRecordedForFailedRuns(t *testing.T) {
	t.Run("deadline", func(t *testing.T) {
		f := newLimitFixture(t)
		shortenRunTimeout(t, time.Second)
		model := newBlockingModel(countTurn(`{"key":"a"}`), nil)
		runOnce(t, f.shop, f.now, newRunner(f.shop, model).Run)
		sessions := allSessions(t, f.shop, storeInbox(t, f.shop).ID)
		if len(sessions) != 1 || sessions[0].EndReason == nil || *sessions[0].EndReason != storeai.EndDeadline {
			t.Fatalf("sessions = %+v, want end reason deadline", sessions)
		}
	})
	t.Run("failed", func(t *testing.T) {
		f := newLimitFixture(t)
		first := f.followUpCall("c1", 30)
		model := &scriptedModel{turns: []ai.Message{multiTurn(first), multiTurn(first)}}
		runOnce(t, f.shop, f.now, newRunner(f.shop, model).Run)
		sessions := allSessions(t, f.shop, storeInbox(t, f.shop).ID)
		if len(sessions) != 1 || sessions[0].EndReason == nil || *sessions[0].EndReason != storeai.EndFailed {
			t.Fatalf("sessions = %+v, want end reason failed", sessions)
		}
	})
}

func TestEndReasonIsRewrittenByTheNextRun(t *testing.T) {
	// 同一个会话续跑：结束原因记最近一次运行的。
	f := newLimitFixture(t)
	first := f.followUpCall("c1", 30)
	runOnce(t, f.shop, f.now, newRunner(f.shop, &scriptedModel{turns: []ai.Message{multiTurn(first), multiTurn(first)}}).Run)
	later := f.now.Add(time.Hour)
	emitCouponEventForTest(t, f.shop, later, storeai.EventFollowUpDue, "coupon_unlinked:"+f.id.String(), f.id, "{}")
	runOnce(t, f.shop, later, newRunner(f.shop, &scriptedModel{turns: []ai.Message{finishTurn()}}).Run)
	sessions := allSessions(t, f.shop, storeInbox(t, f.shop).ID)
	if len(sessions) != 1 || sessions[0].EndReason == nil || *sessions[0].EndReason != storeai.EndNatural {
		t.Fatalf("sessions = %+v, want the latest run's end reason natural", sessions)
	}
	// 每日统计按每次运行算：同一个会话同一天跑了两次，两种结束原因各数一次（不是只数最近一次）。
	f.shop.SetNow(later)
	days := f.shop.Call(t, f.shop.Owner, "ai_run_end_summary", map[string]any{"scope": "store"}, 200).Body["days"].([]any)
	found := false
	for _, item := range days {
		reasons := item.(map[string]any)["reasons"].(map[string]any)
		if len(reasons) == 2 && reasons[storeai.EndFailed] == float64(1) && reasons[storeai.EndNatural] == float64(1) {
			found = true
		}
	}
	if !found {
		t.Fatalf("days = %v, want one day counting both runs of the same session", days)
	}
}

func runConversationTimeWrapUp(t *testing.T, reply string) (*optest.Shop, *scriptedModel, string) {
	t.Helper()
	clock := &offsetClock{}
	model := &scriptedModel{turns: []ai.Message{countTurn(`{"key":"a"}`), finalTurn(reply)}}
	wrapped := afterCall(model, func(call int) {
		if call == 1 {
			clock.offset.Store(int64(100 * time.Second)) // 对话期限 120 秒，余量 30 秒
		}
	})
	shop, now, _, _ := chatShop(t, wrapped)
	ops.Register(shop.Registry, ops.Operation[counterArgs, struct{}]{
		Name: "test_counter", Summary: "测试计数", Kind: ops.Read,
		Permission: perm.GroupBuyRedeem, AI: ops.AIDirect,
		Handle: func(context.Context, ops.Env, *counterArgs) (*struct{}, error) { return &struct{}{}, nil },
	})
	conversationID, _ := mustSend(t, shop, shop.Owner, "查一下", nil)
	runner := newRunner(shop, wrapped)
	runner.Clock = clock.now
	runOnce(t, shop, now, runner.Run)
	return shop, model, conversationID
}

func TestConversationTimeWrapUpAsksForAnIncompleteAnswer(t *testing.T) {
	shop, model, conversationID := runConversationTimeWrapUp(t, ai.ConversationIncompletePrefix+"查到了一部分")

	if model.calls != 2 {
		t.Fatalf("model calls = %d", model.calls)
	}
	if got := model.toolNames(1); len(got) != 0 {
		t.Fatalf("tools after the wrap-up = %v, want none", got)
	}
	last := model.messages[1][len(model.messages[1])-1]
	if last.Role != ai.RoleUser || last.Content != ai.ConversationWrapUpNotice(ai.WrapUpTime) || !strings.Contains(last.Content, "这次没查完") {
		t.Fatalf("last message before the second call = %+v", last)
	}
	conversation := getConversation(t, shop, shop.Owner, conversationID)
	if !sameStrings(messageSummary(conversation), []string{"user:查一下", "assistant:" + ai.ConversationIncompletePrefix + "查到了一部分"}) {
		t.Fatalf("conversation = %v", conversation)
	}
}

func TestRunRecordsReturnEndReasonAndDailyCounts(t *testing.T) {
	shop, now, _, stylist := chatShop(t, nil)
	inbox := storeInbox(t, shop).ID
	mark := func(reason string, at time.Time) {
		id := insertRun(t, shop, runRow{inboxID: inbox, updatedAt: at})
		tx := dbtest.AppTx(t, shop.Pool, shop.Res.TenantID)
		dbtest.Exec(t, tx, `UPDATE ai_sessions SET end_reason = $1 WHERE id = $2`, reason, id)
		dbtest.Exec(t, tx, `INSERT INTO ai_run_ends (tenant_id, store_id, inbox_id, session_id, end_reason, ended_at) VALUES ($1, $2, $3, $4, $5, $6)`,
			shop.Res.TenantID, shop.Res.StoreID, inbox, id, reason, at)
		dbtest.Commit(t, tx)
	}
	mark("natural", now)
	mark("natural", now.Add(-time.Hour))
	mark("wrap_up_time", now.Add(-2*time.Hour))
	mark("failed", now.AddDate(0, 0, -1))
	mark("deadline", now.AddDate(0, 0, -8))                    // 7 个营业日之外
	insertRun(t, shop, runRow{inboxID: inbox, updatedAt: now}) // 没记结束原因的旧运行不算
	insertRun(t, shop, runRow{inboxID: inbox, updatedAt: now, subject: storeai.SubjectAIConversation})

	body := shop.Call(t, shop.Owner, "ai_run_end_summary", map[string]any{"scope": "store"}, 200).Body
	days := body["days"].([]any)
	if len(days) != 7 {
		t.Fatalf("days = %v", days)
	}
	type day struct {
		Day     string           `json:"day"`
		Reasons map[string]int64 `json:"reasons"`
	}
	raw, _ := json.Marshal(days)
	var got []day
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	today, yesterday := got[6], got[5]
	if today.Day != "2026-11-27" || today.Reasons["natural"] != 2 || today.Reasons["wrap_up_time"] != 1 || len(today.Reasons) != 2 {
		t.Fatalf("today = %+v", today)
	}
	if yesterday.Day != "2026-11-26" || yesterday.Reasons["failed"] != 1 || len(yesterday.Reasons) != 1 {
		t.Fatalf("yesterday = %+v", yesterday)
	}
	for _, d := range got[:5] {
		if len(d.Reasons) != 0 {
			t.Fatalf("day %s = %+v, want no runs", d.Day, d)
		}
	}
	if r := shop.Call(t, stylist, "ai_run_end_summary", map[string]any{"scope": "store"}, 0); r.Status != 403 { // rejection-detail: 403 是 ops 框架对越权范围的统一拒绝，不是业务规则
		t.Fatalf("stylist reading the store summary: %d", r.Status)
	}

	list := shop.Call(t, shop.Owner, "list_ai_runs", map[string]any{"scope": "store"}, 200).Body["runs"].([]any)
	reasons := map[string]int{}
	nulls := 0
	for _, item := range list {
		if value, ok := item.(map[string]any)["end_reason"].(string); ok {
			reasons[value]++
		} else {
			nulls++
		}
	}
	if reasons["natural"] != 2 || reasons["wrap_up_time"] != 1 || reasons["failed"] != 1 || reasons["deadline"] != 1 || nulls != 1 {
		t.Fatalf("list_ai_runs end reasons = %v (without one: %d)", reasons, nulls)
	}
}

// 以下是第二轮修复的测试：压缩后重置、软收尾里的收尾核对、对话收尾开头由 Ask 补上。

func TestConversationWrapUpAnswerGetsTheIncompletePrefixWhenTheModelForgets(t *testing.T) {
	shop, _, conversationID := runConversationTimeWrapUp(t, "查到了一部分") // 不照提醒写开头
	conversation := getConversation(t, shop, shop.Owner, conversationID)
	if !sameStrings(messageSummary(conversation), []string{"user:查一下", "assistant:" + ai.ConversationIncompletePrefix + "查到了一部分"}) {
		t.Fatalf("conversation = %v, want the prefix added by the run", conversation)
	}
}

func TestStoreRunCompactionLetsTheSameReadRunAgain(t *testing.T) {
	f := newLimitFixture(t)
	probe := &scriptedModel{turns: []ai.Message{finalTurn("好")}}
	runOnce(t, f.shop, f.now, newRunner(f.shop, probe).Run)
	base := messageRunes(probe.messages[0], probe.tools[0])

	id := insertCouponRedemption(t, f.shop, f.now)
	emitCouponEventForTest(t, f.shop, f.now, storeai.EventFollowUpDue, "coupon_redeemed:"+id.String(), id, "{}")
	big := func(turn ai.Message) ai.Message {
		turn.Content = strings.Repeat("甲", 10000)
		return turn
	}
	// 同一个读第 1 次执行、第 2 次返回上次的结果；压缩后旧结果不在模型眼前，第 3 次要重新执行而不是进软收尾。
	turns := []ai.Message{
		big(countTurn(`{"key":"a"}`)),
		withUsage(big(multiTurn(counterCall("r2", "a"))), int64(base+30000), 0, 10),
		multiTurn(counterCall("r3", "a")),
		finalTurn("办完"),
	}
	var mu sync.Mutex
	var regular [][]ai.Message
	model := aitest.Func(func(_ context.Context, messages []ai.Message, _ []ops.Tool) (ai.Message, error) {
		mu.Lock()
		defer mu.Unlock()
		if isSummaryRequest(messages) {
			return finalTurn("摘要"), nil
		}
		regular = append(regular, append([]ai.Message(nil), messages...))
		return turns[len(regular)-1], nil
	})
	runner := newRunner(f.shop, model)
	runner.Compaction = ai.CompactConfig{Window: base + 26000, Reserve: 1000, KeepRecent: 12000}
	runOnce(t, f.shop, f.now, runner.Run)

	if f.counter.Load() != 2 {
		t.Fatalf("tool ran %d times, want 2 (the third read after the compaction runs again)", f.counter.Load())
	}
	sessions := allSessions(t, f.shop, storeInbox(t, f.shop).ID)
	if sessions[len(sessions)-1].EndReason == nil || *sessions[len(sessions)-1].EndReason != storeai.EndNatural {
		t.Fatalf("sessions = %+v, want the run to end naturally, not in a loop wrap-up", sessions)
	}
}

// wrapUpVerifyRun 让门店运行第 1 次模型调用后离期限只剩 left（进软收尾），再 finish(closed)，核对模型照 replies 回复。
func wrapUpVerifyRun(t *testing.T, left time.Duration, replies ...verifyReply) (shop *optest.Shop, main *scriptedModel, verifier *verifierModel) {
	t.Helper()
	shop = open(t)
	now := at("2026-11-27", 10, 0)
	id := insertCouponRedemption(t, shop, now)
	emitCouponEventForTest(t, shop, now, storeai.EventFollowUpDue, "coupon_linked:"+id.String(), id, "{}")
	clock := &offsetClock{}
	main = &scriptedModel{turns: []ai.Message{
		planTurn("p1", planStep("查券", "done"), planStep("通知员工", "pending")),
		finishClosed("f1"),
	}}
	verifier = &verifierModel{replies: replies}
	runner := newRunner(shop, afterCall(main, func(call int) {
		if call == 1 {
			clock.jumpToDeadline(left)
		}
	}))
	runner.Clock = clock.now
	runner.Classifier = func() ai.Model { return verifier }
	runOnce(t, shop, now, runner.Run)
	return shop, main, verifier
}

func TestWrapUpVerificationRejectReleasesTheRunAsWaitingNotAsAFailure(t *testing.T) {
	shop, main, verifier := wrapUpVerifyRun(t, 30*time.Second, verdict(false, "缺通知"))
	if main.callCount() != 2 || verifier.calls() != 1 {
		t.Fatalf("main calls = %d, verifier calls = %d, want no second round after the reject", main.callCount(), verifier.calls())
	}
	inbox := storeInbox(t, shop)
	events, sessions := allEvents(t, shop, inbox.ID), allSessions(t, shop, inbox.ID)
	if len(events) != 1 || events[0].Status != "done" {
		t.Fatalf("events = %+v, want done: a wrap-up that is still unfinished is not a failure", events)
	}
	if bodies := failureRows(t, shop, shop.Res.OwnerID); len(bodies) != 0 {
		t.Fatalf("failure reminders = %v", bodies)
	}
	if sessions[0].Status != "waiting" || sessions[0].WaitingFor == nil || !strings.Contains(*sessions[0].WaitingFor, "收尾核对没通过：缺通知") {
		t.Fatalf("session = %+v, want waiting with what the verification found missing", sessions[0])
	}
	if sessions[0].EndReason == nil || *sessions[0].EndReason != storeai.EndWrapUpTime {
		t.Fatalf("end reason = %v", sessions[0].EndReason)
	}
}

func TestWrapUpVerificationIsSkippedWhenTheRunHasTooLittleTimeLeft(t *testing.T) {
	shop, main, verifier := wrapUpVerifyRun(t, 15*time.Second)
	if main.callCount() != 2 || verifier.calls() != 0 {
		t.Fatalf("main calls = %d, verifier calls = %d, want the verification skipped", main.callCount(), verifier.calls())
	}
	sessions := allSessions(t, shop, storeInbox(t, shop).ID)
	if sessions[0].Status != "closed" {
		t.Fatalf("session = %+v, want the finish let through", sessions[0])
	}
}
