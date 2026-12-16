package ai_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ai/aitest"
	"github.com/wzhlinhai/salon/backend/internal/ops"
)

// 这个文件测运行护栏（ai.Guard）本身和它在 delegate 里的作用：重复查询、打转、时间和预算、子运行的期限和花费。

func guardCall(name, args string) ai.ToolCall {
	return ai.ToolCall{ID: name + args, Name: name, Arguments: args}
}

func readOnlyGuard(cfg ai.GuardConfig) *ai.Guard {
	cfg.ReadOnly = func(name string) bool { return strings.HasPrefix(name, "get_") }
	return ai.NewGuard(cfg)
}

func okResult(text string) *ai.ToolResult { return &ai.ToolResult{Text: text} }

func TestGuardRepeatedReadReturnsTheEarlierResultAndTheThirdEntersWrapUp(t *testing.T) {
	g := readOnlyGuard(ai.GuardConfig{})
	call := guardCall("get_stats", `{"n":1}`)
	if _, replay := g.BeforeCall(call); replay {
		t.Fatal("the first call must run")
	}
	g.AfterCall(call, okResult("甲"))
	text, replay := g.BeforeCall(call)
	if !replay || text != "甲"+ai.RepeatedReadNotice || g.Reason() != "" {
		t.Fatalf("second call = %q replay=%v reason=%q, want the cached result and no wrap-up yet", text, replay, g.Reason())
	}
	if _, replay = g.BeforeCall(call); !replay || g.Reason() != ai.WrapUpLoop {
		t.Fatalf("third call replay=%v reason=%q, want wrap-up loop", replay, g.Reason())
	}
}

func TestGuardFailedReadIsRunAgain(t *testing.T) {
	g := readOnlyGuard(ai.GuardConfig{})
	call := guardCall("get_stats", `{"n":1}`)
	g.BeforeCall(call)
	g.AfterCall(call, &ai.ToolResult{Err: context.DeadlineExceeded})
	if _, replay := g.BeforeCall(call); replay {
		t.Fatal("a failed read has no result to return: run it again")
	}
}

func TestGuardOnlyReadsAreCachedAndAWriteMakesTheCacheStale(t *testing.T) {
	g := readOnlyGuard(ai.GuardConfig{})
	read, write := guardCall("get_stats", `{}`), guardCall("save_note", `{"a":1}`)
	g.BeforeCall(read)
	g.AfterCall(read, okResult("旧"))
	g.BeforeCall(write)
	g.AfterCall(write, okResult("写了"))
	if text, replay := g.BeforeCall(read); replay || text != "" {
		t.Fatalf("read after a write = %q replay=%v, want it to run again", text, replay)
	}
	g.AfterCall(read, okResult("新"))
	// 写调用本身从不缓存：重复多次也不返回旧结果。
	for range 3 {
		if _, replay := g.BeforeCall(write); replay {
			t.Fatal("a write call must never be answered from the cache")
		}
		g.AfterCall(write, okResult("写了"))
	}
}

func TestGuardFailedWriteKeepsTheCache(t *testing.T) {
	g := readOnlyGuard(ai.GuardConfig{})
	read, write := guardCall("get_stats", `{}`), guardCall("save_note", `{}`)
	g.BeforeCall(read)
	g.AfterCall(read, okResult("旧"))
	g.AfterCall(write, &ai.ToolResult{Err: context.Canceled})
	if _, replay := g.BeforeCall(read); !replay {
		t.Fatal("a failed write changed nothing: the cached read stays valid")
	}
}

func TestGuardCycleDetection(t *testing.T) {
	a, b, c := guardCall("get_a", `{}`), guardCall("get_b", `{}`), guardCall("get_c", `{}`)
	cases := []struct {
		name  string
		calls []ai.ToolCall
		want  string
	}{
		{"period two", []ai.ToolCall{a, b, a, b}, ai.WrapUpLoop},
		{"period three", []ai.ToolCall{a, b, c, a, b, c}, ai.WrapUpLoop},
		{"cycle after other calls", []ai.ToolCall{c, a, b, a, b}, ai.WrapUpLoop},
		{"all different", []ai.ToolCall{a, b, c, guardCall("get_d", `{}`)}, ""},
		{"almost a cycle", []ai.ToolCall{a, b, a, c}, ""},
		{"only three calls", []ai.ToolCall{a, b, a}, ""},
		// 同一个调用连着来不是来回打转（写操作的连续重复归另一条规则管）。
		{"one write call four times", []ai.ToolCall{guardCall("save_a", `{}`), guardCall("save_a", `{}`), guardCall("save_a", `{}`), guardCall("save_a", `{}`)}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := readOnlyGuard(ai.GuardConfig{})
			for _, call := range tc.calls {
				g.BeforeCall(call)
			}
			if g.Reason() != tc.want {
				t.Fatalf("reason = %q, want %q", g.Reason(), tc.want)
			}
		})
	}
}

