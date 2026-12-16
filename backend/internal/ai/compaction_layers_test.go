package ai_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ai/aitest"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
)

// memoryArchive 是内存里的存档，记下每次存的内容。
type memoryArchive struct{ saved map[uuid.UUID]string }

func (a *memoryArchive) Save(_ context.Context, _, content string) (uuid.UUID, error) {
	id := uuid.New()
	if a.saved == nil {
		a.saved = map[uuid.UUID]string{}
	}
	a.saved[id] = content
	return id, nil
}

func (a *memoryArchive) Load(_ context.Context, id uuid.UUID) (string, error) {
	content, ok := a.saved[id]
	if !ok {
		return "", ops.Rule("找不到存档")
	}
	return content, nil
}

func call(id, name, args string) ai.ToolCall { return ai.ToolCall{ID: id, Name: name, Arguments: args} }

// toolLoop 组一个带 read_tool_result 和 compact 的循环；Execute 对 big 返回 text。
func toolLoop(model ai.Model, text string) *ai.Loop {
	return &ai.Loop{
		Model: model, System: ai.Message{Role: ai.RoleSystem, Content: "s"},
		Tools: append([]ops.Tool{{Name: "big"}}, ai.LoopTools...),
		Execute: func(context.Context, ai.ToolCall) (json.RawMessage, error) {
			return json.RawMessage(text), nil
		},
	}
}

func toolMessage(history []ai.Message, id string) ai.Message {
	for _, m := range history {
		if m.Role == ai.RoleTool && m.ToolCallID == id {
			return m
		}
	}
	return ai.Message{}
}

func TestLoopArchivesOversizeResultAndReadsItInSegments(t *testing.T) {
	text := strings.Repeat("甲", 4000) + strings.Repeat("乙", 16000)
	model := &stepModel{steps: []func() (ai.Message, error){
		reply(ai.Message{ToolCalls: []ai.ToolCall{call("c1", "big", "{}")}}),
		reply(ai.Message{ToolCalls: []ai.ToolCall{
			call("r1", ai.ReadToolResultName, `{"tool_call_id":"c1"}`),
			call("r2", ai.ReadToolResultName, `{"tool_call_id":"c1","offset":4000}`),
			call("r3", ai.ReadToolResultName, `{"tool_call_id":"c1","offset":20000}`),
			call("r4", ai.ReadToolResultName, `{"tool_call_id":"别人的"}`),
		}}),
		reply(ai.Message{Content: "完"}),
	}}
	archive := &memoryArchive{}
	loop := toolLoop(model, text)
	loop.Archive = archive
	history, err := loop.Run(context.Background(), question)
	if err != nil {
		t.Fatal(err)
	}
	stored := toolMessage(history, "c1")
	if stored.ArchiveID == nil || archive.saved[*stored.ArchiveID] != text {
		t.Fatalf("archive id = %v, saved = %d runes", stored.ArchiveID, len([]rune(archive.saved[*stored.ArchiveID])))
	}
	if !strings.HasPrefix(stored.Content, strings.Repeat("甲", ai.ArchivePreviewRunes)+"（") || strings.Contains(stored.Content, "乙") ||
		!strings.Contains(stored.Content, "完整结果共 20000 字") || !strings.Contains(stored.Content, ai.ReadToolResultName) {
		t.Fatalf("preview message = %.60s…%s", stored.Content, string([]rune(stored.Content)[ai.ArchivePreviewRunes:]))
	}
	first := toolMessage(history, "r1")
	if !strings.HasPrefix(first.Content, strings.Repeat("甲", 4000)+strings.Repeat("乙", 12000)+"\n") ||
		!strings.Contains(first.Content, "还剩 4000 字，下一段 offset=16000") {
		t.Fatalf("segment 1 tail = %s", string([]rune(first.Content)[len([]rune(first.Content))-40:]))
	}
	second := toolMessage(history, "r2")
	if second.Content != strings.Repeat("乙", 16000)+"\n（已读完）" || second.ArchiveID != nil {
		t.Fatalf("segment 2 = %d runes, archive id %v", len([]rune(second.Content)), second.ArchiveID)
	}
	if got := toolMessage(history, "r3").Content; !strings.Contains(got, "offset 超出范围") || !strings.Contains(got, "共 20000 字") {
		t.Fatalf("out of range offset = %q", got)
	}
	if got := toolMessage(history, "r4").Content; !strings.Contains(got, "没有编号为 别人的 的工具结果") {
		t.Fatalf("foreign id = %q", got)
	}
	if len(archive.saved) != 1 {
		t.Fatalf("archive holds %d results, want 1 (read_tool_result is not archived)", len(archive.saved))
	}
}

