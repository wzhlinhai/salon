package ai

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/ops"
)

func TestParseConstraintsOff(t *testing.T) {
	for _, tc := range []struct {
		name, raw string
		want      []string
	}{
		{"unset or empty is all on", "", nil},
		{"blank is all on", "  ", nil},
		{"one", "plan", []string{"plan"}},
		{"several", "plan,delegate,skills", []string{"delegate", "plan", "skills"}},
		{"spaces and empty items", " plan , ,loop-guard,", []string{"loop-guard", "plan"}},
		{"duplicates merge", "plan,plan", []string{"plan"}},
	} {
		off, err := ParseConstraintsOff(tc.raw)
		if err != nil || !slices.Equal(off.Names(), tc.want) {
			t.Errorf("%s: names = %v, err = %v, want %v", tc.name, off.Names(), err, tc.want)
		}
	}
}

// 未知名字报错、不静默忽略；第 1 类业务规矩没有开关，传进来也是未知名字。
func TestParseConstraintsOffRejectsUnknownAndBusinessRules(t *testing.T) {
	for _, raw := range []string{
		"plann", "plan,nope", "Plan",
		"draft-only", "tenant-isolation", "budget", "ask-timeout", "deidentify", "staff-quotes", "draft-limit", "analysis-limit",
	} {
		off, err := ParseConstraintsOff(raw)
		if err == nil || off != nil || !strings.Contains(err.Error(), "未知的约束名") {
			t.Errorf("%q: off = %v, err = %v, want an unknown-name error", raw, off, err)
		}
	}
}

func TestConstraintsOffFromEnv(t *testing.T) {
	env := func(value string) func(string) string {
		return func(key string) string {
			if key != ConstraintsOffEnv {
				t.Errorf("read %q, want only %s", key, ConstraintsOffEnv)
			}
			return value
		}
	}
	if off, err := ConstraintsOffFromEnv(env("")); err != nil || len(off.Names()) != 0 {
		t.Fatalf("unset: %v %v", off, err)
	}
	if off, err := ConstraintsOffFromEnv(env("plan, delegate")); err != nil || !slices.Equal(off.Names(), []string{"delegate", "plan"}) {
		t.Fatalf("two: %v %v", off, err)
	}
	if _, err := ConstraintsOffFromEnv(env("plan,bogus")); err == nil || !strings.Contains(err.Error(), ConstraintsOffEnv) {
		t.Fatalf("unknown name: err = %v, want one that names the variable", err)
	}
}

// 名字表只放第 2、3 类：类别只能是 2 或 3，名字不重复，每项写了关掉的含义。
func TestConstraintTableHoldsOnlyClassTwoAndThree(t *testing.T) {
	seen := map[string]bool{}
	for _, c := range Constraints() {
		if c.Class != 2 && c.Class != 3 {
			t.Errorf("%s: class %d, the table holds class 2 and 3 only", c.Name, c.Class)
		}
		if seen[c.Name] || c.Name == "" || c.Off == "" {
			t.Errorf("bad or duplicate entry %+v", c)
		}
		seen[c.Name] = true
	}
	for _, name := range []string{ConstraintPlan, ConstraintDelegate, ConstraintSkills, ConstraintNumberBounce, ConstraintLoopGuard, ConstraintToolTrim} {
		if !seen[name] {
			t.Errorf("%s is not in the table", name)
		}
	}
}

func TestNilConstraintsOffMeansAllOn(t *testing.T) {
	var off ConstraintsOff
	for _, c := range Constraints() {
		if off.Has(c.Name) {
			t.Errorf("%s is off in the zero value", c.Name)
		}
	}
}

// requestModel 记下每次请求的系统提示和工具名，并直接回复。
type requestModel struct {
	mu      sync.Mutex
	systems []string
	tools   [][]string
}

func (m *requestModel) Chat(_ context.Context, messages []Message, tools []ops.Tool) (Message, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	names := make([]string, len(tools))
	for i, tool := range tools {
		names[i] = tool.Name
	}
	m.systems = append(m.systems, messages[0].Content)
	m.tools = append(m.tools, names)
	return Message{Role: RoleAssistant, Content: "好的"}, nil
}

func firstRequest(t *testing.T, off ConstraintsOff) (system string, tools []string, fingerprint string) {
	t.Helper()
	model := &requestModel{}
	chat := NewChat(ops.NewRegistry(nil, nil, time.Now), func() Model { return model }, time.Now, nil).WithConstraintsOff(off)
	if _, err := chat.Ask(context.Background(), ops.Caller{}, nil, []Message{{Role: RoleUser, Content: "你好"}}); err != nil {
		t.Fatal(err)
	}
	return model.systems[0], model.tools[0], chat.PromptFingerprint(ops.Caller{})
}

