package ai_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ops"
)

// 压缩测试用很小的窗口：窗口 1000、预留 100（超过 900 就压缩）、保留最近 300。
var smallCompact = ai.CompactConfig{Window: 1000, Reserve: 100, KeepRecent: 300}

// summaryModel 是只会写摘要的假模型：记下每次请求，按调用序号回复。
type summaryModel struct {
	mu       sync.Mutex
	requests [][]ai.Message
	tools    [][]ops.Tool
	fail     error
}

func (m *summaryModel) Chat(_ context.Context, messages []ai.Message, tools []ops.Tool) (ai.Message, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.requests = append(m.requests, append([]ai.Message(nil), messages...))
	m.tools = append(m.tools, tools)
	if m.fail != nil {
		return ai.Message{}, m.fail
	}
	return ai.Message{Role: ai.RoleAssistant, Content: fmt.Sprintf("## 目标\n第 %d 份摘要", len(m.requests))}, nil
}

func textN(n int) string { return strings.Repeat("字", n) }

func userN(n int) ai.Message   { return ai.Message{Role: ai.RoleUser, Content: textN(n)} }
func answerN(n int) ai.Message { return ai.Message{Role: ai.RoleAssistant, Content: textN(n)} }
func toolResultN(id string, n int) ai.Message {
	return ai.Message{Role: ai.RoleTool, Content: textN(n), ToolCallID: id}
}
func callsN(ids ...string) ai.Message {
	m := ai.Message{Role: ai.RoleAssistant}
	for _, id := range ids {
		m.ToolCalls = append(m.ToolCalls, ai.ToolCall{ID: id, Name: "t", Arguments: "{}"})
	}
	return m
}

func estimateN(messages []ai.Message) int {
	total := 0
	for _, m := range messages {
		total += len([]rune(m.Content))
		for _, call := range m.ToolCalls {
			total += len([]rune(call.Name)) + len([]rune(call.Arguments))
		}
	}
	return total
}

func newCompactor(model ai.Model) *ai.Compactor {
	return &ai.Compactor{Config: smallCompact, Model: model, Meta: ai.ModelCall{CalledAt: time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)}}
}

func TestCompactThreshold(t *testing.T) {
	system := ai.Message{Role: ai.RoleSystem, Content: "系"}
	// 阈值是窗口 − 预留 = 900：恰好 900 不压缩，多 1 个字就压缩。
	atLimit := []ai.Message{system, userN(300), answerN(300), userN(299)}
	if got := estimateN(atLimit); got != 900 {
		t.Fatalf("fixture estimate = %d, want 900", got)
	}
	model := &summaryModel{}
	out, compaction := compact(newCompactor(model), atLimit, nil)
	if compaction != nil || len(model.requests) != 0 || len(out) != len(atLimit) {
		t.Fatalf("at the limit: compaction=%v summary calls=%d messages=%d", compaction, len(model.requests), len(out))
	}
	over := []ai.Message{system, userN(300), answerN(300), userN(300)}
	out, compaction = compact(newCompactor(model), over, nil)
	if compaction == nil || len(model.requests) != 1 {
		t.Fatalf("over the limit: compaction=%v summary calls=%d", compaction, len(model.requests))
	}
	if out[0].Role != ai.RoleSystem || out[1].Role != ai.RoleUser || !strings.HasPrefix(out[1].Content, ai.SummaryPrefix) {
		t.Fatalf("compacted messages = %+v", out)
	}
}

func TestCompactReservesTokensBelowWindow(t *testing.T) {
	// 900 个字没超过 1000 的窗口，但进了最后 100 的预留区：照 pi，超过「窗口 − 预留」就要压缩。
	messages := []ai.Message{userN(300), answerN(300), userN(301)}
	model := &summaryModel{}
	_, compaction := compact(newCompactor(model), messages, nil)
	if compaction == nil {
		t.Fatal("901 tokens in a 1000 window with 100 reserved was not compacted")
	}
}

func TestCompactCountsToolDefinitions(t *testing.T) {
	messages := []ai.Message{userN(300), answerN(300), userN(100)}
	model := &summaryModel{}
	if _, compaction := compact(newCompactor(model), messages, nil); compaction != nil {
		t.Fatal("compacted without the tool definitions")
	}
	tools := []ops.Tool{{Name: "big_tool", Description: textN(300)}}
	if _, compaction := compact(newCompactor(model), messages, tools); compaction == nil {
		t.Fatal("tool definitions are not counted in the estimate")
	}
	if len(model.tools) != 1 || model.tools[0] != nil {
		t.Fatalf("summary request carried tools: %v", model.tools)
	}
}

