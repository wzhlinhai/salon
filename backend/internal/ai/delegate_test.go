package ai_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ops"
)

// funcModel 把函数当模型用：call 从 1 数起，messages 是这次发给模型的全部消息，tools 是这次的工具列表。
type funcModel struct {
	mu    sync.Mutex
	calls int
	sent  [][]ai.Message
	tools [][]ops.Tool
	reply func(ctx context.Context, call int, messages []ai.Message) (ai.Message, error)
}

func (m *funcModel) Chat(ctx context.Context, messages []ai.Message, tools []ops.Tool) (ai.Message, error) {
	m.mu.Lock()
	m.calls++
	call := m.calls
	m.sent = append(m.sent, slices.Clone(messages))
	m.tools = append(m.tools, slices.Clone(tools))
	m.mu.Unlock()
	return m.reply(ctx, call, messages)
}

func (m *funcModel) callCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.calls
}

func (m *funcModel) request(call int) []ai.Message {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sent[call-1]
}

func (m *funcModel) toolList(call int) []ops.Tool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.tools[call-1]
}

func script(turns ...ai.Message) *funcModel {
	return &funcModel{reply: func(_ context.Context, call int, _ []ai.Message) (ai.Message, error) {
		if call > len(turns) {
			return ai.Message{}, fmt.Errorf("unexpected model call %d", call)
		}
		return turns[call-1], nil
	}}
}

func delegateCall(id, task string) ai.Message {
	raw, _ := json.Marshal(map[string]string{"task": task})
	return toolCall(id, ai.DelegateName, string(raw))
}

func statsCall(id string, n int) ai.Message {
	return toolCall(id, "get_stats", fmt.Sprintf(`{"n":%d}`, n))
}

// memStore 是放在内存里的 SubRunStore：按父调用编号存子运行，记下每次 Save。
type memStore struct {
	mu    sync.Mutex
	rows  map[string]*ai.SubRun
	saves []string
	opens []string
}

func newMemStore() *memStore { return &memStore{rows: map[string]*ai.SubRun{}} }

func (s *memStore) Open(_ context.Context, parentToolCallID, task string) (ai.SubRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.opens = append(s.opens, parentToolCallID)
	if row, ok := s.rows[parentToolCallID]; ok {
		return *row, nil
	}
	row := &ai.SubRun{ID: uuid.New(), Task: task}
	s.rows[parentToolCallID] = row
	return *row, nil
}

func (s *memStore) Find(_ context.Context, parentToolCallID string) (ai.SubRun, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if row, ok := s.rows[parentToolCallID]; ok {
		return *row, true, nil
	}
	return ai.SubRun{}, false, nil
}

func (s *memStore) Save(_ context.Context, id uuid.UUID, messages []ai.Message, status, conclusion string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, row := range s.rows {
		if row.ID == id {
			row.Messages, row.Done, row.Conclusion = slices.Clone(messages), status == "done", conclusion
		}
	}
	s.saves = append(s.saves, status)
	return nil
}

// delegateRig 是 delegate 单元测试的公共装置：父模型、子模型、子运行里真正执行的只读工具。
type delegateRig struct {
	parent, child *funcModel
	executed      []string
	delegate      *ai.Delegate
	results       []ai.ToolResult
	records       []ai.ModelCall
}

func newRig(parent, child *funcModel) *delegateRig {
	rig := &delegateRig{parent: parent, child: child}
	rig.delegate = &ai.Delegate{
		Model: child, System: "子运行说明",
		Tools: append([]ops.Tool{{Name: "get_stats"}, ai.LoadSkillTool}, ai.LoopTools...),
		Execute: func(_ context.Context, call ai.ToolCall) (json.RawMessage, error) {
			rig.executed = append(rig.executed, call.Name+call.Arguments)
			return json.RawMessage(`"统计数据"`), nil
		},
	}
	return rig
}