func TestGuardCycleDetectionAlsoSeesWriteCalls(t *testing.T) {
	g := readOnlyGuard(ai.GuardConfig{})
	a, b := guardCall("save_a", `{}`), guardCall("save_b", `{}`)
	for _, call := range []ai.ToolCall{a, b, a, b} {
		g.BeforeCall(call)
	}
	if g.Reason() != ai.WrapUpLoop {
		t.Fatalf("reason = %q, want loop", g.Reason())
	}
}

func TestGuardTimeWrapUpUsesTheContextDeadlineAndTheClock(t *testing.T) {
	now := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	ctx, cancel := context.WithDeadline(context.Background(), now.Add(2*time.Minute))
	defer cancel()
	g := readOnlyGuard(ai.GuardConfig{Margin: time.Minute, Clock: clock})
	if reason := g.Check(ctx); reason != "" {
		t.Fatalf("with 2 minutes left reason = %q", reason)
	}
	now = now.Add(time.Minute + time.Second)
	if reason := g.Check(ctx); reason != ai.WrapUpTime {
		t.Fatalf("with 59 seconds left reason = %q, want time", reason)
	}
	// 没有期限的 ctx 不按时间收尾；余量为 0 也不收尾。
	if reason := readOnlyGuard(ai.GuardConfig{Margin: time.Minute, Clock: clock}).Check(context.Background()); reason != "" {
		t.Fatalf("no deadline reason = %q", reason)
	}
	if reason := readOnlyGuard(ai.GuardConfig{Clock: clock}).Check(ctx); reason != "" {
		t.Fatalf("no margin reason = %q", reason)
	}
}

func usageOf(input int64) *ai.Usage { return &ai.Usage{InputTokens: &input} }

func TestGuardBudgetWrapUpCountsPricedCallsOnly(t *testing.T) {
	cost := func(model string, usage *ai.Usage) (int64, bool) {
		if model != "priced" {
			return 0, false
		}
		return *usage.InputTokens, true
	}
	g := readOnlyGuard(ai.GuardConfig{Budget: 100, Cost: cost})
	record := g.Recorder(nil)
	record(context.Background(), ai.ModelCall{Model: "unpriced", OK: true, Usage: usageOf(1000)})
	record(context.Background(), ai.ModelCall{Model: "priced", OK: false, Usage: usageOf(1000)})
	record(context.Background(), ai.ModelCall{Model: "priced", OK: true})
	if g.Spent() != 0 || g.Check(context.Background()) != "" {
		t.Fatalf("spent = %d reason = %q, unpriced, failed and usage-less calls cost nothing", g.Spent(), g.Reason())
	}
	record(context.Background(), ai.ModelCall{Model: "priced", OK: true, Usage: usageOf(60)})
	if g.Check(context.Background()) != "" {
		t.Fatal("60 of 100 must not wrap up")
	}
	record(context.Background(), ai.ModelCall{Model: "priced", OK: true, Usage: usageOf(40)})
	if g.Check(context.Background()) != ai.WrapUpBudget || g.Spent() != 100 {
		t.Fatalf("spent = %d reason = %q, want wrap-up budget at exactly the budget", g.Spent(), g.Reason())
	}
}

func TestGuardWithoutPriceNeverChecksTheBudget(t *testing.T) {
	g := readOnlyGuard(ai.GuardConfig{Budget: 1})
	g.Recorder(func(context.Context, ai.ModelCall) {})(context.Background(), ai.ModelCall{Model: "any", OK: true, Usage: usageOf(1_000_000)})
	if g.Check(context.Background()) != "" {
		t.Fatal("no Cost function: the budget cannot be checked")
	}
}

