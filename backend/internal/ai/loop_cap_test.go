package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/ops"
)

type alwaysToolModel struct {
	calls int
}

func (m *alwaysToolModel) Chat(context.Context, []Message, []ops.Tool) (Message, error) {
	m.calls++
	return Message{
		Role: RoleAssistant,
		ToolCalls: []ToolCall{{
			ID:        "c1",
			Name:      "noop",
			Arguments: "{}",
		}},
	}, nil
}

func TestLoopRoundLimit(t *testing.T) {
	noop := func(context.Context, ToolCall) (json.RawMessage, error) {
		return json.RawMessage(`{"ok":true}`), nil
	}

	t.Run("round limit stops run with ErrRoundLimit", func(t *testing.T) {
		model := &alwaysToolModel{}
		loop := &Loop{
			Model:     model,
			MaxRounds: 3,
			Execute:   noop,
		}
		_, err := loop.Run(context.Background(), []Message{{Role: RoleUser, Content: "hi"}})
		if !errors.Is(err, ErrRoundLimit) {
			t.Fatalf("got err=%v, want ErrRoundLimit", err)
		}
		if model.calls != 3 {
			t.Fatalf("model calls=%d, want 3", model.calls)
		}
	})
}

// batchModel 第一次返回 batch 个工具调用，第二次直接回答。
type batchModel struct {
	batch int
	calls int
}

func (m *batchModel) Chat(context.Context, []Message, []ops.Tool) (Message, error) {
	m.calls++
	if m.calls > 1 {
		return Message{Role: RoleAssistant, Content: "办完"}, nil
	}
	calls := make([]ToolCall, m.batch)
	for i := range calls {
		calls[i] = ToolCall{ID: fmt.Sprintf("c%d", i), Name: "noop", Arguments: "{}"}
	}
	return Message{Role: RoleAssistant, ToolCalls: calls}, nil
}

// 默认配置下轮数上限是 32；工具调用次数不设上限（照 pi）。
func TestLoopDefaultLimits(t *testing.T) {
	executed := 0
	execute := func(context.Context, ToolCall) (json.RawMessage, error) {
		executed++
		return json.RawMessage(`{"ok":true}`), nil
	}
	ask := []Message{{Role: RoleUser, Content: "hi"}}

	always := &alwaysToolModel{}
	if _, err := (&Loop{Model: always, Execute: execute}).Run(context.Background(), ask); !errors.Is(err, ErrRoundLimit) || always.calls != 32 {
		t.Fatalf("err=%v, model calls=%d, want ErrRoundLimit after 32", err, always.calls)
	}

	executed = 0
	batch := &batchModel{batch: 100}
	history, err := (&Loop{Model: batch, Execute: execute}).Run(context.Background(), ask)
	if err != nil || executed != 100 || history[len(history)-1].Content != "办完" {
		t.Fatalf("err=%v, executed=%d, last=%+v, want all 100 tool calls to run", err, executed, history[len(history)-1])
	}
}
