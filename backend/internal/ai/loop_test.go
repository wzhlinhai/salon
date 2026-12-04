package ai_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ops"
)

type loopModel func(messages []ai.Message) ai.Message

func (m loopModel) Chat(_ context.Context, messages []ai.Message, _ []ops.Tool) (ai.Message, error) {
	return m(messages), nil
}

func TestLoopBeforeStopContinuesAreCapped(t *testing.T) {
	calls := 0
	loop := ai.Loop{
		Model:  loopModel(func([]ai.Message) ai.Message { calls++; return ai.Message{Content: "好了"} }),
		System: ai.Message{Role: ai.RoleSystem, Content: "s"},
		Hooks: ai.Hooks{BeforeStop: func(context.Context, []ai.Message) ([]ai.Message, error) {
			return []ai.Message{{Role: ai.RoleUser, Content: "继续"}}, nil
		}},
	}
	history, err := loop.Run(context.Background(), []ai.Message{{Role: ai.RoleUser, Content: "问"}})
	if !errors.Is(err, ai.ErrStopLimit) {
		t.Fatalf("err = %v, want ErrStopLimit", err)
	}
	if calls != ai.MaxStopContinues+1 || len(history) == 0 {
		t.Fatalf("model calls = %d, history = %d", calls, len(history))
	}
}

func TestLoopBeforeToolStopsTheBatchAndAfterToolSeesBlockedCalls(t *testing.T) {
	executed := 0
	var blocked []string
	model := loopModel(func(messages []ai.Message) ai.Message {
		if len(messages) > 3 {
			return ai.Message{Content: "完"}
		}
		return ai.Message{ToolCalls: []ai.ToolCall{{ID: "1", Name: "a"}, {ID: "2", Name: "b"}, {ID: "3", Name: "c"}}}
	})
	loop := ai.Loop{
		Model:  model,
		System: ai.Message{Role: ai.RoleSystem, Content: "s"},
		Execute: func(context.Context, ai.ToolCall) (json.RawMessage, error) {
			executed++
			return json.RawMessage(`"ok"`), nil
		},
		Hooks: ai.Hooks{
			BeforeTool: func(_ context.Context, call ai.ToolCall) (string, bool) {
				if call.Name == "b" {
					return "停在这里", true
				}
				return "", false
			},
			AfterTool: func(_ context.Context, call ai.ToolCall, result *ai.ToolResult) {
				if result.Blocked {
					blocked = append(blocked, call.Name)
				}
			},
		},
	}
	history, err := loop.Run(context.Background(), []ai.Message{{Role: ai.RoleUser, Content: "问"}})
	if err != nil {
		t.Fatal(err)
	}
	if executed != 1 || strings.Join(blocked, ",") != "b,c" {
		t.Fatalf("executed = %d, blocked = %v", executed, blocked)
	}
	var tools []string
	for _, m := range history {
		if m.Role == ai.RoleTool {
			tools = append(tools, m.Content)
		}
	}
	if len(tools) != 3 || tools[1] != "停在这里" || tools[2] != "停在这里" {
		t.Fatalf("tool results = %v", tools)
	}
}

func TestLoopStopWithoutReasonUsesDefaultNotice(t *testing.T) {
	model := loopModel(func([]ai.Message) ai.Message {
		return ai.Message{ToolCalls: []ai.ToolCall{{ID: "1", Name: "a"}, {ID: "2", Name: "b"}}}
	})
	loop := ai.Loop{
		Model:  model,
		System: ai.Message{Role: ai.RoleSystem, Content: "s"},
		Execute: func(context.Context, ai.ToolCall) (json.RawMessage, error) {
			t.Fatal("blocked calls must not execute")
			return nil, nil
		},
		Hooks: ai.Hooks{BeforeTool: func(context.Context, ai.ToolCall) (string, bool) { return "", true }},
	}
	history, err := loop.Run(context.Background(), []ai.Message{{Role: ai.RoleUser, Content: "问"}})
	if err != nil {
		t.Fatal(err)
	}
	var tools []string
	for _, m := range history {
		if m.Role == ai.RoleTool {
			tools = append(tools, m.Content)
		}
	}
	if len(tools) != 2 || tools[0] != ai.StopNotice || tools[1] != ai.StopNotice {
		t.Fatalf("tool results = %q", tools)
	}
}

