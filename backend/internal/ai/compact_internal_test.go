package ai

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/ops"
)

// loopModel 先连续调用 bigCalls 次工具，再给出最终回答；摘要请求（system 提示含「结构化摘要」）单独记下。
type loopModel struct {
	mu        sync.Mutex
	bigCalls  int
	failSumm  bool
	mainCalls [][]Message
	summaries [][]Message
}

func (m *loopModel) Chat(_ context.Context, messages []Message, _ []ops.Tool) (Message, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if messages[0].Role == RoleSystem && strings.Contains(messages[0].Content, "结构化摘要") {
		m.summaries = append(m.summaries, append([]Message(nil), messages...))
		if m.failSumm {
			return Message{}, errors.New("summary down")
		}
		return Message{Role: RoleAssistant, Content: "## 目标\n工具循环里的摘要"}, nil
	}
	m.mainCalls = append(m.mainCalls, append([]Message(nil), messages...))
	if len(m.mainCalls) <= m.bigCalls {
		id := "call" + string(rune('a'+len(m.mainCalls)))
		return Message{Role: RoleAssistant, ToolCalls: []ToolCall{{ID: id, Name: "big", Arguments: "{}"}}}, nil
	}
	return Message{Role: RoleAssistant, Content: "做完了"}, nil
}

func TestAskCompactsInsideTheToolLoop(t *testing.T) {
	model := &loopModel{bigCalls: 8}
	chunk := strings.Repeat("字", 3000)
	raw, _ := json.Marshal(chunk)
	chat := &Chat{
		registry:   ops.NewRegistry(nil, nil, time.Now),
		model:      func() Model { return model },
		now:        time.Now,
		timeout:    time.Minute,
		compaction: CompactConfig{Window: 9000, Reserve: 500, KeepRecent: 1500},
		extension: Extension{
			Tools: []ops.Tool{{Name: "big", Description: "返回一大段文字"}},
			Call:  func(context.Context, string, string) (json.RawMessage, error) { return raw, nil },
		},
	}
	answer, err := chat.Ask(context.Background(), ops.Caller{}, nil, []Message{{Role: RoleUser, Content: "查一下"}})
	if err != nil || answer.Reply != "做完了" {
		t.Fatalf("Ask = %+v, %v", answer, err)
	}
	if len(model.summaries) == 0 {
		t.Fatal("the context grew past the window but nothing was summarized")
	}
	last := model.mainCalls[len(model.mainCalls)-1]
	if last[0].Role != RoleSystem || last[1].Role != RoleUser || !strings.HasPrefix(last[1].Content, SummaryPrefix) {
		t.Fatalf("last request does not start with system + summary: %+v", last[:2])
	}
	// 压缩后只在内存里：每次发给模型的消息里，tool 结果都有对应的 tool_calls，没有被拆开。
	for i, request := range model.mainCalls {
		open := map[string]bool{}
		for _, message := range request {
			for _, call := range message.ToolCalls {
				open[call.ID] = true
			}
			if message.Role == RoleTool && !open[message.ToolCallID] {
				t.Fatalf("request %d has an orphan tool result %q", i, message.ToolCallID)
			}
		}
	}
	if len(answer.Sources) != 8 {
		t.Fatalf("sources = %d, want all 8 tool calls kept in the answer", len(answer.Sources))
	}
	if answer.ToolSteps != 8 || answer.Compactions == 0 || answer.PeakContextRatio <= 0 || answer.LoopDetected {
		t.Fatalf("answer telemetry = steps:%d compactions:%d peakRatio:%.3f loop:%v", answer.ToolSteps, answer.Compactions, answer.PeakContextRatio, answer.LoopDetected)
	}
	wire, err := json.Marshal(answer)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"PeakContextRatio", "ToolSteps", "LoopDetected", "Compactions"} {
		if strings.Contains(string(wire), secret) {
			t.Fatalf("telemetry field %q leaked into Answer wire JSON: %s", secret, wire)
		}
	}
}

// 上下文超过阈值、摘要又失败：这次提问不带超窗的上下文硬发，以 ErrCompactionFailed 结束。
func TestAskFailsWhenCompactionFails(t *testing.T) {
	model := &loopModel{bigCalls: 8, failSumm: true}
	raw, _ := json.Marshal(strings.Repeat("字", 3000))
	chat := &Chat{
		registry:   ops.NewRegistry(nil, nil, time.Now),
		model:      func() Model { return model },
		now:        time.Now,
		timeout:    time.Minute,
		compaction: CompactConfig{Window: 9000, Reserve: 500, KeepRecent: 1500},
		extension: Extension{
			Tools: []ops.Tool{{Name: "big", Description: "返回一大段文字"}},
			Call:  func(context.Context, string, string) (json.RawMessage, error) { return raw, nil },
		},
	}
	_, err := chat.Ask(context.Background(), ops.Caller{}, nil, []Message{{Role: RoleUser, Content: "查一下"}})
	if !errors.Is(err, ErrCompactionFailed) {
		t.Fatalf("Ask error = %v, want ErrCompactionFailed", err)
	}
	if len(model.summaries) != 1 {
		t.Fatalf("summary requests = %d, want 1", len(model.summaries))
	}
	// 失败那一轮的主请求没有发出：已经发出的主请求都带着不超窗的上下文。
	for i, request := range model.mainCalls {
		if size := estimateContext(request, nil); size > 9000-500 {
			t.Fatalf("main request %d has %d tokens, over the threshold", i, size)
		}
	}
}