func TestCompactUsesLastInputTokens(t *testing.T) {
	input := int64(750)
	messages := []ai.Message{userN(200), answerN(200), userN(100), {Role: ai.RoleAssistant, Content: textN(100), Usage: &ai.Usage{InputTokens: &input}}, userN(100)}
	model := &summaryModel{}
	out, compaction := compact(newCompactor(model), messages, nil)
	if compaction == nil {
		t.Fatal("last input_tokens plus the new messages did not trigger compaction")
	}
	// 压缩前的用量记的是旧上下文，保留下来的消息不能再带着它，否则下一次又按旧值压缩。
	for _, message := range out {
		if message.Usage != nil {
			t.Fatalf("retained message still carries usage: %+v", message)
		}
	}
	if _, again := compact(newCompactor(model), out, nil); again != nil {
		t.Fatal("compacted again right after compacting")
	}
}

func TestCompactKeepsRecentAndToolPairs(t *testing.T) {
	messages := []ai.Message{
		{Role: ai.RoleSystem, Content: "SYSTEM-PROMPT-MARK"},
		userN(100), callsN("a1", "a2"), toolResultN("a1", 150), toolResultN("a2", 150), answerN(50),
		userN(100), callsN("b1"), toolResultN("b1", 200), answerN(50),
		userN(100), callsN("c1", "c2"), toolResultN("c1", 150), toolResultN("c2", 100), answerN(80),
	}
	model := &summaryModel{}
	out, compaction := compact(newCompactor(model), messages, nil)
	if compaction == nil {
		t.Fatal("not compacted")
	}
	retained := out[2:]
	if got := estimateN(retained); got < smallCompact.KeepRecent {
		t.Fatalf("retained estimate = %d, want at least %d", got, smallCompact.KeepRecent)
	}
	// 从末尾累计到 300 时落在 c1 的结果上，切点要前移到发起它的 assistant，不能把 tool 消息留在开头。
	if messages[compaction.FirstKept].Role != ai.RoleAssistant || len(messages[compaction.FirstKept].ToolCalls) != 2 {
		t.Fatalf("first kept = %d %+v", compaction.FirstKept, messages[compaction.FirstKept])
	}
	assertPaired(t, retained)
	// system 不进摘要请求里的对话，摘要请求不含原来的 system 消息。
	if strings.Contains(joinContents(model.requests[0]), "SYSTEM-PROMPT-MARK") {
		t.Fatal("system message went into the summary")
	}
}

func TestCompactNeverOrphansToolResults(t *testing.T) {
	// 逐个换保留量，切点落到每一种位置上，保留部分都不能有孤立的 tool 消息或缺结果的 tool_calls。
	base := []ai.Message{
		userN(60), callsN("a1", "a2", "a3"), toolResultN("a1", 40), toolResultN("a2", 40), toolResultN("a3", 40), answerN(30),
		userN(60), callsN("b1"), toolResultN("b1", 70), callsN("b2", "b3"), toolResultN("b2", 50), toolResultN("b3", 50), answerN(30),
		userN(60), answerN(40),
	}
	for keep := 1; keep <= estimateN(base); keep += 7 {
		model := &summaryModel{}
		c := ai.Compactor{Config: ai.CompactConfig{Window: 1, Reserve: 0, KeepRecent: keep}, Model: model}
		out, compaction := compact(&c, base, nil)
		if compaction == nil {
			continue
		}
		retained := out[1:]
		if got := estimateN(retained); got < keep {
			t.Fatalf("keep=%d: retained estimate = %d", keep, got)
		}
		assertPaired(t, retained)
	}
}

