package ai_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/optest"
)

func askWithMCP(t *testing.T, s *optest.Shop, model *funcModel, m *ai.MCP, check func(context.Context, []string) error) ai.Answer {
	t.Helper()
	s.SetAIModel(model)
	answer, err := newChat(s).WithMCP(m, check).WithDelegate(model, nil).Ask(context.Background(), s.MustCaller(s.Owner), nil, []ai.Message{{Role: ai.RoleUser, Content: "这个月业绩比上个月掉了多少"}})
	if err != nil {
		t.Fatal(err)
	}
	return answer
}

func TestChatWithoutMCPIsByteIdenticalToBefore(t *testing.T) {
	s := optest.OpenShop(t)
	plain := script(assistant("好。"))
	askWithSubRun(t, s, s.Owner, plain, script())
	withNil := script(assistant("好。"))
	askWithMCP(t, s, withNil, nil, nil)
	if !slices.Equal(toolNames(plain.toolList(1)), toolNames(withNil.toolList(1))) {
		t.Fatalf("tools differ: %v vs %v", toolNames(plain.toolList(1)), toolNames(withNil.toolList(1)))
	}
	a, _ := json.Marshal(plain.request(1))
	b, _ := json.Marshal(withNil.request(1))
	if string(a) != string(b) {
		t.Fatalf("requests differ:\n%s\n%s", a, b)
	}
	// 没有外部工具时，系统提示里没有「外部工具」区块（tool_search 现在可能因为按需取用的起草工具而在，tool-trim，#568）。
	if strings.Contains(withNil.request(1)[0].Content, "外部工具") {
		t.Fatal("the prompt must not carry an external tools block without MCP")
	}
}

func TestChatMCPToolListPromptSourcesAndNoDrafts(t *testing.T) {
	s := optest.OpenShop(t)
	f := newFakeMCP(t, trendsTool)
	m := parseMCP(t, serverConfig("fake", f, []string{"chat"}, trendsTool))
	model := script(searchCall("s1", "mcp__fake__hair_trends"), mcpCall("c1", "mcp__fake__hair_trends", `{"topic":"烫发"}`), assistant("空气感刘海。"))
	answer := askWithMCP(t, s, model, m, allowAll)

	names := toolNames(model.toolList(1))
	i := slices.Index(names, ai.ToolSearchName)
	if i < 1 || names[i-1] != ai.LoadSkillName || names[i+1] != ai.ReadToolResultName {
		t.Fatalf("tools = %v, want tool_search right after load_skill and before the loop tools", names)
	}
	if !slices.Contains(toolNames(model.toolList(2)), "mcp__fake__hair_trends") || slices.Contains(toolNames(model.toolList(1)), "mcp__fake__hair_trends") {
		t.Fatal("the fetched tool must appear from the next round only")
	}
	system := model.request(1)[0].Content
	if !strings.Contains(system, "mcp__fake__hair_trends") || strings.Contains(system, trendsTool.description) {
		t.Fatalf("the prompt must list the tool name only:\n%s", system)
	}
	// 外部调用算 Sources，tool_search 不算；外部工具不起草。
	if len(answer.Sources) != 1 || answer.Sources[0].Tool != "mcp__fake__hair_trends" || !answer.Sources[0].OK {
		t.Fatalf("sources = %+v", answer.Sources)
	}
	if len(answer.Drafts) != 0 {
		t.Fatalf("drafts = %+v, an external tool must not draft", answer.Drafts)
	}
}

func TestChatDelegateSubRunsGetNoMCP(t *testing.T) {
	s := optest.OpenShop(t)
	f := newFakeMCP(t, trendsTool)
	m := parseMCP(t, serverConfig("fake", f, []string{"chat"}, trendsTool))
	parent := script(delegateCall("d1", "查"), assistant("好。"))
	child := script(mcpCall("c1", "mcp__fake__hair_trends", `{"topic":"烫发"}`), assistant("没有"))
	s.SetAIModel(parent)
	if _, err := newChat(s).WithMCP(m, allowAll).WithDelegate(child, nil).Ask(context.Background(), s.MustCaller(s.Owner), nil, []ai.Message{{Role: ai.RoleUser, Content: "查"}}); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(toolNames(parent.toolList(1)), ai.ToolSearchName) {
		t.Fatal("the parent run lost tool_search")
	}
	for _, name := range toolNames(child.toolList(1)) {
		if name == ai.ToolSearchName || strings.HasPrefix(name, ai.MCPToolPrefix) {
			t.Fatalf("the sub run has an external tool: %s", name)
		}
	}
	if _, calls := f.counts(); calls != 0 {
		t.Fatal("the sub run reached the external server")
	}
}
