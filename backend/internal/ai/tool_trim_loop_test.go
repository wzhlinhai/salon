package ai_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ai/aitest"
	"github.com/wzhlinhai/salon/backend/internal/ops"
)

var deferredDraft = ops.Tool{Name: "draft_x", Description: "起草 X", Parameters: map[string]any{"type": "object", "properties": map[string]any{"n": map[string]any{"type": "integer"}}}, Draft: true}

// runDeferredLoop 跑一遍 Loop：工具列表是 own_tool 加 tool_search，draft_x 是按需取用的起草工具（Execute 记下执行过的调用）。
func runDeferredLoop(t *testing.T, run *ai.MCPRun, model *aitest.Model, history []ai.Message) (out []ai.Message, executed []string) {
	t.Helper()
	if history == nil {
		history = []ai.Message{{Role: ai.RoleUser, Content: "查一下"}}
	}
	loop := ai.Loop{
		Model: model, System: ai.Message{Role: ai.RoleSystem, Content: "s"}, MCP: run, Deferred: []ops.Tool{deferredDraft},
		Tools: append([]ops.Tool{ownTool, ai.ToolSearchTool}, ai.LoopTools...),
		Execute: func(_ context.Context, call ai.ToolCall) (json.RawMessage, error) {
			executed = append(executed, call.Name)
			return json.RawMessage(`"ok"`), nil
		},
	}
	out, err := loop.Run(context.Background(), history)
	if err != nil {
		t.Fatal(err)
	}
	return out, executed
}

// 按需起草工具和外部工具共用 tool_search：没取就调是规则错误且不执行；取了追加在末尾；重复取不重复加；不认识的名字被拒。
func TestToolSearchFetchesDeferredDraftAndMCPTools(t *testing.T) {
	f := newFakeMCP(t, trendsTool)
	run := parseMCP(t, serverConfig("fake", f, allKinds, trendsTool)).Open(context.Background(), ai.RunKindChat, allowAll)
	model := script(
		toolCall("c0", "draft_x", `{"n":1}`), // 没取定义就调
		searchCall("s1", "draft_x", "mcp__fake__hair_trends"),
		searchCall("s2", "draft_x"), // 已取过，不重复加
		searchCall("s3", "nope"),
		toolCall("c1", "draft_x", `{"n":2}`),
		assistant("好"),
	)
	history, executed := runDeferredLoop(t, run, model, nil)
	base := []string{"own_tool", ai.ToolSearchName, ai.ReadToolResultName, ai.CompactToolName}
	if got := toolNames(model.Request(1).Tools); !slices.Equal(got, base) {
		t.Fatalf("first round tools = %v, want %v", got, base)
	}
	want := append(slices.Clone(base), "draft_x", "mcp__fake__hair_trends")
	if got := toolNames(model.Request(3).Tools); !slices.Equal(got, want) {
		t.Fatalf("tools after the fetch = %v, want %v", got, want)
	}
	if got := toolNames(model.Request(4).Tools); !slices.Equal(got, want) {
		t.Fatalf("a second fetch changed the list: %v", got)
	}
	results := toolResults(history)
	if !strings.Contains(results[0], "先用 tool_search 取定义：draft_x") {
		t.Fatalf("calling an unfetched draft tool: %q", results[0])
	}
	if !strings.Contains(results[1], "起草 X") || !strings.Contains(results[1], `"n"`) || !strings.Contains(results[1], trendsTool.description) {
		t.Fatalf("tool_search result lacks the definitions: %q", results[1])
	}
	if !strings.Contains(results[3], "没有名为 nope 的可取用工具") || !strings.Contains(results[3], "draft_x") {
		t.Fatalf("unknown name: %q", results[3])
	}
	if !slices.Equal(executed, []string{"draft_x"}) {
		t.Fatalf("executed = %v, want only the fetched call", executed)
	}
	// names 数量不对是规则错误。
	for _, r := range toolResults(func() []ai.Message {
		h, _ := runDeferredLoop(t, run, script(searchCall("s1"), searchCall("s2", "a", "b", "c", "d", "e", "f"), assistant("好")), nil)
		return h
	}()) {
		if r != "参数应为 names（工具名数组，1 到 5 个）" {
			t.Fatalf("a bad tool_search must be a rule error about names: %q", r)
		}
	}
}

// 续跑：取过定义的按需起草工具从 history 里的 tool_search 调用恢复。
func TestDeferredDraftToolsAreRestoredFromHistoryOnResume(t *testing.T) {
	history := []ai.Message{
		{Role: ai.RoleUser, Content: "查一下"},
		searchCall("s1", "draft_x"),
		{Role: ai.RoleTool, ToolCallID: "s1", Content: "定义……"},
		searchCall("s2", "gone"), // 取失败的不恢复
		{Role: ai.RoleTool, ToolCallID: "s2", Content: "没有名为 …"},
		{Role: ai.RoleUser, Content: "继续"},
	}
	model := script(toolCall("c1", "draft_x", `{}`), assistant("好"))
	_, executed := runDeferredLoop(t, nil, model, history)
	if got := toolNames(model.Request(1).Tools); !slices.Equal(got, []string{"own_tool", ai.ToolSearchName, ai.ReadToolResultName, ai.CompactToolName, "draft_x"}) {
		t.Fatalf("resumed tools = %v", got)
	}
	if !slices.Equal(executed, []string{"draft_x"}) {
		t.Fatalf("the resumed call did not go through: %v", executed)
	}
}

// 续跑：先后取过两个按需起草工具，恢复后在列表末尾按原来的顺序。
func TestDeferredDraftToolsResumeInOriginalOrder(t *testing.T) {
	second := ops.Tool{Name: "draft_y", Description: "起草 Y", Parameters: map[string]any{"type": "object"}, Draft: true}
	history := []ai.Message{
		{Role: ai.RoleUser, Content: "查一下"},
		searchCall("s1", "draft_y"),
		{Role: ai.RoleTool, ToolCallID: "s1", Content: "定义……"},
		searchCall("s2", "draft_x"),
		{Role: ai.RoleTool, ToolCallID: "s2", Content: "定义……"},
		{Role: ai.RoleUser, Content: "继续"},
	}
	model := script(assistant("好"))
	loop := ai.Loop{
		Model: model, System: ai.Message{Role: ai.RoleSystem, Content: "s"}, Deferred: []ops.Tool{deferredDraft, second},
		Tools:   append([]ops.Tool{ownTool, ai.ToolSearchTool}, ai.LoopTools...),
		Execute: func(context.Context, ai.ToolCall) (json.RawMessage, error) { return json.RawMessage(`"ok"`), nil },
	}
	if _, err := loop.Run(context.Background(), history); err != nil {
		t.Fatal(err)
	}
	want := []string{"own_tool", ai.ToolSearchName, ai.ReadToolResultName, ai.CompactToolName, "draft_y", "draft_x"}
	if got := toolNames(model.Request(1).Tools); !slices.Equal(got, want) {
		t.Fatalf("resumed tools = %v, want %v", got, want)
	}
}