func TestLoopWithoutArchiveTruncatesLikeBefore(t *testing.T) {
	text := strings.Repeat("甲", 20000)
	model := &stepModel{steps: []func() (ai.Message, error){
		reply(ai.Message{ToolCalls: []ai.ToolCall{call("c1", "big", "{}")}}),
		reply(ai.Message{Content: "完"}),
	}}
	history, err := toolLoop(model, text).Run(context.Background(), question)
	if err != nil {
		t.Fatal(err)
	}
	stored := toolMessage(history, "c1")
	if stored.Content != ai.TruncateToolResult(text) || stored.ArchiveID != nil {
		t.Fatalf("content = %d runes, archive id %v", len([]rune(stored.Content)), stored.ArchiveID)
	}
}

// readTool 是只带 read_tool_result 的工具列表：占位只在有它时做；定义写得短，免得工具定义占掉估算。
var readTool = []ops.Tool{{Name: ai.ReadToolResultName}}

func elideMessages() []ai.Message {
	return []ai.Message{
		{Role: ai.RoleSystem, Content: "系"}, userN(10),
		callsN("c1", "c2", "c3"), toolResultN("c1", 300), toolResultN("c2", 300), toolResultN("c3", 300),
		callsN("c4", "c5", "c6", "c7"), toolResultN("c4", 900), toolResultN("c5", 40), toolResultN("c6", 40), toolResultN("c7", 40),
	}
}

// 超过阈值时从最早的工具结果起换占位；最近 3 条和模型还没看过的不换；换完不再超就不写摘要；传进来的消息不改。
func TestCompactElidesOldToolResultsBeforeSummarizing(t *testing.T) {
	model := &summaryModel{}
	c := &ai.Compactor{Config: ai.CompactConfig{Window: 1500, Reserve: 100, KeepRecent: 300}, Model: model}
	messages := elideMessages()
	out, compaction, err := c.Compact(context.Background(), messages, readTool)
	if err != nil || compaction != nil || len(model.requests) != 0 {
		t.Fatalf("compaction=%v err=%v summary calls=%d", compaction, err, len(model.requests))
	}
	for _, id := range []string{"c1", "c2", "c3"} {
		want := "（已省略，编号 " + id + "，可用 read_tool_result 重读）"
		if got := toolMessage(out, id).Content; got != want {
			t.Fatalf("%s = %q, want the placeholder", id, got)
		}
	}
	for _, id := range []string{"c4", "c5", "c6", "c7"} {
		if got := toolMessage(out, id).Content; len([]rune(got)) < 40 {
			t.Fatalf("%s was replaced: %q", id, got)
		}
	}
	if len([]rune(toolMessage(messages, "c1").Content)) != 300 {
		t.Fatal("the input messages were modified")
	}
}

// 估算降到阈值的 80% 就停：后面的旧结果保持原文。
func TestCompactElisionStopsAtEightyPercent(t *testing.T) {
	messages := []ai.Message{
		{Role: ai.RoleSystem, Content: "系"}, userN(10),
		callsN("c1", "c2", "c3"), toolResultN("c1", 900), toolResultN("c2", 900), toolResultN("c3", 900),
		callsN("c4", "c5", "c6"), toolResultN("c4", 40), toolResultN("c5", 40), toolResultN("c6", 40),
	}
	c := &ai.Compactor{Config: ai.CompactConfig{Window: 2000, Reserve: 100, KeepRecent: 300}, Model: &summaryModel{}}
	out, _, err := c.Compact(context.Background(), messages, readTool)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(toolMessage(out, "c1").Content, "（已省略") || !strings.HasPrefix(toolMessage(out, "c2").Content, "（已省略") {
		t.Fatal("the two earliest results were not replaced")
	}
	if len([]rune(toolMessage(out, "c3").Content)) != 900 {
		t.Fatal("c3 was replaced although the estimate was already under 80% of the threshold")
	}
}

