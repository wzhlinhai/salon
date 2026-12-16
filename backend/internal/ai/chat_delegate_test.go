package ai_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ai/aitest"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
)

// 员工对话不给 delegate（#567），但门店运行用 NewDelegate 按调用者的权限开子运行：这里用一个带 delegate 的 Loop 验证它。

// askWithSubRun 用 parent 脚本回答、child 脚本跑子运行；子运行按 token 对应员工本人的权限配置（NewDelegate）。
func askWithSubRun(t *testing.T, s *optest.Shop, token string, parent, child *aitest.Model) {
	t.Helper()
	caller := s.MustCaller(token)
	day := time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)
	loop := &ai.Loop{
		Model: parent, System: ai.Message{Role: ai.RoleSystem, Content: "父运行说明"},
		Tools:    append([]ops.Tool{ai.DelegateTool, ai.LoadSkillTool}, ai.LoopTools...),
		Delegate: ai.NewDelegate(s.Registry, caller, ai.RunKindStore, day, child, nil),
		Meta:     ai.ModelCall{RunKind: ai.RunKindStore},
	}
	if _, err := loop.Run(context.Background(), []ai.Message{{Role: ai.RoleUser, Content: "这个月业绩比上个月掉了多少"}}); err != nil {
		t.Fatal(err)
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
			if got := toolNames(child.Request(1).Tools); !slices.Equal(got, want) {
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
	reply := child.Request(2).Messages
	if got, want := reply[len(reply)-1].Content, "工具不存在或不可用：get_redemption"; got != want {
		t.Fatalf("result = %q, want %q", got, want)
	}
}

func TestChatSubRunStartsFromItsOwnSystemPromptAndTheTaskOnly(t *testing.T) {
	s := optest.OpenShop(t)
	parent := script(delegateCall("d1", "比较本月和上月业绩"), assistant("好。"))
	child := script(assistant("查完了"))
	askWithSubRun(t, s, s.Owner, parent, child)

	first := child.Request(1).Messages
	if len(first) != 2 || first[1].Role != ai.RoleUser || first[1].Content != "比较本月和上月业绩" {
		t.Fatalf("sub run first request = %+v, want system plus the task only", first)
	}
	system := first[0].Content
	if first[0].Role != ai.RoleSystem || !strings.Contains(system, "只能读数据") || !strings.Contains(system, "今天营业日：") || strings.Contains(system, parent.Request(1).Messages[0].Content) {
		t.Fatalf("sub run system prompt = %q", system)
	}
}

// 员工对话的请求里没有 delegate 工具，系统提示也不提它：各角色、tool-trim 开和关都一样（#567）。
func TestChatRequestHasNoDelegate(t *testing.T) {
	s := optest.OpenShop(t)
	_, stylist := s.Hire("发型师", "102", "no-delegate-stylist", s.Role("发型师"))
	for _, token := range []string{s.Owner, stylist} {
		for _, off := range []ai.ConstraintsOff{nil, {ai.ConstraintToolTrim: true}} {
			_, requests := askTrim(t, s, token, off, replyDone)
			if slices.Contains(toolNames(requests[0].Tools), ai.DelegateName) || strings.Contains(requests[0].Messages[0].Content, ai.DelegateName) {
				t.Fatalf("token %s off %v: the chat request offers delegate: %v", token, off.Names(), toolNames(requests[0].Tools))
			}
		}
	}
}