// assertPaired 断言保留部分里每条 tool 消息都对应前面的 tool_calls，每个 assistant 的 tool_calls 后面跟着它全部的 tool 结果。
func assertPaired(t *testing.T, messages []ai.Message) {
	t.Helper()
	open := map[string]bool{}
	for i, m := range messages {
		switch m.Role {
		case ai.RoleAssistant:
			if len(open) != 0 {
				t.Fatalf("message %d: tool results missing for %v before the next assistant", i, open)
			}
			for _, call := range m.ToolCalls {
				open[call.ID] = true
			}
		case ai.RoleTool:
			if !open[m.ToolCallID] {
				t.Fatalf("message %d: orphan tool result %q", i, m.ToolCallID)
			}
			delete(open, m.ToolCallID)
		default:
			if len(open) != 0 {
				t.Fatalf("message %d (%s): tool results missing for %v", i, m.Role, open)
			}
		}
	}
	if len(open) != 0 {
		t.Fatalf("tool results missing for %v", open)
	}
}

func TestCompactSecondSummaryBuildsOnThePrevious(t *testing.T) {
	model := &summaryModel{}
	c := newCompactor(model)
	messages := []ai.Message{{Role: ai.RoleSystem, Content: "系"}, userN(300), answerN(300), userN(300)}
	out, first := compact(c, messages, nil)
	if first == nil {
		t.Fatal("first compaction did not happen")
	}
	if strings.Contains(model.requests[0][1].Content, "<上一份摘要>") {
		t.Fatal("first summary request already has a previous summary block")
	}
	grown := append(append([]ai.Message(nil), out...), answerN(300), userN(300), answerN(300))
	out, second := compact(c, grown, nil)
	if second == nil || len(model.requests) != 2 {
		t.Fatalf("second compaction: %v, summary calls %d", second, len(model.requests))
	}
	request := model.requests[1][1].Content
	if !strings.Contains(request, "<上一份摘要>\n## 目标\n第 1 份摘要\n</上一份摘要>") {
		t.Fatalf("second summary request has no previous summary:\n%s", request)
	}
	if strings.Contains(request, ai.SummaryPrefix) {
		t.Fatal("previous summary was serialized as a conversation message")
	}
	if !strings.HasPrefix(out[1].Content, ai.SummaryPrefix+"## 目标\n第 2 份摘要") || strings.Count(joinContents(out), ai.SummaryPrefix) != 1 {
		t.Fatalf("compacted messages keep more than one summary: %+v", out)
	}
	if second.FirstKept < 2 {
		t.Fatalf("first kept = %d, must be after the previous summary", second.FirstKept)
	}
}

func joinContents(messages []ai.Message) string {
	var b strings.Builder
	for _, m := range messages {
		b.WriteString(m.Content + "\n")
	}
	return b.String()
}

var phonePattern = regexp.MustCompile(`1\d{10}`)

func TestCompactSummaryRequestAddsNoPhoneNumbers(t *testing.T) {
	const phone = "13800000000"
	messages := []ai.Message{
		{Role: ai.RoleUser, Content: "顾客手机号 " + phone + " 想改约"},
		answerN(300), userN(300), answerN(300),
	}
	model := &summaryModel{}
	c := newCompactor(model)
	out, compaction := compact(c, messages, nil)
	if compaction == nil {
		t.Fatal("not compacted")
	}
	grown := append(append([]ai.Message(nil), out...), userN(300), answerN(300), userN(300))
	if _, second := compact(c, grown, nil); second == nil {
		t.Fatal("second compaction did not happen")
	}
	if len(model.requests) != 2 {
		t.Fatalf("summary calls = %d", len(model.requests))
	}
	// 第一次请求里的手机号只来自原文那一处；提示和上一份摘要都不新增手机号。
	first := joinContents(model.requests[0])
	if got := phonePattern.FindAllString(first, -1); len(got) != 1 || got[0] != phone {
		t.Fatalf("first summary request phone numbers = %v, want only the original %s", got, phone)
	}
	if got := phonePattern.FindAllString(joinContents(model.requests[1]), -1); len(got) != 0 {
		t.Fatalf("second summary request has phone numbers %v although the original text was already summarized away", got)
	}
	for i, request := range model.requests {
		if system := request[0]; system.Role != ai.RoleSystem || !strings.Contains(system.Content, "摘要里不得写顾客姓名和手机号") {
			t.Fatalf("request %d: the privacy rule is missing from the summary prompt:\n%s", i, system.Content)
		}
	}
}