// 当前请求落在摘要范围里时，摘要后面原样放一份；摘要开头声明仅供参考。
func TestCompactKeepsTheCurrentRequestAfterTheSummary(t *testing.T) {
	request := ai.Message{Role: ai.RoleUser, Content: "请求：查一下王姐" + textN(300)}
	messages := []ai.Message{
		{Role: ai.RoleSystem, Content: "系"}, request, callsN("c1"), toolResultN("c1", 400), answerN(300),
	}
	out, compaction := compact(newCompactor(&summaryModel{}), messages, nil)
	if compaction == nil || len(out) != 4 {
		t.Fatalf("compaction = %v, messages = %d", compaction, len(out))
	}
	if !strings.HasPrefix(out[1].Content, ai.SummaryPrefix) || !strings.Contains(ai.SummaryPrefix, "仅供参考") {
		t.Fatalf("summary message = %.40s", out[1].Content)
	}
	if out[2].Role != ai.RoleUser || out[2].Content != request.Content || compaction.Request != request.Content {
		t.Fatalf("message after the summary = %+v", out[2])
	}
	if out[3].Role != ai.RoleAssistant {
		t.Fatalf("kept message = %+v", out[3])
	}
}

func TestCompactFilterSkipsNonRequestMessages(t *testing.T) {
	request := ai.Message{Role: ai.RoleUser, Content: "真请求" + textN(300)}
	note := ai.Message{Role: ai.RoleUser, Content: "【草稿结果】" + textN(10)}
	messages := []ai.Message{{Role: ai.RoleSystem, Content: "系"}, request, answerN(300), note, answerN(400), userN(10)}
	c := newCompactor(&summaryModel{})
	c.Request = func(m ai.Message) bool {
		return !strings.HasPrefix(m.Content, "【草稿结果】") && len([]rune(m.Content)) > 100
	}
	_, compaction, err := c.Compact(context.Background(), messages, nil)
	if err != nil || compaction == nil || compaction.Request != request.Content {
		t.Fatalf("compaction = %+v, err = %v", compaction, err)
	}
}

func TestCompactConfigIsLookedUpByModelName(t *testing.T) {
	restore := ai.SetModelCompactConfig("tiny-model", ai.CompactConfig{Window: 1000, Reserve: 100, KeepRecent: 300})
	defer restore()
	if got := ai.CompactConfigFor("tiny-model"); got.Window != 1000 {
		t.Fatalf("table model = %+v", got)
	}
	if got := ai.CompactConfigFor("no-such-model"); got != ai.DefaultCompactConfig() {
		t.Fatalf("unknown model = %+v, want the default", got)
	}
	messages := []ai.Message{{Role: ai.RoleSystem, Content: "系"}, userN(300), answerN(300), userN(300)}
	for name, wantCompaction := range map[string]bool{"tiny-model": true, "no-such-model": false} {
		c := &ai.Compactor{Model: namedModel{name: name, Model: &summaryModel{}}}
		_, compaction, err := c.Compact(context.Background(), messages, nil)
		if err != nil || (compaction != nil) != wantCompaction {
			t.Fatalf("%s: compaction = %v, err = %v", name, compaction, err)
		}
	}
}

type namedModel struct {
	ai.Model
	name string
}

func (m namedModel) ModelName() string { return m.name }

var overflow = &ai.ModelError{Status: 400, ContextTooLong: true}

func longHistory() []ai.Message {
	var history []ai.Message
	for i := 0; i < 4; i++ {
		history = append(history, ai.Message{Role: ai.RoleUser, Content: fmt.Sprintf("问%d", i)}, ai.Message{Role: ai.RoleAssistant, Content: fmt.Sprintf("答%d", i)})
	}
	return append(history, ai.Message{Role: ai.RoleUser, Content: "最后的问题"})
}

func TestLoopCompactsAndRetriesOnceWhenTheContextIsTooLong(t *testing.T) {
	model := &stepModel{steps: []func() (ai.Message, error){
		failWith(overflow),
		reply(ai.Message{Content: "## 目标\n摘要"}),
		reply(ai.Message{Content: "好了"}),
	}}
	loop := toolLoop(model, "")
	history, err := loop.Run(context.Background(), longHistory())
	if err != nil || history[len(history)-1].Content != "好了" || len(model.calls) != 3 {
		t.Fatalf("history tail = %+v, err = %v, calls = %d", history[len(history)-1], err, len(model.calls))
	}
	retried := model.calls[2]
	if retried[1].Content != ai.SummaryPrefix+"## 目标\n摘要" || retried[2].Content != "问2" || retried[6].Content != "最后的问题" || len(retried) != 2+ai.KeepRecentMessages {
		t.Fatalf("retried request has %d messages, second = %q, last = %q", len(retried), retried[2].Content, retried[len(retried)-1].Content)
	}
}