func (r *delegateRig) loop() *ai.Loop {
	return &ai.Loop{
		Model: r.parent, System: ai.Message{Role: ai.RoleSystem, Content: "父运行说明"},
		Tools:    append([]ops.Tool{ai.DelegateTool, ai.LoadSkillTool}, ai.LoopTools...),
		Delegate: r.delegate,
		Meta:     ai.ModelCall{RunKind: ai.RunKindChat},
		Record:   func(_ context.Context, call ai.ModelCall) { r.records = append(r.records, call) },
		Execute:  func(context.Context, ai.ToolCall) (json.RawMessage, error) { return nil, errors.New("parent execute") },
		Hooks: ai.Hooks{AfterTool: func(_ context.Context, _ ai.ToolCall, result *ai.ToolResult) {
			r.results = append(r.results, *result)
		}},
	}
}

func (r *delegateRig) run(t *testing.T) []ai.Message {
	t.Helper()
	history, err := r.loop().Run(t.Context(), []ai.Message{{Role: ai.RoleUser, Content: "这个月业绩掉了多少"}})
	if err != nil {
		t.Fatal(err)
	}
	return history
}

func TestDelegateParentHistoryHoldsOnlyTheConclusion(t *testing.T) {
	parent := script(delegateCall("d1", "查本月和上月业绩，按项目比较"), assistant("掉了一成"))
	child := script(statsCall("c1", 1), assistant("本月比上月少 12%，主要是烫发。"))
	rig := newRig(parent, child)
	history := rig.run(t)

	var roles []string
	for _, message := range history {
		roles = append(roles, message.Role)
	}
	if !slices.Equal(roles, []string{ai.RoleUser, ai.RoleAssistant, ai.RoleTool, ai.RoleAssistant}) {
		t.Fatalf("parent history roles = %v", roles)
	}
	if history[2].Content != "本月比上月少 12%，主要是烫发。" || history[2].ToolCallID != "d1" {
		t.Fatalf("delegate result = %+v", history[2])
	}
	for _, message := range history {
		if strings.Contains(message.Content, "统计数据") || message.ToolCallID == "c1" {
			t.Fatalf("parent history holds sub run internals: %+v", message)
		}
	}
	first := child.request(1)
	if first[0].Role != ai.RoleSystem || first[0].Content != "子运行说明" || len(first) != 2 || first[1].Role != ai.RoleUser || first[1].Content != "查本月和上月业绩，按项目比较" {
		t.Fatalf("sub run first request = %+v, want system plus the task only", first)
	}
	if !slices.Equal(rig.executed, []string{`get_stats{"n":1}`}) {
		t.Fatalf("executed = %v", rig.executed)
	}
}

func TestDelegateSubRunToolsAreReadToolsPlusLoopTools(t *testing.T) {
	parent := script(delegateCall("d1", "查一下"), assistant("好"))
	child := script(toolCall("c1", "compose_draft", `{}`), toolCall("c2", ai.DelegateName, `{"task":"再派"}`), assistant("查完了"))
	rig := newRig(parent, child)
	rig.delegate.Tools = append([]ops.Tool{{Name: "get_stats"}, ai.LoadSkillTool}, ai.LoopTools...)
	rig.run(t)

	want := []string{"get_stats", ai.LoadSkillName, ai.ReadToolResultName, ai.CompactToolName}
	if got := toolNames(child.toolList(1)); !slices.Equal(got, want) {
		t.Fatalf("sub run tools = %v, want %v", got, want)
	}
	if len(rig.executed) != 0 {
		t.Fatalf("names outside the sub run tool list reached Execute: %v", rig.executed)
	}
	reply := child.request(3)
	rejected := []string{reply[3].Content, reply[5].Content}
	if rejected[0] != "工具不存在或不可用：compose_draft" || rejected[1] != "工具不存在或不可用：delegate" {
		t.Fatalf("rejections = %v", rejected)
	}
}