func TestGuardRecorderPassesCallsOnToTheNextRecorder(t *testing.T) {
	var seen []ai.ModelCall
	g := readOnlyGuard(ai.GuardConfig{Budget: 100, Cost: func(string, *ai.Usage) (int64, bool) { return 1, true }})
	g.Recorder(func(_ context.Context, call ai.ModelCall) { seen = append(seen, call) })(context.Background(), ai.ModelCall{Model: "m", OK: true, Usage: usageOf(1)})
	if len(seen) != 1 || g.Spent() != 1 {
		t.Fatalf("seen = %d spent = %d", len(seen), g.Spent())
	}
}

func TestGuardNoticeComesOncePerWrapUp(t *testing.T) {
	g := readOnlyGuard(ai.GuardConfig{})
	if _, ok := g.Notice(ai.WrapUpReasonText); ok {
		t.Fatal("no notice before the wrap-up")
	}
	g.Enter(ai.WrapUpBudget)
	g.Enter(ai.WrapUpTime) // 第一个原因保留
	text, ok := g.Notice(ai.WrapUpReasonText)
	if !ok || text != ai.WrapUpReasonText(ai.WrapUpBudget) || g.Reason() != ai.WrapUpBudget {
		t.Fatalf("notice = %q ok=%v reason=%q", text, ok, g.Reason())
	}
	if _, ok := g.Notice(ai.WrapUpReasonText); ok {
		t.Fatal("the notice must come only once")
	}
}

func TestGuardResetClearsTheCacheAfterCompaction(t *testing.T) {
	g := readOnlyGuard(ai.GuardConfig{})
	call := guardCall("get_stats", `{}`)
	g.BeforeCall(call)
	g.AfterCall(call, okResult("甲"))
	g.Reset()
	if _, replay := g.BeforeCall(call); replay {
		t.Fatal("after Reset the earlier result is no longer in front of the model: run it again")
	}
}

func TestNilGuardIsHarmless(t *testing.T) {
	var g *ai.Guard
	call := guardCall("get_stats", `{}`)
	if text, replay := g.BeforeCall(call); replay || text != "" {
		t.Fatal("nil guard must not replay")
	}
	g.AfterCall(call, okResult("x"))
	g.Enter(ai.WrapUpLoop)
	g.Reset()
	if g.Reason() != "" || g.Check(context.Background()) != "" || g.Spent() != 0 || g.Margin() != 0 {
		t.Fatal("nil guard must report nothing")
	}
	record := g.Recorder(nil)
	if record != nil {
		t.Fatal("nil guard returns the next recorder unchanged")
	}
}

func TestEndingFilterKeepsOnlyNamedToolsInOrder(t *testing.T) {
	tools := []ops.Tool{{Name: "get_a"}, {Name: "finish"}, {Name: "get_b"}, {Name: "hand_over"}}
	got := ai.EndingFilter(tools, map[string]bool{"finish": true, "hand_over": true})
	if len(got) != 2 || got[0].Name != "finish" || got[1].Name != "hand_over" {
		t.Fatalf("filtered = %+v", got)
	}
}

func TestWrapUpTextsNameTheReason(t *testing.T) {
	for reason, want := range map[string]string{ai.WrapUpTime: "时间快到了", ai.WrapUpLoop: "打转", ai.WrapUpBudget: "预算"} {
		if got := ai.WrapUpReasonText(reason); !strings.Contains(got, want) {
			t.Fatalf("reason text for %s = %q", reason, got)
		}
	}
	notice := ai.ConversationWrapUpNotice(ai.WrapUpLoop)
	if !strings.HasPrefix(notice, ai.NoticePrefix) || !strings.Contains(notice, ai.ConversationIncompletePrefix) || !strings.Contains(notice, "不要再调工具") {
		t.Fatalf("conversation notice = %q", notice)
	}
}

// 以下是 delegate 里的护栏：子运行的期限让出父运行的收尾余量、父运行进了软收尾就不再派、子运行的花费算进父运行。

func TestDelegateSubRunDeadlineLeavesTheParentItsMargin(t *testing.T) {
	parent := script(delegateCall("d1", "查"), assistant("好"))
	var left time.Duration
	child := &aitest.Model{Handler: func(ctx context.Context, _ int, _ []ai.Message, _ []ops.Tool) (ai.Message, error) {
		deadline, _ := ctx.Deadline()
		left = time.Until(deadline)
		return assistant("查完了"), nil
	}}
	rig := newRig(parent, child)
	rig.delegate.Parent = ai.NewGuard(ai.GuardConfig{Margin: 10 * time.Second})
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if _, err := rig.loop().Run(ctx, []ai.Message{{Role: ai.RoleUser, Content: "问"}}); err != nil {
		t.Fatal(err)
	}
	if left <= 0 || left > 20*time.Second {
		t.Fatalf("sub run had %v left, want at most the parent's remaining time minus its 10s margin", left)
	}
}