func TestCompactSummaryHasSixSections(t *testing.T) {
	model := &summaryModel{}
	messages := []ai.Message{userN(300), answerN(300), userN(301)}
	if _, compaction := compact(newCompactor(model), messages, nil); compaction == nil {
		t.Fatal("not compacted")
	}
	prompt := model.requests[0][0].Content
	for _, heading := range []string{"## 目标", "## 约束与偏好", "## 进展", "### 已完成", "### 进行中", "### 卡住", "## 关键决定", "## 下一步", "## 关键上下文"} {
		if !strings.Contains(prompt, heading) {
			t.Fatalf("summary prompt lacks %q", heading)
		}
	}
}

func TestCompactSummaryFailureSendsTheOriginal(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	model := &summaryModel{fail: errors.New("boom")}
	messages := []ai.Message{{Role: ai.RoleSystem, Content: "系"}, userN(300), answerN(300), userN(300)}
	out, compaction := compact(newCompactor(model), messages, nil)
	if compaction != nil || len(out) != len(messages) || out[1].Content != messages[1].Content {
		t.Fatalf("failed summary changed the context: compaction=%v messages=%d", compaction, len(out))
	}
	if got := strings.Count(logs.String(), "summary call failed"); got != 1 {
		t.Fatalf("failure log lines = %d, want 1:\n%s", got, logs.String())
	}
}

func TestCompactRecordsTheCallAsCompaction(t *testing.T) {
	var recorded []ai.ModelCall
	inbox := uuid.New()
	c := newCompactor(&summaryModel{})
	c.Meta.RunKind = ai.RunKindStaff
	c.Meta.InboxID = &inbox
	c.Record = func(_ context.Context, call ai.ModelCall) { recorded = append(recorded, call) }
	if _, compaction := compact(c, []ai.Message{userN(300), answerN(300), userN(301)}, nil); compaction == nil {
		t.Fatal("not compacted")
	}
	if len(recorded) != 1 || recorded[0].RunKind != ai.RunKindCompaction || !recorded[0].OK || recorded[0].InboxID == nil || *recorded[0].InboxID != inbox {
		t.Fatalf("recorded calls = %+v", recorded)
	}
}

func TestCompactNothingToSummarize(t *testing.T) {
	// 总量超过阈值，但最近 300 就占了全部（窗口很小）：没有更早的部分可摘要，不调模型。
	model := &summaryModel{}
	c := ai.Compactor{Config: ai.CompactConfig{Window: 200, Reserve: 20, KeepRecent: 300}, Model: model}
	if _, compaction := compact(&c, []ai.Message{userN(150), answerN(100)}, nil); compaction != nil || len(model.requests) != 0 {
		t.Fatalf("compaction=%v summary calls=%d", compaction, len(model.requests))
	}
}

func TestCompactConfigFromEnv(t *testing.T) {
	t.Setenv("AI_CONTEXT_WINDOW", "")
	cfg, err := ai.CompactConfigFromEnv()
	if err != nil || cfg != (ai.CompactConfig{}) {
		t.Fatalf("unset = %+v, %v, want the zero config (resolved per model)", cfg, err)
	}
	t.Setenv("AI_CONTEXT_WINDOW", "128000")
	if cfg, err = ai.CompactConfigFromEnv(); err != nil || cfg.Window != 128000 {
		t.Fatalf("128000 = %+v, %v", cfg, err)
	}
	t.Setenv("AI_CONTEXT_WINDOW", "36384")
	if _, err = ai.CompactConfigFromEnv(); err != nil {
		t.Fatalf("the smallest allowed window was rejected: %v", err)
	}
	for _, bad := range []string{"36383", "abc", "-5", "1.5e6", "0"} {
		t.Setenv("AI_CONTEXT_WINDOW", bad)
		if _, err := ai.CompactConfigFromEnv(); err == nil || !strings.Contains(err.Error(), "AI_CONTEXT_WINDOW") {
			t.Fatalf("AI_CONTEXT_WINDOW=%q: err = %v", bad, err)
		}
	}
}

// 保留量是下限：累计到 KeepRecent 的那条消息就是切点，它之前的消息才进摘要。
func TestCompactRetainsAtLeastKeepRecent(t *testing.T) {
	messages := []ai.Message{userN(300), answerN(300), userN(200), answerN(200)}
	out, compaction := compact(newCompactor(&summaryModel{}), messages, nil)
	if compaction == nil {
		t.Fatal("not compacted")
	}
	if got := estimateN(out[1:]); got < smallCompact.KeepRecent || compaction.FirstKept != 2 {
		t.Fatalf("retained estimate = %d (first kept %d), want at least %d from index 2", got, compaction.FirstKept, smallCompact.KeepRecent)
	}
}