func TestDelegateAllowsThreeSubRunsPerRun(t *testing.T) {
	parent := script(delegateCall("d1", "一"), delegateCall("d2", "二"), delegateCall("d3", "三"), delegateCall("d4", "四"), assistant("完"))
	child := script(assistant("甲"), assistant("乙"), assistant("丙"))
	rig := newRig(parent, child)
	history := rig.run(t)

	if child.callCount() != ai.MaxSubRuns {
		t.Fatalf("sub run model calls = %d, want %d", child.callCount(), ai.MaxSubRuns)
	}
	fourth := rig.results[3]
	if want := "一次最多派 3 个子运行"; fourth.Err == nil || fourth.Err.Error() != want || fourth.Text != want {
		t.Fatalf("4th delegate = %+v, want rule error %q", fourth, want)
	}
	var rule *ops.RuleError
	if !errors.As(fourth.Err, &rule) {
		t.Fatalf("4th delegate error %T is not a rule error", fourth.Err)
	}
	if history[len(history)-1].Content != "完" {
		t.Fatal("parent did not continue after the rejected delegate")
	}
}

func TestDelegateStopsAfterEightToolRoundsAndMarksIncomplete(t *testing.T) {
	parent := script(delegateCall("d1", "查"), assistant("好"))
	child := &funcModel{reply: func(_ context.Context, call int, messages []ai.Message) (ai.Message, error) {
		if last := messages[len(messages)-1]; last.Role == ai.RoleUser && strings.Contains(last.Content, "已到查询上限") {
			return assistant("只查到前几个项目：烫发下降最多。"), nil
		}
		return statsCall(fmt.Sprint("c", call), call), nil
	}}
	rig := newRig(parent, child)
	history := rig.run(t)

	if len(rig.executed) != ai.MaxSubRunRounds || child.callCount() != ai.MaxSubRunRounds+1 {
		t.Fatalf("tool rounds = %d, model calls = %d, want %d and %d", len(rig.executed), child.callCount(), ai.MaxSubRunRounds, ai.MaxSubRunRounds+1)
	}
	if got, want := history[2].Content, "没查完：只查到前几个项目：烫发下降最多。"; got != want {
		t.Fatalf("conclusion = %q, want %q", got, want)
	}
}

func TestDelegateRefusesToolCallsAfterTheLimit(t *testing.T) {
	parent := script(delegateCall("d1", "查"), assistant("好"))
	child := &funcModel{reply: func(_ context.Context, call int, _ []ai.Message) (ai.Message, error) {
		return statsCall(fmt.Sprint("c", call), call), nil
	}}
	rig := newRig(parent, child)
	history := rig.run(t)

	if len(rig.executed) != ai.MaxSubRunRounds {
		t.Fatalf("executed = %d calls, want %d (calls after the limit must not run)", len(rig.executed), ai.MaxSubRunRounds)
	}
	if !strings.HasPrefix(history[2].Content, ai.IncompletePrefix) {
		t.Fatalf("conclusion = %q, want the incomplete prefix", history[2].Content)
	}
}

func TestDelegateStopsOnRepeatedCallAndMarksIncomplete(t *testing.T) {
	parent := script(delegateCall("d1", "查"), assistant("好"))
	child := &funcModel{reply: func(_ context.Context, call int, messages []ai.Message) (ai.Message, error) {
		if last := messages[len(messages)-1]; last.Role == ai.RoleUser && strings.Contains(last.Content, "已到查询上限") {
			return assistant("只查到一次。"), nil
		}
		return statsCall(fmt.Sprint("c", call), 7), nil
	}}
	rig := newRig(parent, child)
	history := rig.run(t)

	if len(rig.executed) != 1 {
		t.Fatalf("executed = %v, want the repeated call to be stopped", rig.executed)
	}
	if got, want := history[2].Content, "没查完：只查到一次。"; got != want {
		t.Fatalf("conclusion = %q, want %q", got, want)
	}
	// 同一只读调用到第 3 次就软停：两次重复的调用都不执行，再加一次写结论的调用，共 4 次；不该一直查到轮数上限。
	if child.calls != 4 {
		t.Fatalf("sub-run model calls = %d, want 4 (stopped at the third repeat)", child.calls)
	}
}

