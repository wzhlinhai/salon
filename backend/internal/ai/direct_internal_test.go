package ai

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/aidirect"
	"github.com/wzhlinhai/salon/backend/internal/ops"
)

// fakeDirect 是只认 rest_staff 的直接执行：记下收到的员工原话，按 executed 决定办了还是退回起草。
type fakeDirect struct {
	executed bool
	calls    []aidirect.Call
	view     aidirect.ActionView
}

func (d *fakeDirect) Handles(name string) bool { return name == "rest_staff" }

func (d *fakeDirect) Execute(_ context.Context, _ ops.Caller, call aidirect.Call) (aidirect.Result, error) {
	d.calls = append(d.calls, call)
	if !d.executed {
		return aidirect.Result{Note: "不能直接办，已改为起草：这是在问话"}, nil
	}
	return aidirect.Result{Executed: true, Result: json.RawMessage(`{"executed":true}`), Action: &d.view}, nil
}

type directModel struct{ results []string }

func (m *directModel) Chat(_ context.Context, messages []Message, _ []ops.Tool) (Message, error) {
	if last := messages[len(messages)-1]; last.Role == RoleTool {
		m.results = append(m.results, last.Content)
		return Message{Role: RoleAssistant, Content: "好了"}, nil
	}
	return Message{Role: RoleAssistant, ToolCalls: []ToolCall{{ID: "c1", Name: "rest_staff", Arguments: `{"staff_id":"x","minutes":20}`}}}, nil
}

func askDirect(t *testing.T, direct Direct, history []Message) (*directModel, Answer, error) {
	t.Helper()
	model := &directModel{}
	chat := NewChat(ops.NewRegistry(nil, nil, time.Now), func() Model { return model }, time.Now, nil).WithExtension(Extension{Direct: direct})
	answer, err := chat.Ask(context.Background(), ops.Caller{}, nil, history)
	return model, answer, err
}

func TestDirectExecutionAnswersCarryTheActionAndSkipTheDraftPath(t *testing.T) {
	direct := &fakeDirect{executed: true, view: aidirect.ActionView{ID: uuid.New(), Operation: "rest_staff", Summary: "已改：小王休息 20 分钟", Undoable: true}}
	model, answer, err := askDirect(t, direct, []Message{{Role: RoleUser, Content: "小王先休息二十分钟"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(answer.Actions) != 1 || answer.Actions[0].ID != direct.view.ID {
		t.Fatalf("actions = %+v", answer.Actions)
	}
	if len(answer.Drafts) != 0 {
		t.Fatalf("an executed call must not show a draft: %+v", answer.Drafts)
	}
	if len(model.results) != 1 || !strings.Contains(model.results[0], `"executed":true`) {
		t.Fatalf("tool results = %v", model.results)
	}
	if len(direct.calls) != 1 || len(direct.calls[0].StaffWords) != 1 || direct.calls[0].StaffWords[0] != "小王先休息二十分钟" {
		t.Fatalf("direct got %+v", direct.calls)
	}
}

func TestStaffWordsAreOnlyThisTurnsStaffMessages(t *testing.T) {
	direct := &fakeDirect{}
	_, _, _ = askDirect(t, direct, []Message{
		{Role: RoleUser, Content: "上一轮的话"},
		{Role: RoleAssistant, Content: "上一轮的回答"},
		{Role: RoleUser, Content: "先问一句"},
		{Role: RoleUser, Content: "小王先休息二十分钟"},
	})
	if len(direct.calls) != 1 {
		t.Fatalf("calls = %+v", direct.calls)
	}
	got := direct.calls[0].StaffWords
	if len(got) != 2 || got[0] != "先问一句" || got[1] != "小王先休息二十分钟" {
		t.Fatalf("staff words = %v, want only the two messages after the last answer", got)
	}
}

func TestStaffWordsDoNotTreatACompactionSummaryAsTheEmployeesWords(t *testing.T) {
	direct := &fakeDirect{}
	_, _, _ = askDirect(t, direct, []Message{
		{Role: RoleUser, Content: SummaryPrefix + "小王先休息二十分钟"},
		{Role: RoleUser, Content: "小王先休息二十分钟"},
	})
	if len(direct.calls) != 1 {
		t.Fatalf("calls = %+v", direct.calls)
	}
	got := direct.calls[0].StaffWords
	if len(got) != 1 || got[0] != "小王先休息二十分钟" {
		t.Fatalf("staff words = %v, want only the employee's own message", got)
	}
}

func TestWithNoteAddsTheReasonToTheDraftResult(t *testing.T) {
	got := string(withNote(json.RawMessage(`{"draft_id":"d1"}`), "不能直接办，已改为起草：这是在问话"))
	if !strings.Contains(got, `"draft_id":"d1"`) || !strings.Contains(got, `"note":"不能直接办，已改为起草：这是在问话"`) {
		t.Fatalf("withNote = %s", got)
	}
	if got := string(withNote(json.RawMessage(`{"a":1}`), "")); got != `{"a":1}` {
		t.Fatalf("empty note changed the result: %s", got)
	}
	if got := string(withNote(json.RawMessage(`[1]`), "x")); got != `[1]` {
		t.Fatalf("a non-object result must stay as it is: %s", got)
	}
}