func TestLoopStopsWhenTheContextIsStillTooLongAfterOneRetry(t *testing.T) {
	model := &stepModel{steps: []func() (ai.Message, error){
		failWith(overflow), reply(ai.Message{Content: "## 目标\n摘要"}), failWith(overflow), reply(ai.Message{Content: "不该走到这里"}),
	}}
	_, err := toolLoop(model, "").Run(context.Background(), longHistory())
	if !errors.Is(err, ai.ErrContextTooLong) || len(model.calls) != 3 || err.Error() != "上下文太长，压缩后仍然超长" {
		t.Fatalf("err = %v, calls = %d", err, len(model.calls))
	}
}

func TestLoopStopsWhenTheOverflowCompactionFails(t *testing.T) {
	model := &stepModel{steps: []func() (ai.Message, error){failWith(overflow), failWith(errors.New("boom"))}}
	_, err := toolLoop(model, "").Run(context.Background(), longHistory())
	if !errors.Is(err, ai.ErrContextTooLong) || len(model.calls) != 2 {
		t.Fatalf("err = %v, calls = %d", err, len(model.calls))
	}
}

// 上下文超过阈值、摘要又失败：主模型一次都没调，循环以 ErrCompactionFailed 结束。
func TestLoopEndsWithErrCompactionFailedWithoutCallingTheMainModel(t *testing.T) {
	model := &stepModel{steps: []func() (ai.Message, error){failWith(errors.New("boom"))}}
	loop := toolLoop(model, "")
	loop.Compaction = ai.CompactConfig{Window: 600, Reserve: 100, KeepRecent: 100}
	history := []ai.Message{userN(300), answerN(300), userN(300)}
	_, err := loop.Run(context.Background(), history)
	if !errors.Is(err, ai.ErrCompactionFailed) || len(model.calls) != 1 {
		t.Fatalf("err = %v, calls = %d (only the summary call is allowed)", err, len(model.calls))
	}
	if system := model.calls[0][0].Content; !strings.Contains(system, "压缩成一份结构化摘要") {
		t.Fatalf("the only call was not the summary: %.40s", system)
	}
}

func TestLoopCompactToolCompactsAfterTheWholeBatch(t *testing.T) {
	model := &stepModel{steps: []func() (ai.Message, error){
		reply(ai.Message{ToolCalls: []ai.ToolCall{call("c1", "compact", "{}"), call("c2", "big", "{}")}}),
		reply(ai.Message{Content: "## 目标\n摘要"}),
		reply(ai.Message{Content: "好了"}),
	}}
	loop := toolLoop(model, "第二个工具的结果")
	var recorded *ai.Compaction
	loop.OnCompact = func(history []ai.Message, c *ai.Compaction, _ []int) []ai.Message {
		recorded = c
		return append(history, ai.Message{Role: ai.RoleCompaction, Summary: c.Summary})
	}
	history, err := loop.Run(context.Background(), longHistory())
	if err != nil || len(model.calls) != 3 {
		t.Fatalf("err = %v, calls = %d", err, len(model.calls))
	}
	// 压缩发生在这一批的两个结果都写进 history 之后：压缩后的请求末尾带着这两个结果。
	after := model.calls[2]
	if !strings.HasPrefix(after[1].Content, ai.SummaryPrefix) || after[len(after)-2].ToolCallID != "c1" ||
		after[len(after)-1].ToolCallID != "c2" || after[len(after)-1].Content != "第二个工具的结果" {
		t.Fatalf("request after the compaction ends with %+v", after[len(after)-2:])
	}
	if recorded == nil || history[len(history)-2].Role != ai.RoleCompaction {
		t.Fatalf("compaction recorded = %v, history tail = %+v", recorded, history[len(history)-2:])
	}
}

func TestLoopCompactToolFailureOnlyLogs(t *testing.T) {
	model := &stepModel{steps: []func() (ai.Message, error){
		reply(ai.Message{ToolCalls: []ai.ToolCall{call("c1", "compact", "{}")}}),
		failWith(errors.New("boom")),
		reply(ai.Message{Content: "好了"}),
	}}
	history, err := toolLoop(model, "").Run(context.Background(), longHistory())
	if err != nil || history[len(history)-1].Content != "好了" {
		t.Fatalf("err = %v, tail = %+v", err, history[len(history)-1])
	}
	if len(model.calls) != 3 || model.calls[2][len(model.calls[2])-1].ToolCallID != "c1" {
		t.Fatalf("the original context was not sent after the failed compaction (calls = %d)", len(model.calls))
	}
}