func TestDelegateTimeoutHandsBackWhatWasFound(t *testing.T) {
	parent := script(delegateCall("d1", "查"), assistant("好"))
	child := &funcModel{reply: func(ctx context.Context, call int, messages []ai.Message) (ai.Message, error) {
		if last := messages[len(messages)-1]; last.Role == ai.RoleUser && strings.Contains(last.Content, "已到查询上限") {
			return assistant("时间不够，只查到一部分。"), nil
		}
		if call == 1 {
			return statsCall("c1", 1), nil
		}
		<-ctx.Done()
		return ai.Message{}, ctx.Err()
	}}
	rig := newRig(parent, child)
	rig.delegate.Timeout = 30 * time.Millisecond
	history := rig.run(t)

	if got, want := history[2].Content, "没查完：时间不够，只查到一部分。"; got != want {
		t.Fatalf("conclusion = %q, want %q", got, want)
	}
	if len(rig.executed) != 1 {
		t.Fatalf("executed = %v", rig.executed)
	}
}

func TestDelegateConclusionIsCappedAtTwoThousandRunes(t *testing.T) {
	parent := script(delegateCall("d1", "查"), assistant("好"))
	child := script(assistant(strings.Repeat("长", ai.MaxConclusionRunes+1)))
	rig := newRig(parent, child)
	history := rig.run(t)

	if got := utf8.RuneCountInString(history[2].Content); got != ai.MaxConclusionRunes {
		t.Fatalf("conclusion runes = %d, want %d", got, ai.MaxConclusionRunes)
	}
}

func TestDelegateModelErrorIsAToolResultAndParentContinues(t *testing.T) {
	parent := script(delegateCall("d1", "查"), assistant("子运行没成，我自己说一下。"))
	child := &funcModel{reply: func(context.Context, int, []ai.Message) (ai.Message, error) {
		return ai.Message{}, &ai.ModelError{Status: 400}
	}}
	rig := newRig(parent, child)
	history := rig.run(t)

	if got, want := history[2].Content, "子运行失败：model_http_400"; got != want {
		t.Fatalf("delegate result = %q, want %q", got, want)
	}
	if history[len(history)-1].Content != "子运行没成，我自己说一下。" {
		t.Fatalf("parent did not continue: %+v", history[len(history)-1])
	}
}

func TestDelegateStopsWhenParentContextIsCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	started := make(chan struct{})
	var childErr error
	child := &funcModel{reply: func(ctx context.Context, _ int, _ []ai.Message) (ai.Message, error) {
		close(started)
		<-ctx.Done()
		childErr = ctx.Err()
		return ai.Message{}, ctx.Err()
	}}
	parent := &funcModel{reply: func(ctx context.Context, call int, _ []ai.Message) (ai.Message, error) {
		if call == 1 {
			return delegateCall("d1", "查"), nil
		}
		return ai.Message{}, ctx.Err()
	}}
	rig := newRig(parent, child)
	go func() {
		<-started
		cancel()
	}()
	_, err := rig.loop().Run(ctx, []ai.Message{{Role: ai.RoleUser, Content: "问"}})
	if !errors.Is(err, context.Canceled) || !errors.Is(childErr, context.Canceled) {
		t.Fatalf("parent err = %v, sub run err = %v, want both canceled", err, childErr)
	}
	if len(rig.results) != 1 || !errors.Is(rig.results[0].Err, context.Canceled) {
		t.Fatalf("delegate result = %+v, want the cancellation, not a sub run failure", rig.results)
	}
}