func TestLoopToolRoundResetsTheStopContinueCount(t *testing.T) {
	const segment = ai.MaxStopContinues - 5 // 每段都不超过上限，两段加起来超过
	calls, stops := 0, 0
	model := loopModel(func([]ai.Message) ai.Message {
		calls++
		if calls == segment+1 {
			return ai.Message{ToolCalls: []ai.ToolCall{{ID: "1", Name: "a"}}}
		}
		return ai.Message{Content: "好了"}
	})
	loop := ai.Loop{
		Model:  model,
		System: ai.Message{Role: ai.RoleSystem, Content: "s"},
		Execute: func(context.Context, ai.ToolCall) (json.RawMessage, error) {
			return json.RawMessage(`"ok"`), nil
		},
		Hooks: ai.Hooks{BeforeStop: func(context.Context, []ai.Message) ([]ai.Message, error) {
			stops++
			if stops > 2*segment {
				return nil, nil
			}
			return []ai.Message{{Role: ai.RoleUser, Content: "继续"}}, nil
		}},
	}
	if _, err := loop.Run(context.Background(), []ai.Message{{Role: ai.RoleUser, Content: "问"}}); err != nil {
		t.Fatalf("err = %v, want the tool round to reset the continue count", err)
	}
	if stops != 2*segment+1 {
		t.Fatalf("BeforeStop calls = %d, want %d", stops, 2*segment+1)
	}
}

// toolFailedHistory 跑一轮三个调用：a 出业务错误、b 成功、c 出 5xx 错误（和门店 AI 的 AfterTool 一样把错误换成给模型的文字）。
func toolFailedHistory(t *testing.T) []ai.Message {
	t.Helper()
	model := loopModel(func(messages []ai.Message) ai.Message {
		if len(messages) > 3 {
			return ai.Message{Content: "完"}
		}
		return ai.Message{ToolCalls: []ai.ToolCall{{ID: "1", Name: "a"}, {ID: "2", Name: "b"}, {ID: "3", Name: "c"}}}
	})
	loop := ai.Loop{
		Model:  model,
		System: ai.Message{Role: ai.RoleSystem, Content: "s"},
		Execute: func(_ context.Context, call ai.ToolCall) (json.RawMessage, error) {
			switch call.Name {
			case "a":
				return nil, &ops.RuleError{Message: "余额不够"}
			case "c":
				return nil, errors.New("pq: connection refused 10.0.0.7")
			}
			return json.RawMessage(`"ok"`), nil
		},
		Hooks: ai.Hooks{AfterTool: func(_ context.Context, _ ai.ToolCall, result *ai.ToolResult) {
			if result.Err != nil {
				result.Text = ai.ToolErrorText(result.Err)
			}
		}},
	}
	history, err := loop.Run(context.Background(), []ai.Message{{Role: ai.RoleUser, Content: "问"}})
	if err != nil {
		t.Fatal(err)
	}
	return history
}

func TestLoopFlagsFailedToolResultsWithoutChangingTheirText(t *testing.T) {
	history := toolFailedHistory(t)
	var tools []ai.Message
	for _, m := range history {
		if m.Role == ai.RoleTool {
			tools = append(tools, m)
		}
	}
	if len(tools) != 3 {
		t.Fatalf("tool results = %+v", tools)
	}
	if !tools[0].Failed || tools[0].Content != "余额不够" {
		t.Fatalf("rule error result = %+v, want failed with the original text", tools[0])
	}
	if tools[1].Failed || tools[1].Content != `"ok"` {
		t.Fatalf("successful result = %+v, want not failed", tools[1])
	}
	if !tools[2].Failed || tools[2].Content != ai.InternalToolError {
		t.Fatalf("5xx result = %+v, want failed with the fixed text", tools[2])
	}
	stored, err := json.Marshal(tools)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(stored), `"failed":false`) {
		t.Fatalf("stored tool results = %s, want no failed key on successful ones", stored)
	}
	if got := strings.Count(string(stored), `"failed":true`); got != 2 {
		t.Fatalf("stored tool results = %s, want failed on exactly the two failed ones", stored)
	}
}

func TestLoopFlagsBlockedToolResultsFailed(t *testing.T) {
	model := loopModel(func(messages []ai.Message) ai.Message {
		if len(messages) > 3 {
			return ai.Message{Content: "完"}
		}
		return ai.Message{ToolCalls: []ai.ToolCall{{ID: "1", Name: "a"}, {ID: "2", Name: "b"}}}
	})
	loop := ai.Loop{
		Model:   model,
		System:  ai.Message{Role: ai.RoleSystem, Content: "s"},
		Execute: func(context.Context, ai.ToolCall) (json.RawMessage, error) { return json.RawMessage(`"ok"`), nil },
		Hooks: ai.Hooks{BeforeTool: func(_ context.Context, call ai.ToolCall) (string, bool) {
			if call.Name == "b" {
				return "规则不允许", false
			}
			return "", false
		}},
	}
	history, err := loop.Run(context.Background(), []ai.Message{{Role: ai.RoleUser, Content: "问"}})
	if err != nil {
		t.Fatal(err)
	}
	failed := map[string]bool{}
	for _, m := range history {
		if m.Role == ai.RoleTool {
			failed[m.ToolCallID] = m.Failed
		}
	}
	if len(failed) != 2 || failed["1"] || !failed["2"] {
		t.Fatalf("failed flags = %v, want only the refused call 2", failed)
	}
}
