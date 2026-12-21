package ai

import (
	"context"
	"encoding/json"
	"errors"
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

func TestLoopRoundAndToolCallLimits(t *testing.T) {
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

	t.Run("tool call limit stops run with ErrToolCallLimit", func(t *testing.T) {
		model := &alwaysToolModel{}
		loop := &Loop{
			Model:        model,
			MaxRounds:    10,
			MaxToolCalls: 2,
			Execute:      noop,
		}
		_, err := loop.Run(context.Background(), []Message{{Role: RoleUser, Content: "hi"}})
		if !errors.Is(err, ErrToolCallLimit) {
			t.Fatalf("got err=%v, want ErrToolCallLimit", err)
		}
		if model.calls != 3 {
			t.Fatalf("model calls=%d, want 3 (3rd call hits ToolSteps=3 > 2)", model.calls)
		}
	})

	t.Run("OpenAI client defaults maxTokens to DefaultMaxTokens", func(t *testing.T) {
		o := NewOpenAIModel(OpenAIConfig{APIKey: "test"})
		if o.maxTokens != DefaultMaxTokens {
			t.Fatalf("maxTokens=%d, want %d", o.maxTokens, DefaultMaxTokens)
		}
	})
}