func TestDelegateIsRejectedWithinTheParentsMarginOfTheDeadline(t *testing.T) {
	parent := script(delegateCall("d1", "查"), assistant("好"))
	child := script(assistant("不应到这里"))
	rig := newRig(parent, child)
	rig.delegate.Parent = ai.NewGuard(ai.GuardConfig{Margin: time.Minute})
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if _, err := rig.loop().Run(ctx, []ai.Message{{Role: ai.RoleUser, Content: "问"}}); err != nil {
		t.Fatal(err)
	}
	if child.Calls() != 0 {
		t.Fatalf("sub run model calls = %d, want it not to start", child.Calls())
	}
	if got := rig.results[0]; got.Err == nil || got.Err.Error() != "已经在收尾，不再派子运行" {
		t.Fatalf("delegate result = %+v", got)
	}
}

func TestDelegateIsRejectedOnceTheParentIsWrappingUp(t *testing.T) {
	parent := script(delegateCall("d1", "查"), assistant("好"))
	child := script(assistant("不应到这里"))
	rig := newRig(parent, child)
	rig.delegate.Parent = ai.NewGuard(ai.GuardConfig{})
	rig.delegate.Parent.Enter(ai.WrapUpLoop)
	rig.run(t)
	if child.Calls() != 0 {
		t.Fatalf("sub run model calls = %d", child.Calls())
	}
	got := rig.results[0]
	var rule *ops.RuleError
	if got.Err == nil || got.Err.Error() != "已经在收尾，不再派子运行" || got.Text != "已经在收尾，不再派子运行" || !asRule(got.Err, &rule) {
		t.Fatalf("delegate result = %+v, want a rule error saying the run is wrapping up", got)
	}
}

func asRule(err error, target **ops.RuleError) bool {
	rule, ok := err.(*ops.RuleError)
	*target = rule
	return ok
}

func TestDelegateSubRunCostCountsTowardTheParentAndTheSubRunBudget(t *testing.T) {
	cost := func(string, *ai.Usage) (int64, bool) { return 60, true }
	parentGuard := ai.NewGuard(ai.GuardConfig{Budget: 100, Cost: cost})
	parent := script(delegateCall("d1", "查"), assistant("好"))
	child := &aitest.Model{Handler: func(_ context.Context, call int, messages []ai.Message, _ []ops.Tool) (ai.Message, error) {
		// 每次调用花 60：第一次后超过子运行预算 50，子运行收尾给结论。
		message := assistant("结论")
		if call == 1 {
			message = statsCall("c1", 1)
		}
		message.Usage = usageOf(1)
		return message, nil
	}}
	rig := newRig(parent, child)
	rig.delegate.Parent = parentGuard
	rig.delegate.Budget = ai.GuardConfig{Budget: 50, Cost: cost}
	loop := rig.loop()
	loop.Record = parentGuard.Recorder(loop.Record)
	history, err := loop.Run(t.Context(), []ai.Message{{Role: ai.RoleUser, Content: "问"}})
	if err != nil {
		t.Fatal(err)
	}
	if child.Calls() != 2 {
		t.Fatalf("sub run model calls = %d, want 2 (one tool round, then the conclusion once its own budget was used up)", child.Calls())
	}
	if want := ai.IncompletePrefix + "结论"; history[2].Content != want {
		t.Fatalf("conclusion = %q, want %q", history[2].Content, want)
	}
	// 子运行的两次调用（每次 60）都算进了父运行；父运行自己的调用没带用量。
	if parentGuard.Spent() != 120 || parentGuard.Check(context.Background()) != ai.WrapUpBudget {
		t.Fatalf("parent spent = %d reason = %q, want the sub run's cost counted", parentGuard.Spent(), parentGuard.Reason())
	}
}