func TestDelegateIsUnknownWhenTheToolListHasNone(t *testing.T) {
	parent := script(delegateCall("d1", "查"), assistant("好"))
	rig := newRig(parent, script())
	loop := rig.loop()
	loop.Tools = append([]ops.Tool{ai.LoadSkillTool}, ai.LoopTools...)
	if _, err := loop.Run(t.Context(), []ai.Message{{Role: ai.RoleUser, Content: "问"}}); err != nil {
		t.Fatal(err)
	}
	if len(rig.results) != 1 || rig.results[0].Err == nil || rig.results[0].Err.Error() != "parent execute" {
		t.Fatalf("results = %+v, want the call to fall through to Execute", rig.results)
	}
}

func TestDelegateUsageIsRecordedAsDelegateUnderTheSubRunRow(t *testing.T) {
	inbox := uuid.New()
	parent := script(delegateCall("d1", "查"), assistant("好"))
	child := script(statsCall("c1", 1), assistant("结论"))
	rig := newRig(parent, child)
	store := newMemStore()
	rig.delegate.Store = store
	loop := rig.loop()
	loop.Meta.InboxID = &inbox
	if _, err := loop.Run(t.Context(), []ai.Message{{Role: ai.RoleUser, Content: "问"}}); err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, call := range rig.records {
		kinds = append(kinds, call.RunKind)
		if call.InboxID == nil || *call.InboxID != inbox {
			t.Fatalf("call %+v is not under the parent inbox", call)
		}
	}
	// 顺序：父第一次、子两次、父第二次。
	if want := []string{ai.RunKindChat, ai.RunKindDelegate, ai.RunKindDelegate, ai.RunKindChat}; !slices.Equal(kinds, want) {
		t.Fatalf("run kinds = %v, want %v", kinds, want)
	}
	row := store.rows["d1"]
	for i, call := range rig.records {
		isChild := call.RunKind == ai.RunKindDelegate
		if isChild != (call.SubRunID != nil) || (isChild && *call.SubRunID != row.ID) {
			t.Fatalf("call %d sub run id = %v, want the row %v only on delegate calls", i, call.SubRunID, row.ID)
		}
	}
}

func TestDelegateCheckpointsEveryRoundAndEndsDone(t *testing.T) {
	parent := script(delegateCall("d1", "查"), assistant("好"))
	child := script(statsCall("c1", 1), assistant("结论"))
	rig := newRig(parent, child)
	store := newMemStore()
	rig.delegate.Store = store
	rig.run(t)

	if want := []string{"running", "running", "done"}; !slices.Equal(store.saves, want) {
		t.Fatalf("saves = %v, want %v", store.saves, want)
	}
	if row := store.rows["d1"]; !row.Done || row.Conclusion != "结论" || len(row.Messages) != 4 {
		t.Fatalf("stored sub run = %+v", row)
	}
}

func TestDelegateMarksFailedRunsInTheStore(t *testing.T) {
	parent := script(delegateCall("d1", "查"), assistant("好"))
	child := &funcModel{reply: func(context.Context, int, []ai.Message) (ai.Message, error) {
		return ai.Message{}, &ai.ModelError{Status: 400}
	}}
	rig := newRig(parent, child)
	store := newMemStore()
	rig.delegate.Store = store
	rig.run(t)

	if want := []string{"failed"}; !slices.Equal(store.saves, want) {
		t.Fatalf("saves = %v, want %v", store.saves, want)
	}
}

// resumedHistory 是上次运行在一批调用执行到一半时中断后的会话：get_stats 没有结果，delegate 也没有。
func resumedHistory() []ai.Message {
	batch := ai.Message{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{
		{ID: "s1", Name: "get_stats", Arguments: `{"n":1}`}, {ID: "d1", Name: ai.DelegateName, Arguments: `{"task":"查本月"}`},
	}}
	return []ai.Message{{Role: ai.RoleUser, Content: "问"}, batch}
}

