package ai

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/ops"
)

type captureModel struct{ calls [][]Message }

func (m *captureModel) Chat(_ context.Context, messages []Message, _ []ops.Tool) (Message, error) {
	m.calls = append(m.calls, append([]Message(nil), messages...))
	return Message{Role: RoleAssistant, Content: "好的"}, nil
}

func askWithRecalled(t *testing.T, recalled string, history []Message) []Message {
	t.Helper()
	model := &captureModel{}
	chat := NewChat(ops.NewRegistry(nil, nil, time.Now), func() Model { return model }, time.Now, nil).
		WithRequestFilter(func(m Message) bool { return !strings.HasPrefix(m.Content, "[事件]") }).
		WithExtension(Extension{Recalled: recalled})
	if _, err := chat.Ask(context.Background(), ops.Caller{}, nil, history); err != nil {
		t.Fatal(err)
	}
	if len(model.calls) != 1 {
		t.Fatalf("model calls = %d, want 1", len(model.calls))
	}
	return model.calls[0]
}

func TestChatAskRecalledBeforeLatestRequest(t *testing.T) {
	history := []Message{
		{Role: RoleUser, Content: "第一问"},
		{Role: RoleAssistant, Content: "第一答"},
		{Role: RoleUser, Content: "第二问"},
		{Role: RoleUser, Content: "[事件]草稿已确认"},
	}
	got := askWithRecalled(t, "  召回的记忆：喜欢短发  ", history)
	if strings.Contains(got[0].Content, "召回的记忆") {
		t.Fatal("recalled text must not be in the system prompt")
	}
	var contents []string
	for _, m := range got[1:] {
		contents = append(contents, m.Content)
	}
	want := []string{"第一问", "第一答", "召回的记忆：喜欢短发", "第二问", "[事件]草稿已确认"}
	if strings.Join(contents, "|") != strings.Join(want, "|") {
		t.Fatalf("messages = %q, want %q", contents, want)
	}
}

func TestChatAskRecalledEmptyChangesNothing(t *testing.T) {
	got := askWithRecalled(t, "  ", []Message{{Role: RoleUser, Content: "你好"}})
	if len(got) != 2 {
		t.Fatalf("messages = %d, want system + user", len(got))
	}
}

func TestChatAskRecalledSystemPromptStable(t *testing.T) {
	a := askWithRecalled(t, "记忆甲", []Message{{Role: RoleUser, Content: "问"}})
	b := askWithRecalled(t, "记忆乙", []Message{{Role: RoleUser, Content: "问"}})
	if a[0].Content != b[0].Content {
		t.Fatal("system prompt must not depend on the recalled text")
	}
}