func TestDelegateSubRunReadRepeatsReturnTheEarlierResult(t *testing.T) {
	parent := script(delegateCall("d1", "查"), assistant("好"))
	child := &aitest.Model{Handler: func(_ context.Context, call int, _ []ai.Message, _ []ops.Tool) (ai.Message, error) {
		if call <= 2 {
			return statsCall("c"+string(rune('0'+call)), 7), nil
		}
		return assistant("查完了"), nil
	}}
	rig := newRig(parent, child)
	history := rig.run(t)
	if len(rig.executed) != 1 {
		t.Fatalf("executed = %v, want the repeat answered from the earlier result", rig.executed)
	}
	var sentToChild []string
	for _, message := range child.Request(3).Messages {
		if message.Role == ai.RoleTool {
			sentToChild = append(sentToChild, message.Content)
		}
	}
	raw, _ := json.Marshal("统计数据")
	if len(sentToChild) != 2 || sentToChild[1] != string(raw)+ai.RepeatedReadNotice {
		t.Fatalf("tool results seen by the sub run = %v", sentToChild)
	}
	if history[2].Content != "查完了" {
		t.Fatalf("conclusion = %q, a single repeat is not incomplete", history[2].Content)
	}
}

// 以下是第二轮修复：压缩后重置、剩余时间不足不开行、收尾调用受父运行约束、子运行同批调用、写调用清掉打转序列。

func TestLoopTellsTheCallerWhenCompactionSucceeds(t *testing.T) {
	g := readOnlyGuard(ai.GuardConfig{})
	call := guardCall("get_stats", `{"n":1}`)
	g.BeforeCall(call)
	g.AfterCall(call, okResult("甲"))
	g.BeforeCall(call)
	model := script(
		ai.Message{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{{ID: "k1", Name: ai.CompactToolName, Arguments: `{}`}}},
		assistant("摘要"), // 压缩摘要
		assistant("好"),
	)
	compacted := 0
	loop := &ai.Loop{
		Model: model, Tools: ai.LoopTools, System: ai.Message{Role: ai.RoleSystem, Content: "说明"},
		OnCompacted: func() { compacted++; g.Reset() },
		Execute:     func(context.Context, ai.ToolCall) (json.RawMessage, error) { return nil, nil },
	}
	history := []ai.Message{{Role: ai.RoleUser, Content: "一"}, {Role: ai.RoleAssistant, Content: "二"}, {Role: ai.RoleUser, Content: "三"}, {Role: ai.RoleAssistant, Content: "四"}, {Role: ai.RoleUser, Content: "问"}}
	if _, err := loop.Run(t.Context(), history); err != nil {
		t.Fatal(err)
	}
	if compacted != 1 {
		t.Fatalf("OnCompacted calls = %d, want 1 after the compaction", compacted)
	}
	if text, replay := g.BeforeCall(call); replay || g.Reason() != "" {
		t.Fatalf("after compaction the same read must run again without entering wrap-up (replay=%v reason=%q text=%q)", replay, g.Reason(), text)
	}
}

func TestDelegateDoesNotOpenARowWhenTheParentHasTooLittleTimeLeft(t *testing.T) {
	parent := script(delegateCall("d1", "查"), assistant("好"))
	child := script(assistant("不应到这里"))
	rig := newRig(parent, child)
	store := newMemStore()
	rig.delegate.Store = store
	rig.delegate.Parent = ai.NewGuard(ai.GuardConfig{Margin: 10 * time.Second})
	// 剩余 20 秒，减去余量只剩 10 秒，不到 MinSubRunTime。
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	if _, err := rig.loop().Run(ctx, []ai.Message{{Role: ai.RoleUser, Content: "问"}}); err != nil {
		t.Fatal(err)
	}
	if len(store.opens) != 0 || len(store.rows) != 0 || child.Calls() != 0 {
		t.Fatalf("opens=%v rows=%d child calls=%d, want no row and no sub run", store.opens, len(store.rows), child.Calls())
	}
	if got := rig.results[0]; got.Err == nil || got.Err.Error() != "已经在收尾，不再派子运行" {
		t.Fatalf("delegate result = %+v", got)
	}
}

func TestResumeReturnsAFinishedSubRunEvenWhenTheParentIsWrappingUp(t *testing.T) {
	parent := script(assistant("收到"))
	rig := newRig(parent, script())
	store := newMemStore()
	store.rows["d1"] = &ai.SubRun{ID: uuid.New(), Task: "查本月", Done: true, Conclusion: "已有结论"}
	rig.delegate.Store = store
	rig.delegate.Parent = ai.NewGuard(ai.GuardConfig{})
	rig.delegate.Parent.Enter(ai.WrapUpTime)
	history, err := rig.loop().Run(t.Context(), ai.CompleteInterruptedCalls(resumedHistory()))
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, message := range history {
		found = found || (message.ToolCallID == "d1" && message.Content == "已有结论")
	}
	if !found {
		t.Fatalf("history = %+v, want the stored conclusion", history)
	}
}

