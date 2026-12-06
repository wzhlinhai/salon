package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/ops"
)

type fakeAnalyzer struct {
	present bool
	calls   int
}

func (a *fakeAnalyzer) Tool(ops.Caller) (ops.Tool, bool) {
	return ops.Tool{Name: AnalyzeDataName, Description: "分析", Parameters: map[string]any{"type": "object"}}, a.present
}

func (a *fakeAnalyzer) Call(context.Context, ops.Caller, string) (json.RawMessage, error) {
	a.calls++
	return json.RawMessage(`{"exit_code":0,"output":"ok"}`), nil
}

// analysisModel 每轮发一次 analyze_data（代码各不相同，免得被当成重复调用），发满 rounds 次后给出最终回答，并记下每轮收到的工具和工具结果。
type analysisModel struct {
	rounds   int
	toolSets [][]string
	results  []string
}

func (m *analysisModel) Chat(_ context.Context, messages []Message, tools []ops.Tool) (Message, error) {
	var names []string
	for _, tool := range tools {
		names = append(names, tool.Name)
	}
	m.toolSets = append(m.toolSets, names)
	n := len(m.toolSets)
	if last := messages[len(messages)-1]; last.Role == RoleTool {
		m.results = append(m.results, last.Content)
	}
	if n > m.rounds {
		return Message{Role: RoleAssistant, Content: "答完了"}, nil
	}
	return Message{Role: RoleAssistant, ToolCalls: []ToolCall{{ID: fmt.Sprint("a", n), Name: AnalyzeDataName, Arguments: fmt.Sprintf(`{"datasets":["orders"],"code":"print(%d)"}`, n)}}}, nil
}

func askAnalysis(t *testing.T, analyzer Analyzer, rounds int) (*analysisModel, Answer) {
	t.Helper()
	model := &analysisModel{rounds: rounds}
	chat := NewChat(ops.NewRegistry(nil, nil, time.Now), func() Model { return model }, time.Now, nil).WithExtension(Extension{Analyzer: analyzer})
	answer, err := chat.Ask(context.Background(), ops.Caller{}, nil, []Message{{Role: RoleUser, Content: "分析一下"}})
	if err != nil {
		t.Fatal(err)
	}
	return model, answer
}

func TestAnalyzeDataLimitedToFiveCallsPerAsk(t *testing.T) {
	analyzer := &fakeAnalyzer{present: true}
	model, answer := askAnalysis(t, analyzer, MaxAnalysisCallsPerAsk+2)
	if analyzer.calls != MaxAnalysisCallsPerAsk {
		t.Fatalf("analyzer ran %d times, want %d", analyzer.calls, MaxAnalysisCallsPerAsk)
	}
	if len(model.results) != MaxAnalysisCallsPerAsk+2 {
		t.Fatalf("tool results = %d, want %d", len(model.results), MaxAnalysisCallsPerAsk+2)
	}
	want := "一次对话最多运行 5 次数据分析，请用已有的结果回答"
	for i, result := range model.results {
		if i < MaxAnalysisCallsPerAsk && strings.Contains(result, want) {
			t.Errorf("call %d was rejected: %s", i+1, result)
		}
		if i >= MaxAnalysisCallsPerAsk && !strings.Contains(result, want) {
			t.Errorf("call %d result = %s, want the limit text %q", i+1, result, want)
		}
	}
	if answer.Reply != "答完了" {
		t.Errorf("reply = %q", answer.Reply)
	}
}

func TestAnalyzeDataToolOnlyOfferedWhenTheAnalyzerAllows(t *testing.T) {
	for name, tc := range map[string]struct {
		analyzer Analyzer
		want     bool
	}{
		"没配分析器":   {nil, false},
		"调用者没有权限": {&fakeAnalyzer{present: false}, false},
		"可以用":     {&fakeAnalyzer{present: true}, true},
	} {
		model, _ := askAnalysis(t, tc.analyzer, 0)
		got := false
		for _, tool := range model.toolSets[0] {
			got = got || tool == AnalyzeDataName
		}
		if got != tc.want {
			t.Errorf("%s: offered = %v, want %v (tools %v)", name, got, tc.want, model.toolSets[0])
		}
	}
}

func TestAnalyzeDataHardCallWithoutAnalyzerIsUnknown(t *testing.T) {
	model, _ := askAnalysis(t, nil, 1)
	if len(model.results) != 1 || strings.Contains(model.results[0], `"output":"ok"`) {
		t.Fatalf("results = %v", model.results)
	}
}