func TestSkillsOffDropsCatalogAndLoadSkillTool(t *testing.T) {
	system, tools, onPrint := firstRequest(t, nil)
	if !strings.Contains(system, "技能目录") || !slices.Contains(tools, LoadSkillName) || !slices.Contains(tools, DelegateName) {
		t.Fatalf("default request lacks the skills: tools = %v", tools)
	}
	system, tools, offPrint := firstRequest(t, ConstraintsOff{ConstraintSkills: true})
	if strings.Contains(system, "技能目录") || strings.Contains(system, LoadSkillName) || slices.Contains(tools, LoadSkillName) {
		t.Fatalf("skills off but the request still has them: tools = %v", tools)
	}
	if !slices.Contains(tools, DelegateName) || !strings.HasPrefix(system, promptFixed) {
		t.Fatalf("skills off must not touch delegate or the fixed prompt: tools = %v", tools)
	}
	if onPrint == offPrint {
		t.Fatal("the prompt fingerprint must change when skills are off")
	}
}

// 关 howto 只去掉固定说明里教做法的两段，其余业务规矩（草稿、不编数字、没有工具就说明）和工具集原样。
func TestHowToOffDropsTheTwoTeachingParagraphs(t *testing.T) {
	system, tools, onPrint := firstRequest(t, nil)
	if !strings.HasPrefix(system, promptFixed) || !strings.Contains(system, "compose_draft") || !strings.Contains(system, "【草稿结果】") {
		t.Fatal("the default prompt must start with promptFixed")
	}
	offSystem, offTools, offPrint := firstRequest(t, ConstraintsOff{ConstraintHowTo: true})
	if strings.Contains(offSystem, "compose_draft") || strings.Contains(offSystem, "【草稿结果】") || !strings.HasPrefix(offSystem, promptFixedNoHowTo) {
		t.Fatalf("howto off but the paragraphs are still there:\n%s", offSystem)
	}
	for _, rule := range []string{"只根据工具返回的结果回答", "不要说“已办好”", "直接说明你不能做这件事", "用中文简洁回答"} {
		if !strings.Contains(offSystem, rule) {
			t.Errorf("howto off must keep the rule %q", rule)
		}
	}
	if !slices.Equal(tools, offTools) || onPrint == offPrint {
		t.Fatalf("howto off keeps the tools and changes the fingerprint: %v vs %v", tools, offTools)
	}
}

func TestDelegateOffDropsTheTool(t *testing.T) {
	system, tools, onPrint := firstRequest(t, nil)
	_, offTools, offPrint := firstRequest(t, ConstraintsOff{ConstraintDelegate: true})
	if !slices.Contains(tools, DelegateName) || slices.Contains(offTools, DelegateName) {
		t.Fatalf("delegate on: %v; off: %v", tools, offTools)
	}
	if !slices.Contains(offTools, LoadSkillName) || !strings.Contains(system, "技能目录") || onPrint == offPrint {
		t.Fatalf("delegate off must keep skills and change the fingerprint: %v", offTools)
	}
}

// 关 skills 时子运行也没有 load_skill 和技能目录。
func TestDropSkillsClearsTheSubRun(t *testing.T) {
	day := time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)
	d := NewDelegate(ops.NewRegistry(nil, nil, time.Now), ops.Caller{}, RunKindChat, day, nil, nil)
	if !strings.Contains(d.System, "技能目录") || !slices.ContainsFunc(d.Tools, func(t ops.Tool) bool { return t.Name == LoadSkillName }) {
		t.Fatal("the default sub-run has the skills")
	}
	d.dropSkills(RunKindChat, day)
	if strings.Contains(d.System, "技能目录") || slices.ContainsFunc(d.Tools, func(t ops.Tool) bool { return t.Name == LoadSkillName }) {
		t.Fatalf("sub-run still has skills: %q", d.System)
	}
	if !strings.Contains(d.System, "只能读数据") || !slices.ContainsFunc(d.Tools, func(t ops.Tool) bool { return t.Name == ReadToolResultName }) {
		t.Fatal("dropping skills must keep the rest of the sub-run")
	}
}