type longSummaryModel struct{}

func (longSummaryModel) Chat(context.Context, []ai.Message, []ops.Tool) (ai.Message, error) {
	return ai.Message{Role: ai.RoleAssistant, Content: strings.Repeat("长", 7000)}, nil
}

// 模型不理会「不超过 4000 字」时，摘要截到 6000 字，免得它自己撑大上下文。
func TestCompactSummaryIsCapped(t *testing.T) {
	_, compaction := compact(newCompactor(longSummaryModel{}), []ai.Message{userN(300), answerN(300), userN(301)}, nil)
	if compaction == nil || len([]rune(compaction.Summary)) != 6000 {
		t.Fatalf("compaction = %+v", compaction)
	}
}

// 超过阈值、摘要又失败：不把超窗的上下文硬发，返回 ErrCompactionFailed 和原消息。
func TestCompactFailsWhenSummaryFailsOverThreshold(t *testing.T) {
	model := &summaryModel{fail: errors.New("boom")}
	messages := []ai.Message{{Role: ai.RoleSystem, Content: "系"}, userN(300), answerN(300), userN(300)}
	out, compaction, err := newCompactor(model).Compact(context.Background(), messages, nil)
	if !errors.Is(err, ai.ErrCompactionFailed) || compaction != nil || len(out) != len(messages) {
		t.Fatalf("out=%d compaction=%v err=%v", len(out), compaction, err)
	}
}

// compact 调 Compact 并丢掉错误：这些测试只看压缩结果；错误路径有自己的测试。
func compact(c *ai.Compactor, messages []ai.Message, tools []ops.Tool) ([]ai.Message, *ai.Compaction) {
	out, compaction, _ := c.Compact(context.Background(), messages, tools)
	return out, compaction
}

// Tier-2 输入卸载：旧完成轮次里超过 1000 字的工具调用参数（如 analyze_data.code、memory_write.content）
// 在触发 LLM 摘要前先换成紧凑占位，不改原消息，也不动当前未完成轮次和短参数。
func TestCompactOffloadsBulkyToolCallArgumentsBeforeSummarizing(t *testing.T) {
	bigCode := `{"code":"` + strings.Repeat("a", 1200) + `"}`
	bigMemo := `{"path":"notes/x.md","content":"` + strings.Repeat("记", 1100) + `"}`
	shortArgs := `{"query":"王姐"}`
	messages := []ai.Message{
		{Role: ai.RoleSystem, Content: "系"},
		{Role: ai.RoleUser, Content: "分析一下"},
		{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{
			{ID: "c1", Name: "analyze_data", Arguments: bigCode},
			{ID: "c2", Name: "search_customers", Arguments: shortArgs},
		}},
		{Role: ai.RoleTool, ToolCallID: "c1", Content: "ok"},
		{Role: ai.RoleTool, ToolCallID: "c2", Content: "ok"},
		{Role: ai.RoleAssistant, Content: "已完成分析"},
		{Role: ai.RoleUser, Content: "再写个备忘"},
		{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{
			{ID: "c3", Name: "memory_write", Arguments: bigMemo},
		}},
		{Role: ai.RoleTool, ToolCallID: "c3", Content: "saved"},
	}
	model := &summaryModel{}
	// 窗口 2000，预留 200（阈值 1800）：总估算约 2400，只卸载已完成轮次的 c1（1200 字）就能降到阈值以下，不触发摘要。
	c := &ai.Compactor{Config: ai.CompactConfig{Window: 2000, Reserve: 200, KeepRecent: 300}, Model: model}
	out, compaction, err := c.Compact(context.Background(), messages, nil)
	if err != nil || compaction != nil || len(model.requests) != 0 {
		t.Fatalf("expected Tier-2 arg offloading without summary: compaction=%v err=%v summaries=%d", compaction, err, len(model.requests))
	}
	// c1（已完成轮次的大参数）被卸载为紧凑 JSON 占位。
	if got := out[2].ToolCalls[0].Arguments; !strings.Contains(got, `"archived_call_id":"c1"`) || !strings.Contains(got, `"elided":true`) {
		t.Fatalf("c1 args = %q, want archived_call_id stub", got)
	}
	// c2（短参数）保持原样。
	if got := out[2].ToolCalls[1].Arguments; got != shortArgs {
		t.Fatalf("c2 short args modified: %q", got)
	}
	// c3（当前最新一轮，模型尚未看到结果）不能被卸载。
	if got := out[7].ToolCalls[0].Arguments; got != bigMemo {
		t.Fatalf("in-progress turn c3 args were offloaded: %q", got)
	}
	// 输入消息切片未被修改。
	if messages[2].ToolCalls[0].Arguments != bigCode {
		t.Fatal("original messages slice was mutated")
	}
}

