package ai_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/optest"
)

// askWithSubRun 用 parent 脚本回答、child 脚本跑子运行，返回对话的回答。
func askWithSubRun(t *testing.T, s *optest.Shop, token string, parent, child *funcModel) ai.Answer {
	t.Helper()
	s.SetAIModel(parent)
	chat := newChat(s).WithDelegate(child, nil)
	answer, err := chat.Ask(context.Background(), s.MustCaller(token), nil, []ai.Message{{Role: ai.RoleUser, Content: "这个月业绩比上个月掉了多少"}})
	if err != nil {
		t.Fatal(err)
	}
	return answer
}

func TestChatSourcesHaveTheDelegateCallButNotTheSubRunInternals(t *testing.T) {
	s := optest.OpenShop(t)
	parent := script(delegateCall("d1", "比较本月和上月业绩"), assistant("掉了一成。"))
	child := script(toolCall("c1", "get_me", "{}"), assistant("少了 12%。"))
	answer := askWithSubRun(t, s, s.Owner, parent, child)

	if len(answer.Sources) != 1 || answer.Sources[0].Tool != ai.DelegateName || !answer.Sources[0].OK || answer.Sources[0].Arguments["task"] != "比较本月和上月业绩" {
		t.Fatalf("sources = %+v, want the delegate call only", answer.Sources)
	}
	if answer.Reply != "掉了一成。" {
		t.Fatalf("reply = %q", answer.Reply)
	}
}

func TestChatToolListHasDelegateRightBeforeLoadSkill(t *testing.T) {
	s := optest.OpenShop(t)
	parent := script(assistant("好。"))
	askWithSubRun(t, s, s.Owner, parent, script())
	names := toolNames(parent.toolList(1))
	i := slices.Index(names, ai.DelegateName)
	if i < 0 || names[i+1] != ai.LoadSkillName {
		t.Fatalf("tools = %v, want delegate right before load_skill", names)
	}
}

func TestChatSubRunToolsFollowTheCallerPermissions(t *testing.T) {
	s := optest.OpenShop(t)
	_, stylist := s.Hire("发型师", "102", "sub-stylist", s.Role("发型师"))
	for _, tc := range []struct {
		name, token string
	}{{"owner", s.Owner}, {"stylist", stylist}} {
		t.Run(tc.name, func(t *testing.T) {
			parent := script(delegateCall("d1", "查"), assistant("好。"))
			child := script(assistant("查完了"))
			askWithSubRun(t, s, tc.token, parent, child)
			want := append(toolNames(s.Registry.ReadTools(s.MustCaller(tc.token))), ai.LoadSkillName, ai.ReadToolResultName, ai.CompactToolName)
			if got := toolNames(child.toolList(1)); !slices.Equal(got, want) {
				t.Fatalf("sub run tools = %v, want ReadTools %v", got, want)
			}
		})
	}
	ownerReads := s.Registry.ReadTools(s.MustCaller(s.Owner))
	stylistReads := s.Registry.ReadTools(s.MustCaller(stylist))
	if !slices.Contains(toolNames(ownerReads), "get_redemption") || slices.Contains(toolNames(stylistReads), "get_redemption") {
		t.Fatal("the fixture no longer has a read tool the stylist lacks")
	}
}

func TestChatSubRunCannotCallAReadToolTheCallerLacks(t *testing.T) {
	s := optest.OpenShop(t)
	_, stylist := s.Hire("发型师", "102", "sub-stylist", s.Role("发型师"))
	parent := script(delegateCall("d1", "查"), assistant("好。"))
	child := script(toolCall("c1", "get_redemption", `{}`), assistant("没查到"))
	askWithSubRun(t, s, stylist, parent, child)
	reply := child.request(2)
	if got, want := reply[len(reply)-1].Content, "工具不存在或不可用：get_redemption"; got != want {
		t.Fatalf("result = %q, want %q", got, want)
	}
}

func TestChatSubRunStartsFromItsOwnSystemPromptAndTheTaskOnly(t *testing.T) {
	s := optest.OpenShop(t)
	parent := script(delegateCall("d1", "比较本月和上月业绩"), assistant("好。"))
	child := script(assistant("查完了"))
	askWithSubRun(t, s, s.Owner, parent, child)

	first := child.request(1)
	if len(first) != 2 || first[1].Role != ai.RoleUser || first[1].Content != "比较本月和上月业绩" {
		t.Fatalf("sub run first request = %+v, want system plus the task only", first)
	}
	system := first[0].Content
	if first[0].Role != ai.RoleSystem || !strings.Contains(system, "只能读数据") || !strings.Contains(system, "今天营业日：") || strings.Contains(system, parent.request(1)[0].Content) {
		t.Fatalf("sub run system prompt = %q", system)
	}
}
