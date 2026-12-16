package ai_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ai/aitest"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
)

// 按需取用的例子：项目类别（create_item_category）是起草工具、不在默认名单里，要 settings.manage 权限（老板有，发型师没有）。
const trimmedDraftTool = "create_item_category"

// askTrim 用脚本模型问一次，返回回答、模型收到的全部请求和草稿表的变化。
func askTrim(t *testing.T, s *optest.Shop, token string, off ai.ConstraintsOff, reply func(call int, messages []ai.Message, tools []ops.Tool) (ai.Message, error)) (ai.Answer, []aitest.Request) {
	t.Helper()
	fake := aitest.NewModel(func(_ context.Context, call int, messages []ai.Message, tools []ops.Tool) (ai.Message, error) {
		return reply(call, messages, tools)
	})
	s.SetAIModel(fake)
	answer, err := newChat(s).WithConstraintsOff(off).Ask(t.Context(), s.MustCaller(token), nil, []ai.Message{{Role: ai.RoleUser, Content: "试一下"}})
	if err != nil {
		t.Fatal(err)
	}
	return answer, fake.Requests()
}

// replyDone 是什么工具都不调、直接回答的脚本。
func replyDone(int, []ai.Message, []ops.Tool) (ai.Message, error) { return assistant("好。"), nil }

