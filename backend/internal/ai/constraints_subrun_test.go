package ai_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/optest"
)

// 关 skills 时对话派出的子运行也没有技能目录和 load_skill（#577）；默认都有。
func TestChatSubRunSkillsFollowTheSkillsConstraint(t *testing.T) {
	for _, tc := range []struct {
		name string
		off  ai.ConstraintsOff
		want bool
	}{{"default", nil, true}, {"skills off", ai.ConstraintsOff{ai.ConstraintSkills: true}, false}} {
		t.Run(tc.name, func(t *testing.T) {
			s := optest.OpenShop(t)
			s.SetAIModel(script(delegateCall("d1", "查"), assistant("好。")))
			child := script(assistant("查完了"))
			chat := newChat(s).WithDelegate(child, nil).WithConstraintsOff(tc.off)
			if _, err := chat.Ask(context.Background(), s.MustCaller(s.Owner), nil, []ai.Message{{Role: ai.RoleUser, Content: "查一下"}}); err != nil {
				t.Fatal(err)
			}
			hasTool := slices.Contains(toolNames(child.toolList(1)), ai.LoadSkillName)
			hasCatalog := strings.Contains(child.request(1)[0].Content, "技能目录")
			if hasTool != tc.want || hasCatalog != tc.want {
				t.Fatalf("sub-run load_skill = %v, catalog = %v, want both %v", hasTool, hasCatalog, tc.want)
			}
		})
	}
}

// 关 loop-guard 时子运行也不拦重复的只读调用：默认第 3 次同样的调用让子运行按没查完收尾，关了就正常结论。
func TestChatSubRunLoopGuardFollowsTheConstraint(t *testing.T) {
	for _, tc := range []struct {
		name       string
		off        ai.ConstraintsOff
		wantMarked bool
	}{{"default", nil, true}, {"loop-guard off", ai.ConstraintsOff{ai.ConstraintLoopGuard: true}, false}} {
		t.Run(tc.name, func(t *testing.T) {
			s := optest.OpenShop(t)
			parent := script(delegateCall("d1", "查"), assistant("好。"))
			s.SetAIModel(parent)
			child := script(toolCall("c1", "get_me", "{}"), toolCall("c2", "get_me", "{}"), toolCall("c3", "get_me", "{}"), assistant("够了"))
			guard := ai.GuardConfig{ReadOnly: func(string) bool { return true }}
			chat := newChat(s).WithDelegate(child, nil).WithConstraintsOff(tc.off).WithGuard(guard, ai.GuardConfig{})
			if _, err := chat.Ask(context.Background(), s.MustCaller(s.Owner), nil, []ai.Message{{Role: ai.RoleUser, Content: "查一下"}}); err != nil {
				t.Fatal(err)
			}
			request := parent.request(2)
			conclusion := request[len(request)-1].Content
			if marked := strings.Contains(conclusion, ai.IncompletePrefix); marked != tc.wantMarked {
				t.Fatalf("delegate result %q: marked unfinished = %v, want %v", conclusion, marked, tc.wantMarked)
			}
		})
	}
}