func TestOpenAIFlagsContextTooLong(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		body   string
		want   bool
	}{
		"code":     {400, `{"error":{"message":"x","type":"invalid_request_error","code":"context_length_exceeded"}}`, true},
		"message":  {400, `{"error":{"message":"This model's maximum context length is 131072 tokens.","type":"invalid_request_error","code":null}}`, true},
		"length":   {400, `{"error":{"message":"Please reduce the context length","type":"invalid_request_error","code":null}}`, true},
		"other400": {400, `{"error":{"message":"bad tool schema","type":"invalid_request_error","code":null}}`, false},
		"500":      {500, `{"error":{"message":"maximum context length","type":"server_error","code":null}}`, false},
	} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			_, err := ai.NewOpenAIModel(ai.OpenAIConfig{BaseURL: server.URL, APIKey: "k"}).Chat(context.Background(), question, nil)
			var modelErr *ai.ModelError
			if !errors.As(err, &modelErr) || modelErr.ContextTooLong != tc.want || strings.Contains(err.Error()+modelErr.Err.Error(), "reduce") {
				t.Fatalf("err = %v, ContextTooLong = %v, want %v", err, modelErr != nil && modelErr.ContextTooLong, tc.want)
			}
		})
	}
}

func TestLoopReadToolResultRejectsBadArguments(t *testing.T) {
	model := &stepModel{steps: []func() (ai.Message, error){
		reply(ai.Message{ToolCalls: []ai.ToolCall{
			call("r1", ai.ReadToolResultName, `{"offset":0}`),
			call("r2", ai.ReadToolResultName, `{"tool_call_id":"c1","offset":-1}`),
		}}),
		reply(ai.Message{Content: "完"}),
	}}
	history, err := toolLoop(model, "x").Run(context.Background(), question)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"r1", "r2"} {
		if got := toolMessage(history, id).Content; !strings.Contains(got, "参数应为 tool_call_id（字符串）和 offset（不小于 0 的整数）") {
			t.Fatalf("%s result = %q", id, got)
		}
	}
}

func bigResults(sizes ...int) []ai.Message {
	messages := []ai.Message{{Role: ai.RoleSystem, Content: "系"}, userN(10)}
	var ids []string
	for i := range sizes {
		ids = append(ids, fmt.Sprintf("c%d", i+1))
	}
	messages = append(messages, callsN(ids...))
	for i, n := range sizes {
		messages = append(messages, toolResultN(ids[i], n))
	}
	return append(messages, answerN(5))
}

// 最近 3 条工具结果不换：旧的换完仍高于目标，也只换到倒数第 4 条为止。KeepRecent 很大，不会走到摘要。
func TestCompactElisionKeepsTheRecentResultsEvenWhenStillOverTarget(t *testing.T) {
	c := &ai.Compactor{Config: ai.CompactConfig{Window: 3000, Reserve: 100, KeepRecent: 1000000}, Model: &summaryModel{}}
	out, _, err := c.Compact(context.Background(), bigResults(900, 900, 900, 900, 900), readTool)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"c1", "c2"} {
		if !strings.HasPrefix(toolMessage(out, id).Content, "（已省略") {
			t.Fatalf("%s was not replaced", id)
		}
	}
	for _, id := range []string{"c3", "c4", "c5"} {
		if len([]rune(toolMessage(out, id).Content)) != 900 {
			t.Fatalf("%s is one of the 3 most recent results and must stay", id)
		}
	}
}

// 工具列表里没有 read_tool_result 时模型没法重读，一条也不换。
func TestCompactElisionNeedsTheReadTool(t *testing.T) {
	c := &ai.Compactor{Config: ai.CompactConfig{Window: 3000, Reserve: 100, KeepRecent: 1000000}, Model: &summaryModel{}}
	out, _, err := c.Compact(context.Background(), bigResults(900, 900, 900, 900, 900), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"c1", "c2", "c3", "c4", "c5"} {
		if len([]rune(toolMessage(out, id).Content)) != 900 {
			t.Fatalf("%s was replaced without a read tool", id)
		}
	}
}

// 比占位还短的结果换了反而变长，不换。
func TestCompactElisionSkipsResultsShorterThanThePlaceholder(t *testing.T) {
	c := &ai.Compactor{Config: ai.CompactConfig{Window: 3000, Reserve: 100, KeepRecent: 1000000}, Model: &summaryModel{}}
	out, _, err := c.Compact(context.Background(), bigResults(3, 900, 900, 900, 900, 900), readTool)
	if err != nil {
		t.Fatal(err)
	}
	if got := toolMessage(out, "c1").Content; len([]rune(got)) != 3 {
		t.Fatalf("c1 = %q, a short result must stay", got)
	}
	if !strings.HasPrefix(toolMessage(out, "c2").Content, "（已省略") {
		t.Fatal("c2 was not replaced")
	}
}

