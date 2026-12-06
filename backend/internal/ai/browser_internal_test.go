package ai

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/ops"
)

type fakeBrowser struct {
	present bool
	calls   []string
	ends    int
}

func (b *fakeBrowser) Tools(ops.Caller) []ops.Tool {
	if !b.present {
		return nil
	}
	return []ops.Tool{
		{Name: BrowsePrefix + "open", Description: "开", Parameters: map[string]any{"type": "object"}},
		{Name: BrowsePrefix + "back", Description: "退", Parameters: map[string]any{"type": "object"}},
	}
}

func (b *fakeBrowser) Call(_ context.Context, _ ops.Caller, name, args string) (json.RawMessage, error) {
	b.calls = append(b.calls, name+" "+args)
	return json.RawMessage(`"页面内容"`), nil
}

func (b *fakeBrowser) End(context.Context) { b.ends++ }

// browseModel 先发一次 browse_open，再给最终回答；fail 为真时第二轮报错。
type browseModel struct {
	toolSets [][]string
	results  []string
	fail     bool
}

func (m *browseModel) Chat(_ context.Context, messages []Message, tools []ops.Tool) (Message, error) {
	var names []string
	for _, tool := range tools {
		names = append(names, tool.Name)
	}
	m.toolSets = append(m.toolSets, names)
	if last := messages[len(messages)-1]; last.Role == RoleTool {
		m.results = append(m.results, last.Content)
		if m.fail {
			return Message{}, errors.New("模型出错")
		}
		return Message{Role: RoleAssistant, Content: "看完了"}, nil
	}
	return Message{Role: RoleAssistant, ToolCalls: []ToolCall{{ID: "b1", Name: BrowsePrefix + "open", Arguments: `{"platform":"meituan"}`}}}, nil
}

func askBrowse(browser Browser, model *browseModel) (Answer, error) {
	chat := NewChat(ops.NewRegistry(nil, nil, time.Now), func() Model { return model }, time.Now, nil).WithExtension(Extension{Browser: browser})
	return chat.Ask(context.Background(), ops.Caller{}, nil, []Message{{Role: RoleUser, Content: "看看点评"}})
}

func TestBrowserToolsOfferedAndDispatchedByPrefix(t *testing.T) {
	browser := &fakeBrowser{present: true}
	model := &browseModel{}
	if _, err := askBrowse(browser, model); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(model.toolSets[0], "browse_open") {
		t.Fatalf("工具列表里没有浏览工具：%v", model.toolSets[0])
	}
	if len(browser.calls) != 1 || browser.calls[0] != `browse_open {"platform":"meituan"}` {
		t.Fatalf("calls = %v", browser.calls)
	}
	if len(model.results) != 1 || !strings.Contains(model.results[0], "页面内容") {
		t.Fatalf("results = %v", model.results)
	}
	if browser.ends != 1 {
		t.Fatalf("运行结束 End %d 次，want 1", browser.ends)
	}
}

func TestBrowserToolsAbsentWhenNotProvidedAndCallIsUnknown(t *testing.T) {
	for name, browser := range map[string]Browser{"没配": nil, "没有可用的工具": &fakeBrowser{}} {
		model := &browseModel{}
		if _, err := askBrowse(browser, model); err != nil {
			t.Fatal(name, err)
		}
		if slices.Contains(model.toolSets[0], "browse_open") {
			t.Fatalf("%s：不该有浏览工具：%v", name, model.toolSets[0])
		}
		// 没配浏览工具时，模型硬调用也只是工具不存在；配了但这个调用者没有权限时由浏览工具自己拒绝（aibrowse 的测试）。
		if browser == nil && (len(model.results) != 1 || strings.Contains(model.results[0], "页面内容")) {
			t.Fatalf("%s：硬调用不该成功：%v", name, model.results)
		}
	}
}

func TestBrowserEndsWhenTheRunFails(t *testing.T) {
	browser := &fakeBrowser{present: true}
	if _, err := askBrowse(browser, &browseModel{fail: true}); err == nil {
		t.Fatal("模型报错应让这次提问失败")
	}
	if browser.ends != 1 {
		t.Fatalf("出错路径 End %d 次，want 1", browser.ends)
	}
}

// pagingModel 在 browse_open 和 browse_back 之间来回走 rounds 次（打开、后退、打开、后退……），再回答。
type pagingModel struct{ rounds, calls int }

func (m *pagingModel) Chat(context.Context, []Message, []ops.Tool) (Message, error) {
	m.calls++
	if m.calls > m.rounds {
		return Message{Role: RoleAssistant, Content: "翻完了"}, nil
	}
	name := BrowsePrefix + "open"
	if m.calls%2 == 0 {
		name = BrowsePrefix + "back"
	}
	return Message{Role: RoleAssistant, ToolCalls: []ToolCall{{ID: "p" + string(rune('a'+m.calls)), Name: name, Arguments: `{"platform":"meituan"}`}}}, nil
}

// 浏览工具翻页成功后护栏的重复记录作废（换了页面，同样的调用不算打转）：打开、后退来回翻四次不进软收尾。
func TestBrowsePagingDoesNotTripTheLoopGuard(t *testing.T) {
	browser := &fakeBrowser{present: true}
	chat := NewChat(ops.NewRegistry(nil, nil, time.Now), func() Model { return &pagingModel{rounds: 4} }, time.Now, nil).
		WithExtension(Extension{Browser: browser}).WithGuard(GuardConfig{}, GuardConfig{})
	answer, err := chat.Ask(context.Background(), ops.Caller{}, nil, []Message{{Role: RoleUser, Content: "翻翻"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(browser.calls) != 4 || answer.Reply != "翻完了" || strings.HasPrefix(answer.Reply, ConversationIncompletePrefix) {
		t.Fatalf("calls = %v，reply = %q，want 4 次调用和正常回答", browser.calls, answer.Reply)
	}
}