func TestNumberBounceOffMarksInsteadOfBouncing(t *testing.T) {
	model := &numberModel{replies: []Message{reportCall("c1"), say("今天实收 310 元。"), say("今天实收 280 元。")}}
	chat := numberChat(model, reportResult).WithConstraintsOff(ConstraintsOff{ConstraintNumberBounce: true})
	answer := askNumbers(t, chat, Message{Role: RoleUser, Content: "今天实收多少？"})
	if model.calls() != 2 {
		t.Fatalf("model calls = %d, want 2 (no bounce)", model.calls())
	}
	if want := "今天实收 310 元。\n\n以下数字未核对：310"; answer.Reply != want {
		t.Fatalf("reply = %q, want %q (the unchecked number is still marked)", answer.Reply, want)
	}
}

// repeatReadModel 每轮用同样的参数调 get_report，调满 rounds 次后回复。
type repeatReadModel struct {
	rounds, calls int
}

func (m *repeatReadModel) Chat(context.Context, []Message, []ops.Tool) (Message, error) {
	m.calls++
	if m.calls > m.rounds {
		return Message{Role: RoleAssistant, Content: "查完了"}, nil
	}
	return Message{Role: RoleAssistant, ToolCalls: []ToolCall{{ID: "c" + string(rune('0'+m.calls)), Name: "get_report", Arguments: "{}"}}}, nil
}

func guardedChat(model Model, off ConstraintsOff, executed *atomic.Int32) *Chat {
	chat := NewChat(ops.NewRegistry(nil, nil, time.Now), func() Model { return model }, time.Now, nil)
	chat.WithExtension(Extension{
		Tools: []ops.Tool{{Name: "get_report", Description: "日报", Parameters: map[string]any{"type": "object"}}},
		Call: func(context.Context, string, string) (json.RawMessage, error) {
			executed.Add(1)
			return json.RawMessage(reportResult), nil
		},
	})
	cfg := GuardConfig{ReadOnly: func(name string) bool { return name == "get_report" }}
	return chat.WithConstraintsOff(off).WithGuard(cfg, GuardConfig{})
}

// 默认：同一个只读调用第 2 次不执行、第 3 次进软收尾；关 loop-guard 后每次都执行，也不进软收尾。
func TestLoopGuardOffRunsEveryRepeatedRead(t *testing.T) {
	var on, off atomic.Int32
	answer := askNumbers(t, guardedChat(&repeatReadModel{rounds: 3}, nil, &on), Message{Role: RoleUser, Content: "查"})
	if on.Load() != 1 || !strings.HasPrefix(answer.Reply, ConversationIncompletePrefix) {
		t.Fatalf("default: executed %d times, reply %q, want 1 execution and the wrap-up prefix", on.Load(), answer.Reply)
	}
	answer = askNumbers(t, guardedChat(&repeatReadModel{rounds: 3}, ConstraintsOff{ConstraintLoopGuard: true}, &off), Message{Role: RoleUser, Content: "查"})
	if off.Load() != 3 || strings.HasPrefix(answer.Reply, ConversationIncompletePrefix) || answer.Reply != "查完了" {
		t.Fatalf("loop-guard off: executed %d times, reply %q, want 3 executions and a normal answer", off.Load(), answer.Reply)
	}
}

// 关 loop-guard 不关时间和花费的护栏：预算用完照样进软收尾。
func TestLoopGuardOffKeepsTheBudgetGuard(t *testing.T) {
	cost := func(string, *Usage) (int64, bool) { return 100, true }
	guard := NewGuard(GuardConfig{Budget: 1, Cost: cost, NoLoopCheck: true})
	guard.Recorder(nil)(context.Background(), ModelCall{OK: true, Usage: &Usage{}})
	if guard.Check(context.Background()) != WrapUpBudget {
		t.Fatal("with NoLoopCheck the budget wrap-up must still work")
	}
}

func TestNoLoopCheckGuardIgnoresCyclesAndRepeats(t *testing.T) {
	g := NewGuard(GuardConfig{NoLoopCheck: true, ReadOnly: func(string) bool { return true }})
	a, b := ToolCall{ID: "1", Name: "x", Arguments: "{}"}, ToolCall{ID: "2", Name: "y", Arguments: "{}"}
	for range 4 {
		for _, call := range []ToolCall{a, b} {
			if text, replay := g.BeforeCall(call); replay || text != "" {
				t.Fatalf("replayed %q", text)
			}
			g.AfterCall(call, &ToolResult{Text: "r"})
		}
	}
	if g.Reason() != "" {
		t.Fatalf("reason = %q, want none", g.Reason())
	}
}