// 只靠占位就降到阈值以下：发给模型的是占位，没有摘要调用，返回的 history 里仍是原文。
func TestLoopSendsElidedResultsButKeepsTheOriginalsInHistory(t *testing.T) {
	model := &stepModel{steps: []func() (ai.Message, error){reply(ai.Message{Content: "好"})}}
	loop := toolLoop(model, "")
	loop.Compaction = ai.CompactConfig{Window: 3000, Reserve: 100, KeepRecent: 1000000}
	input := bigResults(900, 900, 900, 900, 900)
	input = append(input, userN(5))
	history, err := loop.Run(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}
	if len(model.calls) != 1 {
		t.Fatalf("model calls = %d, want 1 (no summary call)", len(model.calls))
	}
	sent := model.calls[0]
	for _, id := range []string{"c1", "c2"} {
		if !strings.HasPrefix(toolMessage(sent, id).Content, "（已省略") {
			t.Fatalf("%s was sent as the original", id)
		}
	}
	for _, id := range []string{"c1", "c2", "c3", "c4", "c5"} {
		if len([]rune(toolMessage(history, id).Content)) != 900 {
			t.Fatalf("%s in the returned history is not the original", id)
		}
	}
}

// 占位后仍超阈值进摘要：摘要请求里是原结果，保留下来的消息也是原文（占位不进 history）。
func TestCompactSummarizesAndKeepsTheOriginalResultsAfterElision(t *testing.T) {
	model := &summaryModel{}
	c := &ai.Compactor{Config: ai.CompactConfig{Window: 3000, Reserve: 100, KeepRecent: 1500}, Model: model}
	messages := []ai.Message{{Role: ai.RoleSystem, Content: "系"}, userN(10)}
	for i := 1; i <= 10; i++ {
		id := fmt.Sprintf("c%d", i)
		messages = append(messages, callsN(id), toolResultN(id, 1000))
	}
	messages = append(messages, answerN(5))
	out, compaction, err := c.Compact(context.Background(), messages, readTool)
	if err != nil || compaction == nil || len(model.requests) != 1 {
		t.Fatalf("err = %v, compaction = %v, summary calls = %d", err, compaction, len(model.requests))
	}
	var asked strings.Builder
	asked.WriteString(model.requests[0][len(model.requests[0])-1].Content)
	if !strings.Contains(asked.String(), "[工具结果] 字字字字") || strings.Contains(asked.String(), "已省略") {
		t.Fatalf("the summary request does not carry the original results: %.300q", asked.String())
	}
	kept := 0
	for _, m := range out {
		if m.Role == ai.RoleTool {
			kept++
			if len([]rune(m.Content)) != 1000 {
				t.Fatalf("kept result %s is not the original: %.30q", m.ToolCallID, m.Content)
			}
		}
	}
	if kept == 0 {
		t.Fatal("no tool result was kept")
	}
}

// 员工对话的 sources 不含循环自己的 read_tool_result 和 compact。
func TestChatSourcesSkipLoopTools(t *testing.T) {
	s := optest.OpenShop(t)
	fake := &aitest.Model{Handler: func(_ context.Context, call int, _ []ai.Message, _ []ops.Tool) (ai.Message, error) {
		switch call {
		case 1:
			return ai.Message{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{
				{ID: "a", Name: "get_me", Arguments: "{}"},
				{ID: "b", Name: ai.ReadToolResultName, Arguments: `{"tool_call_id":"a"}`},
				{ID: "c", Name: ai.CompactToolName, Arguments: "{}"},
			}}, nil
		case 2:
			return assistant("## 目标\n摘要"), nil
		}
		return assistant("好"), nil
	}}
	s.SetAIModel(fake)
	r := chatCall(t, s, s.Owner, []map[string]any{user("我是谁")})
	if r.Status != http.StatusOK {
		t.Fatalf("chat = %d %v", r.Status, r.Body)
	}
	sources := r.Body["sources"].([]any)
	if len(sources) != 1 || sources[0].(map[string]any)["tool"] != "get_me" {
		t.Fatalf("sources = %v", sources)
	}
}