func TestResumeUsesTheConclusionOfADoneSubRunWithoutCallingTheModel(t *testing.T) {
	parent := script(assistant("收到"))
	child := script()
	rig := newRig(parent, child)
	store := newMemStore()
	store.rows["d1"] = &ai.SubRun{ID: uuid.New(), Task: "查本月", Done: true, Conclusion: "已有结论"}
	rig.delegate.Store = store
	history, err := rig.loop().Run(t.Context(), ai.CompleteInterruptedCalls(resumedHistory()))
	if err != nil {
		t.Fatal(err)
	}
	if child.callCount() != 0 {
		t.Fatalf("sub run model calls = %d, want 0", child.callCount())
	}
	results := map[string]string{}
	for _, message := range history {
		if message.Role == ai.RoleTool {
			results[message.ToolCallID] = message.Content
		}
	}
	if results["d1"] != "已有结论" || results["s1"] != ai.InterruptedCallNotice {
		t.Fatalf("tool results = %v, want the stored conclusion and the interrupted notice for the other call", results)
	}
	if len(store.opens) != 0 {
		t.Fatalf("opens = %v, want a finished sub run found without opening a row", store.opens)
	}
}

func TestResumeContinuesARunningSubRunFromItsStoredMessages(t *testing.T) {
	parent := script(assistant("收到"))
	child := script(assistant("接着查完了"))
	rig := newRig(parent, child)
	store := newMemStore()
	stored := []ai.Message{
		{Role: ai.RoleUser, Content: "查本月"},
		{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{{ID: "c1", Name: "get_stats", Arguments: `{"n":1}`}, {ID: "c2", Name: "get_stats", Arguments: `{"n":2}`}}},
		{Role: ai.RoleTool, Content: `"第一批"`, ToolCallID: "c1"},
	}
	store.rows["d1"] = &ai.SubRun{ID: uuid.New(), Task: "查本月", Messages: stored}
	rig.delegate.Store = store
	history, err := rig.loop().Run(t.Context(), ai.CompleteInterruptedCalls(resumedHistory()))
	if err != nil {
		t.Fatal(err)
	}
	sent := child.request(1)
	if len(sent) != 5 || sent[1].Content != "查本月" || sent[3].Content != `"第一批"` || sent[4].ToolCallID != "c2" || sent[4].Content != ai.InterruptedCallNotice {
		t.Fatalf("resumed sub run request = %+v, want the stored messages plus the interrupted notice", sent)
	}
	if len(rig.executed) != 0 {
		t.Fatalf("executed = %v, want no tool rerun", rig.executed)
	}
	last := history[len(history)-2]
	if last.Role != ai.RoleTool || last.ToolCallID != "d1" || last.Content != "接着查完了" {
		t.Fatalf("delegate result = %+v", last)
	}
}

func TestResumeOpensANewSubRunWhenNoneWasStored(t *testing.T) {
	parent := script(assistant("收到"))
	child := script(assistant("新查的结论"))
	rig := newRig(parent, child)
	rig.delegate.Store = newMemStore()
	history, err := rig.loop().Run(t.Context(), ai.CompleteInterruptedCalls(resumedHistory()))
	if err != nil {
		t.Fatal(err)
	}
	if sent := child.request(1); len(sent) != 2 || sent[1].Content != "查本月" {
		t.Fatalf("new sub run request = %+v, want the task as the first user message", sent)
	}
	if history[len(history)-2].Content != "新查的结论" {
		t.Fatalf("history = %+v", history)
	}
}