// 60%–80% 预算控制：
// 1) 超过软预算（65%）但未超过硬预算（80%）时，主动裁剪旧工具输出并保留最近 KeepRecentToolResults 条，不触发摘要；
// 2) 超过硬预算（80%）且裁剪后仍超限时，触发 Tier-3 旧轮次摘要；
// 3) 大上下文模型（如 1M）按 EffectiveWindow 封顶预算窗口，防止长上下文注意力稀释。
func TestCompactSoftAndHardBudgetControl(t *testing.T) {
	cfg := ai.CompactConfig{
		Window:            1_000_000,
		EffectiveWindow:   2000,
		Reserve:           200,
		KeepRecent:        300,
		SoftBudgetPercent: 65, // 1300
		HardBudgetPercent: 80, // 1600
	}
	if cfg.BudgetWindow() != 2000 || cfg.SoftLimit() != 1300 || cfg.HardLimit() != 1600 {
		t.Fatalf("limits = window:%d soft:%d hard:%d, want 2000/1300/1600", cfg.BudgetWindow(), cfg.SoftLimit(), cfg.HardLimit())
	}

	// 场景 A：总估算约 1460（73% > 65% 软预算，<= 80% 硬预算）→ 只做旧工具结果裁剪，不调用摘要模型。
	softMsgs := []ai.Message{
		{Role: ai.RoleSystem, Content: "系"}, userN(10),
		callsN("c1", "c2"), toolResultN("c1", 600), toolResultN("c2", 600),
		callsN("c3", "c4", "c5"), toolResultN("c3", 60), toolResultN("c4", 60), toolResultN("c5", 60),
	}
	model := &summaryModel{}
	c := &ai.Compactor{Config: cfg, Model: model}
	out, compaction, err := c.Compact(context.Background(), softMsgs, readTool)
	if err != nil || compaction != nil || len(model.requests) != 0 {
		t.Fatalf("soft budget triggered summary unexpectedly: compaction=%v err=%v calls=%d", compaction, err, len(model.requests))
	}
	if !strings.HasPrefix(toolMessage(out, "c1").Content, "（已省略") {
		t.Fatalf("c1 was not elided at soft budget (73%%): %q", toolMessage(out, "c1").Content)
	}
	for _, kept := range []string{"c3", "c4", "c5"} {
		if len([]rune(toolMessage(out, kept).Content)) != 60 {
			t.Fatalf("recent tool result %s was modified: %q", kept, toolMessage(out, kept).Content)
		}
	}

	// 场景 B：总估算超过 80% 硬预算（1600）且无法靠旧结果裁剪降到硬预算以下 → 触发 Tier-3 摘要。
	hardMsgs := []ai.Message{
		{Role: ai.RoleSystem, Content: "系"},
		userN(500), answerN(500), userN(500), answerN(300),
	}
	out, compaction, err = c.Compact(context.Background(), hardMsgs, nil)
	if err != nil || compaction == nil || len(model.requests) != 1 {
		t.Fatalf("hard budget did not trigger summary: compaction=%v err=%v calls=%d", compaction, err, len(model.requests))
	}
	if !strings.HasPrefix(out[1].Content, ai.SummaryPrefix) {
		t.Fatalf("expected summary message after hard budget, got %+v", out[1])
	}

	// 默认 1M 窗口配置必须开启 65%/80% 软硬预算和 EffectiveWindow 封顶。
	def := ai.DefaultCompactConfig()
	if def.EffectiveWindow <= 0 || def.EffectiveWindow >= def.Window || def.SoftBudgetPercent != 65 || def.HardBudgetPercent != 80 {
		t.Fatalf("DefaultCompactConfig = %+v", def)
	}
}