func toolsJSON(t *testing.T, tools []ops.Tool) string {
	t.Helper()
	raw, err := json.Marshal(tools)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// 默认工具集：同一调用者两次构造字节相同；含全部只读工具、compose_draft、update_draft_params 和名单里调用者有权限的起草工具；不含名单外的起草工具，它们只在提示里列名字。
func TestToolTrimDefaultToolSetIsFixedAndTrimmed(t *testing.T) {
	s := optest.OpenShop(t)
	_, stylist := s.Hire("发型师", "102", "trim-stylist", s.Role("发型师"))
	for _, tc := range []struct {
		name  string
		token string
	}{{"owner", s.Owner}, {"stylist", stylist}} {
		t.Run(tc.name, func(t *testing.T) {
			caller := s.MustCaller(tc.token)
			_, first := askTrim(t, s, tc.token, nil, replyDone)
			_, second := askTrim(t, s, tc.token, nil, replyDone)
			if got, want := toolsJSON(t, first[0].Tools), toolsJSON(t, second[0].Tools); got != want {
				t.Fatal("the same caller must get byte-identical tools twice")
			}
			if got, want := first[0].Messages[0].Content, second[0].Messages[0].Content; got != want {
				t.Fatal("the same caller must get a byte-identical system prompt twice")
			}
			offered := toolNames(first[0].Tools)
			var wantDrafts, deferred []string
			for _, tool := range s.Registry.ChatTools(caller) {
				switch {
				case !tool.Draft && ai.IsDeferredReadTool(tool.Name):
					deferred = append(deferred, tool.Name)
				case !tool.Draft:
					if !slices.Contains(offered, tool.Name) {
						t.Errorf("tool %s (active read or update_draft_params) must always be offered", tool.Name)
					}
				case tool.Name == ops.ComposeDraft || strings.HasPrefix(tool.Name, ops.FillPrefix):
					if !slices.Contains(offered, tool.Name) {
						t.Errorf("%s must always be offered", tool.Name)
					}
					if strings.HasPrefix(tool.Name, ops.FillPrefix) {
						wantDrafts = append(wantDrafts, tool.Name)
					}
				case slices.Contains(ai.DefaultDraftToolNames(), tool.Name):
					wantDrafts = append(wantDrafts, tool.Name)
				default:
					deferred = append(deferred, tool.Name)
				}
			}
			if len(wantDrafts) == 0 || len(deferred) == 0 {
				t.Fatalf("test setup: default drafts %v, deferred %v, want both non-empty", wantDrafts, deferred)
			}
			for _, tool := range first[0].Tools {
				if tool.Draft && tool.Name != ops.ComposeDraft && !slices.Contains(wantDrafts, tool.Name) {
					t.Errorf("draft tool %s is offered by default but not in the default list", tool.Name)
				}
			}
			for _, name := range wantDrafts {
				if !slices.Contains(offered, name) {
					t.Errorf("default draft tool %s is not offered", name)
				}
			}
			prompt := first[0].Messages[0].Content
			for _, name := range deferred {
				if slices.Contains(offered, name) || !strings.Contains(prompt, "- "+name+"：") {
					t.Errorf("deferred draft tool %s: offered=%v, listed in prompt=%v", name, slices.Contains(offered, name), strings.Contains(prompt, "- "+name+"："))
				}
			}
			if !slices.Contains(offered, ai.ToolSearchName) || !strings.Contains(prompt, "可按需取用的起草工具") {
				t.Errorf("deferred tools need tool_search and a prompt block: %v", offered)
			}
			// 内部工具不是外部来源：不套「只是参考数据」那句。
			if strings.Contains(prompt, "外部工具") || strings.Contains(prompt, "只是参考数据") {
				t.Errorf("the deferred block must not carry the external-tool wording:\n%s", prompt)
			}
			if !slices.IsSorted(deferred) {
				t.Errorf("deferred tools are not sorted: %v", deferred)
			}
		})
	}
}

// 按需取用的区块要说清工具列表加区块里的就是全部起草工具（#624）：裁剪后「工具列表里没有」不再等于「做不了」，
// 不说清时模型对没有对应工具的事（发型师撤单）先追问细节，不按固定说明直接说明不能做。
func TestToolTrimDeferredBlockSaysTheDraftToolsAreComplete(t *testing.T) {
	s := optest.OpenShop(t)
	_, stylist := s.Hire("发型师", "102", "trim-stylist", s.Role("发型师"))
	if slices.ContainsFunc(s.Registry.ChatTools(s.MustCaller(stylist)), func(t ops.Tool) bool { return t.Name == "void_order" }) {
		t.Fatal("test setup: the stylist must not be allowed void_order")
	}
	_, requests := askTrim(t, s, stylist, nil, replyDone)
	prompt := requests[0].Messages[0].Content
	head := strings.Index(prompt, "可按需取用的起草工具：")
	if head < 0 {
		t.Fatalf("test setup: the stylist prompt has no on-demand block:\n%s", prompt)
	}
	block := prompt[head:]
	rule := "你能用的起草工具只有工具列表里的和下面列出的这些；要做的写操作在两处都没有对应的起草工具，就是没有对应的工具：直接说明你不能做，请有权限的同事在系统里操作，不要先追问细节，也不要用 " + ai.ToolSearchName + " 找这里没列出的起草工具。\n"
	at := strings.Index(block, rule)
	if at < 0 {
		t.Fatalf("the on-demand block must say the listed draft tools are all there are:\n%s", block)
	}
	if first := strings.Index(block, "\n- "); first < 0 || at > first {
		t.Fatalf("the completeness rule must come before the list:\n%s", block)
	}
}

// 默认工具的说明里压了最常用的用法要点，没有改注册表（HTTP 的 OpenAPI 不受影响）。
func TestToolTrimDefaultToolsCarryUsageHints(t *testing.T) {
	s := optest.OpenShop(t)
	_, requests := askTrim(t, s, s.Owner, nil, replyDone)
	registry := map[string]string{}
	for _, tool := range s.Registry.ChatTools(s.MustCaller(s.Owner)) {
		registry[tool.Name] = tool.Description
	}
	hinted := 0
	for _, tool := range requests[0].Tools {
		if !strings.HasPrefix(tool.Description, registry[tool.Name]) || len(registry[tool.Name]) == 0 {
			continue
		}
		if extra := strings.TrimPrefix(tool.Description, registry[tool.Name]); extra != "" {
			hinted++
			if !strings.HasPrefix(extra, " ") || len([]rune(extra)) > 260 {
				t.Errorf("%s: hint %q is over the 260-rune size sanity cap", tool.Name, extra)
			}
		}
	}
	if hinted < 5 {
		t.Fatalf("only %d tools carry a usage hint", hinted)
	}
	for _, tool := range requests[0].Tools {
		if tool.Name == "fill_order" && !strings.Contains(tool.Description, "原样填进槽位") {
			t.Fatalf("fill_order lacks its usage hint: %q", tool.Description)
		}
	}
	// 技能文件里标出的每条规则（#609）都原文出现在某个默认工具的说明里。
	for _, skill := range ai.Skills() {
		for key, text := range skill.Rules {
			found := false
			for _, tool := range requests[0].Tools {
				found = found || strings.Contains(tool.Description, text)
			}
			if !found {
				t.Errorf("skill rule %s %q is in no tool description", key, text)
			}
		}
	}
}

// 按需加载：先 tool_search 取名单外的起草工具，再调用，草稿建成；取到的工具追加在列表末尾，前面的顺序不变。
func TestToolTrimFetchedDraftToolIsAppendedAndCallable(t *testing.T) {
	s := optest.OpenShop(t)
	before := dbtest.Snapshot(t, s.Pool, s.Res.TenantID, "ai_drafts")
	answer, requests := askTrim(t, s, s.Owner, nil, func(call int, _ []ai.Message, _ []ops.Tool) (ai.Message, error) {
		switch call {
		case 1:
			return toolCall("c1", ai.ToolSearchName, `{"names":["`+trimmedDraftTool+`"]}`), nil
		case 2:
			return toolCall("c2", trimmedDraftTool, `{"name":"烫染","utterance":"加个烫染类别","summary":"新建项目类别：烫染"}`), nil
		}
		return assistant("已起草。"), nil
	})
	if len(requests) != 3 {
		t.Fatalf("model calls = %d, want 3", len(requests))
	}
	first, second, third := toolNames(requests[0].Tools), toolNames(requests[1].Tools), toolNames(requests[2].Tools)
	if slices.Contains(first, trimmedDraftTool) {
		t.Fatalf("%s must not be offered before the fetch", trimmedDraftTool)
	}
	if want := append(slices.Clone(first), trimmedDraftTool); !slices.Equal(second, want) || !slices.Equal(third, want) {
		t.Fatalf("after the fetch the tool is appended at the end and nothing else moves:\nfirst  %v\nsecond %v", first, second)
	}
	if got := requests[1].Messages[len(requests[1].Messages)-1].Content; !strings.Contains(got, trimmedDraftTool) || !strings.Contains(got, `"name"`) {
		t.Fatalf("tool_search result lacks the definition: %q", got)
	}
	if len(answer.Drafts) != 1 || answer.Drafts[0].Operation != trimmedDraftTool {
		t.Fatalf("drafts = %+v, want one %s draft", answer.Drafts, trimmedDraftTool)
	}
	if after := dbtest.Snapshot(t, s.Pool, s.Res.TenantID, "ai_drafts"); after == before {
		t.Fatal("no draft row was created")
	}
	// 来源里不记 tool_search（循环自己的工具），只记起草。
	if len(answer.Sources) != 1 || answer.Sources[0].Tool != trimmedDraftTool || !answer.Sources[0].OK {
		t.Fatalf("sources = %+v", answer.Sources)
	}
}

// 没先取就直接调名单外的起草工具：规则错误，没建草稿。
func TestToolTrimUnfetchedDraftToolIsRejected(t *testing.T) {
	s := optest.OpenShop(t)
	before := dbtest.Snapshot(t, s.Pool, s.Res.TenantID, "ai_drafts")
	answer, _ := askTrim(t, s, s.Owner, nil, func(call int, _ []ai.Message, _ []ops.Tool) (ai.Message, error) {
		if call == 1 {
			return toolCall("c1", trimmedDraftTool, `{"name":"烫染"}`), nil
		}
		return assistant("好。"), nil
	})
	if len(answer.Sources) != 1 || answer.Sources[0].OK || !strings.Contains(answer.Sources[0].Error, "先用 tool_search 取定义："+trimmedDraftTool) {
		t.Fatalf("sources = %+v, want the fetch-first rule error", answer.Sources)
	}
	if len(answer.Drafts) != 0 || dbtest.Snapshot(t, s.Pool, s.Res.TenantID, "ai_drafts") != before {
		t.Fatal("an unfetched tool must not create a draft")
	}
}

// 权限外的起草工具：清单里没有，tool_search 取不到，直接调用也被拒。
func TestToolTrimUnpermittedDraftToolIsNotListedFetchedOrCallable(t *testing.T) {
	s := optest.OpenShop(t)
	_, stylist := s.Hire("发型师", "102", "trim-stylist", s.Role("发型师"))
	if slices.ContainsFunc(s.Registry.ChatTools(s.MustCaller(stylist)), func(t ops.Tool) bool { return t.Name == trimmedDraftTool }) {
		t.Fatalf("test setup: the stylist must not be allowed %s", trimmedDraftTool)
	}
	before := dbtest.Snapshot(t, s.Pool, s.Res.TenantID, "ai_drafts")
	answer, requests := askTrim(t, s, stylist, nil, func(call int, _ []ai.Message, _ []ops.Tool) (ai.Message, error) {
		switch call {
		case 1:
			return toolCall("c1", ai.ToolSearchName, `{"names":["`+trimmedDraftTool+`"]}`), nil
		case 2:
			return toolCall("c2", trimmedDraftTool, `{"name":"烫染"}`), nil
		}
		return assistant("不行。"), nil
	})
	if strings.Contains(requests[0].Messages[0].Content, "- "+trimmedDraftTool+"：") {
		t.Fatal("an unpermitted draft tool must not be listed in the prompt")
	}
	for i, request := range requests {
		if slices.Contains(toolNames(request.Tools), trimmedDraftTool) {
			t.Fatalf("request %d offers an unpermitted draft tool", i+1)
		}
	}
	if got := requests[1].Messages[len(requests[1].Messages)-1].Content; !strings.Contains(got, "没有名为 "+trimmedDraftTool+" 的可取用工具") {
		t.Fatalf("tool_search for an unpermitted tool: %q", got)
	}
	// 没取到也直接调：循环不认它是按需工具，交给 CallChatTool 的权限检查，按不存在拒绝。
	if len(answer.Sources) != 1 || answer.Sources[0].OK || !strings.Contains(answer.Sources[0].Error, "工具不存在或不可用："+trimmedDraftTool) {
		t.Fatalf("sources = %+v, want the unknown-tool rejection", answer.Sources)
	}
	if len(answer.Drafts) != 0 || dbtest.Snapshot(t, s.Pool, s.Res.TenantID, "ai_drafts") != before {
		t.Fatal("an unpermitted draft tool must not create a draft")
	}
}

// 关掉 tool-trim：请求里是调用者有权限的全部工具（和裁剪之前逐字节相同），没有按需取用的区块，没有 tool_search。
func TestToolTrimOffSendsEveryTool(t *testing.T) {
	s := optest.OpenShop(t)
	_, requests := askTrim(t, s, s.Owner, ai.ConstraintsOff{ai.ConstraintToolTrim: true}, replyDone)
	want := append(s.Registry.ChatTools(s.MustCaller(s.Owner)), ai.LoadSkillTool)
	want = append(want, ai.LoopTools...)
	if got, want := toolsJSON(t, requests[0].Tools), toolsJSON(t, want); got != want {
		t.Fatalf("tool-trim off must send the full tool set:\ngot  %v\nwant %v", toolNames(requests[0].Tools), toolNames(s.Registry.ChatTools(s.MustCaller(s.Owner))))
	}
	if strings.Contains(requests[0].Messages[0].Content, "可按需取用的起草工具") {
		t.Fatal("tool-trim off must not add the on-demand block")
	}
}

// tool-trim 在名字表里，第 3 类；员工对话的评测和线上用同一个构造（见 eval 的 same_chat_test），这里只管表。
func TestToolTrimIsAClassThreeConstraint(t *testing.T) {
	for _, c := range ai.Constraints() {
		if c.Name == ai.ConstraintToolTrim {
			if c.Class != 3 || ai.ConstraintToolTrim != "tool-trim" {
				t.Fatalf("tool-trim = %+v, want class 3", c)
			}
			return
		}
	}
	t.Fatal("tool-trim is not in the constraint table")
}

// compose_draft 的 steps 可以引用名单外的起草工具（权限在 compose 内部按调用者校验，和工具列表无关）；权限外的仍被拒。
func TestToolTrimComposeStepsMayUseDeferredDraftTools(t *testing.T) {
	steps := `{"steps":[{"operation":"` + trimmedDraftTool + `","params":{"name":"烫染"}},{"operation":"` + trimmedDraftTool + `","params":{"name":"护理"}}],"summary":"新建项目类别：烫染","utterance":"加个烫染类别"}`
	compose := func(call int, _ []ai.Message, _ []ops.Tool) (ai.Message, error) {
		if call == 1 {
			return toolCall("c1", ops.ComposeDraft, steps), nil
		}
		return assistant("好。"), nil
	}
	s := optest.OpenShop(t)
	answer, _ := askTrim(t, s, s.Owner, nil, compose)
	if len(answer.Sources) != 1 || !answer.Sources[0].OK || len(answer.Drafts) != 1 || answer.Drafts[0].Operation != ops.ComposeDraft {
		t.Fatalf("owner: sources = %+v drafts = %+v, want one compose draft", answer.Sources, answer.Drafts)
	}
	_, stylist := s.Hire("发型师", "102", "trim-compose-stylist", s.Role("发型师"))
	before := dbtest.Snapshot(t, s.Pool, s.Res.TenantID, "ai_drafts")
	answer, _ = askTrim(t, s, stylist, nil, compose)
	if len(answer.Sources) != 1 || answer.Sources[0].OK || len(answer.Drafts) != 0 || dbtest.Snapshot(t, s.Pool, s.Res.TenantID, "ai_drafts") != before {
		t.Fatalf("stylist: sources = %+v drafts = %+v, a step without permission must be rejected", answer.Sources, answer.Drafts)
	}
}

// 没取就调名单外起草工具的次数不占起草额度：连续 MaxDraftCallsPerAsk 次之后再取、再调，草稿仍能建成。
func TestToolTrimUnfetchedCallsDoNotUseDraftQuota(t *testing.T) {
	s := optest.OpenShop(t)
	answer, _ := askTrim(t, s, s.Owner, nil, func(call int, _ []ai.Message, _ []ops.Tool) (ai.Message, error) {
		switch {
		case call <= ai.MaxDraftCallsPerAsk:
			return toolCall("u"+strings.Repeat("x", call), trimmedDraftTool, `{"name":"烫染"}`), nil
		case call == ai.MaxDraftCallsPerAsk+1:
			return toolCall("s1", ai.ToolSearchName, `{"names":["`+trimmedDraftTool+`"]}`), nil
		case call == ai.MaxDraftCallsPerAsk+2:
			return toolCall("d1", trimmedDraftTool, `{"name":"烫染","utterance":"加个烫染类别","summary":"新建项目类别：烫染"}`), nil
		}
		return assistant("已起草。"), nil
	})
	if len(answer.Drafts) != 1 || answer.Drafts[0].Operation != trimmedDraftTool {
		t.Fatalf("drafts = %+v, want the fetched call to create one draft; sources = %+v", answer.Drafts, answer.Sources)
	}
}

// tool_search 的描述：只有外部工具（tool-trim 关掉）时和以前一字不差；有按需取用的起草工具时用新描述。
func TestToolTrimToolSearchDescriptionFollowsDeferred(t *testing.T) {
	const original = "取外部工具的说明和参数：names 是提示里「外部工具」区块列出的工具名（1 到 5 个）。取过之后这些工具才加进工具列表、才能调用。"
	if ai.ToolSearchTool.Description != original {
		t.Fatalf("external-only tool_search description changed: %q", ai.ToolSearchTool.Description)
	}
	if ai.DeferredToolSearchTool.Description == original || !strings.Contains(ai.DeferredToolSearchTool.Description, "可按需取用的起草工具") {
		t.Fatalf("deferred tool_search description = %q", ai.DeferredToolSearchTool.Description)
	}
	s := optest.OpenShop(t)
	mcp := parseMCP(t, serverConfig("fake", newFakeMCP(t, trendsTool), []string{"chat"}, trendsTool))
	describe := func(off ai.ConstraintsOff) string {
		fake := aitest.Const("好。")
		s.SetAIModel(fake)
		chat := newChat(s).WithConstraintsOff(off).WithMCP(mcp, allowAll)
		if _, err := chat.Ask(t.Context(), s.MustCaller(s.Owner), nil, []ai.Message{{Role: ai.RoleUser, Content: "试一下"}}); err != nil {
			t.Fatal(err)
		}
		for _, tool := range fake.Requests()[0].Tools {
			if tool.Name == ai.ToolSearchName {
				return tool.Description
			}
		}
		return ""
	}
	if got := describe(ai.ConstraintsOff{ai.ConstraintToolTrim: true}); got != original {
		t.Fatalf("tool-trim off with MCP: tool_search description = %q, want the original", got)
	}
	if got := describe(nil); got != ai.DeferredToolSearchTool.Description {
		t.Fatalf("tool-trim on with MCP: tool_search description = %q", got)
	}
}