func TestResumeRunsOnlyTheInterruptedDelegateCalls(t *testing.T) {
	parent := script(assistant("收到"))
	child := script(assistant("新查的结论"))
	rig := newRig(parent, child)
	rig.delegate.Store = newMemStore()
	history, err := rig.loop().Run(t.Context(), resumedHistory())
	if err != nil {
		t.Fatal(err)
	}
	for _, message := range history {
		if message.Role == ai.RoleTool && message.ToolCallID == "s1" {
			t.Fatalf("the interrupted get_stats call got a result: %+v", message)
		}
	}
	if len(rig.results) != 1 || rig.results[0].Text != "新查的结论" {
		t.Fatalf("tool results = %+v, want only the delegate call's", rig.results)
	}
}

func TestCompleteInterruptedCallsLeavesDelegateCallsAndNotesTheRest(t *testing.T) {
	history := ai.CompleteInterruptedCalls(resumedHistory())
	if len(history) != 3 || history[2].ToolCallID != "s1" || history[2].Content != ai.InterruptedCallNotice || !history[2].Failed {
		t.Fatalf("history = %+v, want a failed notice for get_stats only", history)
	}
}

func TestCallKeyIgnoresKeyOrderAndSpacing(t *testing.T) {
	a := ai.CallKey(ai.ToolCall{Name: "get", Arguments: `{"b":1,"a":"x"}`})
	b := ai.CallKey(ai.ToolCall{Name: "get", Arguments: ` { "a" : "x", "b": 1 } `})
	if a != b {
		t.Fatalf("keys differ: %q vs %q", a, b)
	}
	if a == ai.CallKey(ai.ToolCall{Name: "get", Arguments: `{"a":"x","b":2}`}) || a == ai.CallKey(ai.ToolCall{Name: "other", Arguments: `{"b":1,"a":"x"}`}) {
		t.Fatal("different calls share a key")
	}
}

func TestDelegateRejectsMissingTask(t *testing.T) {
	parent := script(toolCall("d1", ai.DelegateName, `{"task":"  "}`), assistant("好"))
	rig := newRig(parent, script())
	rig.run(t)
	if want := "参数应为 task（要查清楚的问题，写清楚要交回什么）"; rig.results[0].Err == nil || rig.results[0].Err.Error() != want {
		t.Fatalf("result = %+v, want rule error %q", rig.results[0], want)
	}
}

func TestSubRunSystemCarriesTheBusinessDay(t *testing.T) {
	system := ai.SubRunSystem("store", time.Date(2026, 3, 5, 0, 0, 0, 0, time.UTC))
	if !strings.Contains(system, "今天营业日：2026-03-05\n") {
		t.Fatalf("sub run system = %q, want the business day", system)
	}
}

func TestSubRunSystemCarriesTheSkillCatalogOfItsRun(t *testing.T) {
	day := time.Date(2026, 3, 5, 0, 0, 0, 0, time.UTC)
	store, chat := ai.SubRunSystem(ai.RunKindStore, day), ai.SubRunSystem(ai.RunKindChat, day)
	if catalog := ai.SkillCatalog(ai.RunKindStore); catalog == "" || !strings.Contains(store, catalog) {
		t.Fatalf("store sub run system = %q, want the store run skill catalog", store)
	}
	if store == chat {
		t.Fatal("sub run system of a store run and a chat run should differ by their skill catalogs")
	}
}

func TestResumeInsertsTheDelegateResultBeforeNewEvents(t *testing.T) {
	parent := script(assistant("收到"))
	child := script(assistant("新查的结论"))
	rig := newRig(parent, child)
	store := newMemStore()
	rig.delegate.Store = store
	history := append(ai.CompleteInterruptedCalls(resumedHistory()), ai.Message{Role: ai.RoleUser, Content: "新事件"})
	history, err := rig.loop().Run(t.Context(), history)
	if err != nil {
		t.Fatal(err)
	}
	roles := ""
	for _, message := range parent.request(1)[1:] {
		roles += string(message.Role) + ":" + message.ToolCallID + " "
	}
	if want := "user: assistant: tool:s1 tool:d1 user: "; roles != want {
		t.Fatalf("messages sent to the parent model = %q, want every tool call answered before the new event: %q", roles, want)
	}
	if !slices.Equal(store.opens, []string{"d1"}) || history[3].Content != "新查的结论" {
		t.Fatalf("opens = %v, delegate result = %+v, want the sub run found by its call id", store.opens, history[3])
	}
}