func TestResumeMarksAnUnfinishedSubRunFailedWhenTheParentIsWrappingUp(t *testing.T) {
	parent := script(assistant("收到"))
	child := script()
	rig := newRig(parent, child)
	store := newMemStore()
	id := uuid.New()
	store.rows["d1"] = &ai.SubRun{ID: id, Task: "查本月", Messages: []ai.Message{{Role: ai.RoleUser, Content: "查本月"}}}
	rig.delegate.Store = store
	rig.delegate.Parent = ai.NewGuard(ai.GuardConfig{})
	rig.delegate.Parent.Enter(ai.WrapUpTime)
	if _, err := rig.loop().Run(t.Context(), ai.CompleteInterruptedCalls(resumedHistory())); err != nil {
		t.Fatal(err)
	}
	if child.Calls() != 0 || !slices.Equal(store.saves, []string{"failed"}) {
		t.Fatalf("child calls=%d saves=%v, want no run and the row marked failed", child.Calls(), store.saves)
	}
}

func TestDelegateWrapUpCallIsSkippedWhenTheParentHasNoTimeForIt(t *testing.T) {
	parent := script(delegateCall("d1", "查"), assistant("好"))
	var offset atomic.Int64
	child := &aitest.Model{Handler: func(ctx context.Context, call int, _ []ai.Message, _ []ops.Tool) (ai.Message, error) {
		if call == 1 {
			return statsCall("c1", 1), nil
		}
		// 子运行查了很久：父运行剩余只比余量多 1 秒，收尾调用不该再发。
		offset.Store(int64(19 * time.Second))
		<-ctx.Done()
		return ai.Message{}, ctx.Err()
	}}
	rig := newRig(parent, child)
	rig.delegate.Parent = ai.NewGuard(ai.GuardConfig{
		Margin: 10 * time.Second,
		Clock:  func() time.Time { return time.Now().Add(time.Duration(offset.Load())) },
	})
	rig.delegate.Timeout = 50 * time.Millisecond
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	history, err := rig.loop().Run(ctx, []ai.Message{{Role: ai.RoleUser, Content: "问"}})
	if err != nil {
		t.Fatal(err)
	}
	if child.Calls() != 2 {
		t.Fatalf("sub run model calls = %d, want 2 (no wrap-up call)", child.Calls())
	}
	if got := history[2].Content; !strings.HasPrefix(got, ai.IncompletePrefix) {
		t.Fatalf("conclusion = %q, want it marked incomplete", got)
	}
}

func TestDelegateSubRunStopsTheRestOfABatchOnceItWrapsUp(t *testing.T) {
	parent := script(delegateCall("d1", "查"), assistant("好"))
	same := statsCall("c1", 7).ToolCalls[0]
	other := statsCall("c9", 9).ToolCalls[0]
	same2, same3 := same, same
	same2.ID, same3.ID = "c2", "c3"
	child := &aitest.Model{Handler: func(_ context.Context, call int, _ []ai.Message, _ []ops.Tool) (ai.Message, error) {
		switch call {
		case 1:
			return statsCall("c0", 7), nil
		case 2:
			// 同一批：第 2 次重复（返回上次的结果）、第 3 次重复（进收尾）、再后面一个不同的调用不该执行。
			return ai.Message{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{same2, same3, other}}, nil
		}
		return assistant("查完了"), nil
	}}
	rig := newRig(parent, child)
	rig.run(t)
	for _, executed := range rig.executed {
		if strings.Contains(executed, `"n":9`) {
			t.Fatalf("executed = %v, the call after the wrap-up trigger in the same batch must not run", rig.executed)
		}
	}
}

func TestGuardASuccessfulWriteClearsTheCycleHistory(t *testing.T) {
	g := ai.NewGuard(ai.GuardConfig{ReadOnly: func(name string) bool { return strings.HasPrefix(name, "get_") }})
	read := guardCall("get_stats", `{}`)
	write := guardCall("set_x", `{"v":1}`)
	for i := 0; i < 4; i++ {
		g.BeforeCall(read)
		g.AfterCall(read, okResult("读"))
		g.BeforeCall(write)
		g.AfterCall(write, okResult("写"))
	}
	if g.Reason() != "" {
		t.Fatalf("reason = %q, a successful write changes the data so read-write alternation is not a cycle", g.Reason())
	}
}
