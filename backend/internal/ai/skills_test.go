package ai_test

import (
	"context"
	"net/http"
	"regexp"
	"slices"
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ai/aitest"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
)

// 技能正文里用反引号包起来的词都是工具名，必须是注册表里开放给 AI 的操作；compose_draft 不在注册表的操作里，单独认。各类运行真拿得到，对话见 TestChatLoadSkill，门店和员工运行见 storeai 的 TestSkillToolsAvailableInEveryRun。
func TestSkillBodiesNameRealTools(t *testing.T) {
	s := optest.OpenShop(t)
	known := map[string]bool{ops.ComposeDraft: true}
	for _, op := range s.Registry.Operations() {
		if op.AI != ops.AINone {
			known[op.Name] = true
		}
	}
	quoted := regexp.MustCompile("`([a-z_]+)`")
	for _, skill := range ai.Skills() {
		matches := quoted.FindAllStringSubmatch(skill.Body, -1)
		if len(matches) == 0 {
			t.Fatalf("skill %s names no tool", skill.Name)
		}
		for _, match := range matches {
			if !known[match[1]] {
				t.Fatalf("skill %s names %q, which is not an AI tool", skill.Name, match[1])
			}
		}
	}
}

// 员工对话：load_skill 紧挨在 LoopTools 之前，调用得到技能正文，不进 sources；不适用的名字得到规则错误并列出可用名。
func TestChatLoadSkill(t *testing.T) {
	s := optest.OpenShop(t)
	fake := &aitest.Model{Handler: func(_ context.Context, call int, _ []ai.Message, _ []ops.Tool) (ai.Message, error) {
		switch call {
		case 1:
			return ai.Message{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{
				{ID: "a", Name: ai.LoadSkillName, Arguments: `{"name":"groupbuy"}`},
				{ID: "b", Name: ai.LoadSkillName, Arguments: `{"name":"没有这份"}`},
				{ID: "c", Name: "get_me", Arguments: "{}"},
			}}, nil
		}
		return assistant("好"), nil
	}}
	s.SetAIModel(fake)
	r := chatCall(t, s, s.Owner, []map[string]any{user("团购怎么开单")})
	if r.Status != http.StatusOK {
		t.Fatalf("chat = %d %v", r.Status, r.Body)
	}
	if sources := r.Body["sources"].([]any); len(sources) != 1 || sources[0].(map[string]any)["tool"] != "get_me" {
		t.Fatalf("sources = %v", sources)
	}
	requests := fake.Requests()
	names := toolNames(requests[0].Tools)
	loop := len(ai.LoopTools)
	if len(names) < loop+3 || names[len(names)-loop-2] != ai.LoadSkillName || names[len(names)-loop-1] != ai.ToolSearchName || names[len(names)-loop] != ai.ReadToolResultName || names[len(names)-1] != ai.CompactToolName {
		t.Fatalf("tool list tail = %v", names[len(names)-loop-2:])
	}
	// 技能里提到的工具要么直接在工具列表里，要么是按需取用的起草工具（用 tool_search 取，tool-trim，#568）。
	_, deferred := ai.SplitChatTools(s.Registry, s.MustCaller(s.Owner), nil)
	callable := append(slices.Clone(names), toolNames(deferred)...)
	quoted := regexp.MustCompile("`([a-z_]+)`")
	for _, skill := range ai.SkillsFor(ai.RunKindChat) {
		for _, match := range quoted.FindAllStringSubmatch(skill.Body, -1) {
			if !slices.Contains(callable, match[1]) {
				t.Fatalf("skill %s names %q, which the chat run cannot call", skill.Name, match[1])
			}
		}
	}
	var body string
	for _, skill := range ai.Skills() {
		if skill.Name == "groupbuy" {
			body = skill.Body
		}
	}
	var got = map[string]string{}
	for _, m := range requests[1].Messages {
		if m.Role == ai.RoleTool {
			got[m.ToolCallID] = m.Content
		}
	}
	if got["a"] != body {
		t.Fatalf("load_skill result = %q, want the groupbuy body", got["a"])
	}
	if want := "没有名为 没有这份 的技能；可用的技能：" + "aftersale、daily_close、groupbuy、order_checkout、payroll_explain、revenue_diagnosis、revisit、schedule"; got["b"] != want {
		t.Fatalf("unknown skill result = %q, want %q", got["b"], want)
	}
}