func TestResumeRefusesAReusedCallIdWithADifferentTask(t *testing.T) {
	parent := script(assistant("收到"))
	child := script()
	rig := newRig(parent, child)
	store := newMemStore()
	store.rows["d1"] = &ai.SubRun{ID: uuid.New(), Task: "查上个月", Done: true, Conclusion: "上个月的结论"}
	rig.delegate.Store = store
	if _, err := rig.loop().Run(t.Context(), ai.CompleteInterruptedCalls(resumedHistory())); err != nil {
		t.Fatal(err)
	}
	want := "子运行编号冲突：同一个调用编号对应的不是这个任务，请重新派"
	if len(rig.results) != 1 || rig.results[0].Err == nil || rig.results[0].Err.Error() != want || rig.results[0].Text != want {
		t.Fatalf("results = %+v, want the id conflict rule error", rig.results)
	}
	var rule *ops.RuleError
	if !errors.As(rig.results[0].Err, &rule) {
		t.Fatalf("error %T is not a rule error", rig.results[0].Err)
	}
	if child.callCount() != 0 {
		t.Fatalf("sub run model calls = %d, want 0", child.callCount())
	}
}

func TestDelegateIncompleteConclusionIgnoresEarlierRemarks(t *testing.T) {
	parent := script(delegateCall("d1", "查"), assistant("好"))
	child := &funcModel{reply: func(_ context.Context, call int, messages []ai.Message) (ai.Message, error) {
		if last := messages[len(messages)-1]; last.Role == ai.RoleUser && strings.Contains(last.Content, "已到查询上限") {
			return assistant(""), nil
		}
		reply := statsCall(fmt.Sprint("c", call), call)
		reply.Content = "先查一下"
		return reply, nil
	}}
	rig := newRig(parent, child)
	history := rig.run(t)

	if got, want := history[2].Content, "没查完：子运行没有给出结论"; got != want {
		t.Fatalf("conclusion = %q, want %q", got, want)
	}
}

func TestDelegateSubRunToolFailureLogsTheCauseButShowsFixedText(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	parent := script(delegateCall("d1", "查"), assistant("好"))
	child := script(statsCall("c1", 1), assistant("没查到"))
	rig := newRig(parent, child)
	rig.delegate.Execute = func(context.Context, ai.ToolCall) (json.RawMessage, error) {
		return nil, errors.New("pq: password authentication failed")
	}
	rig.run(t)

	for _, message := range child.request(2) {
		if strings.Contains(message.Content, "password") {
			t.Fatalf("the model saw the raw error: %+v", message)
		}
	}
	if !strings.Contains(logs.String(), "password authentication failed") {
		t.Fatalf("log = %q, want the raw error", logs.String())
	}
}

func TestResumeFlagsAFailedDelegateResultAndNotASuccessfulOne(t *testing.T) {
	for _, tc := range []struct {
		name       string
		storedTask string
		wantFailed bool
	}{{"conclusion", "查本月", false}, {"conflict", "别的任务", true}} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newRig(script(assistant("收到")), script())
			store := newMemStore()
			store.rows["d1"] = &ai.SubRun{ID: uuid.New(), Task: tc.storedTask, Done: true, Conclusion: "已有结论"}
			rig.delegate.Store = store
			history, err := rig.loop().Run(t.Context(), resumedHistory())
			if err != nil {
				t.Fatal(err)
			}
			for _, message := range history {
				if message.Role == ai.RoleTool && message.ToolCallID == "d1" && message.Failed != tc.wantFailed {
					t.Fatalf("delegate result = %+v, want failed=%v", message, tc.wantFailed)
				}
			}
		})
	}
}
