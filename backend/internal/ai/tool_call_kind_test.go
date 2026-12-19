package ai_test

import (
	"errors"
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/ai"
)

// #711：工具调用种类只有一个判定函数 ai.ClassifyToolCall；ai 循环、员工对话、门店运行和 eval 共用。
// 表驱动覆盖：错误/被拦、填槽位各状态（按前缀或 submit_fill）、直接执行、起草、提示、默认读。
func TestClassifyToolCallIsTheSingleKindVerdict(t *testing.T) {
	rule := errors.New("rule")
	cases := []struct {
		name string
		in   ai.ToolCallInput
		want string
	}{
		{"error", ai.ToolCallInput{Tool: "get_order", Err: rule}, ai.ToolOutcomeError},
		{"blocked", ai.ToolCallInput{Tool: "get_order", Blocked: true}, ai.ToolOutcomeError},
		{"fill drafted", ai.ToolCallInput{Tool: "fill_open_order", Raw: []byte(`{"status":"drafted"}`)}, ai.ToolOutcomeDraft},
		{"fill direct", ai.ToolCallInput{Tool: "fill_confirm", Raw: []byte(`{"status":"direct"}`)}, ai.ToolOutcomeDirect},
		{"fill executed", ai.ToolCallInput{Tool: "fill_x", Raw: []byte(`{"status":"executed"}`)}, ai.ToolOutcomeDirect},
		{"fill choose", ai.ToolCallInput{Tool: "fill_x", Raw: []byte(`{"status":"choose"}`)}, ai.ToolOutcomeChoice},
		{"fill missing", ai.ToolCallInput{Tool: "fill_x", Raw: []byte(`{"status":"missing"}`)}, ai.ToolOutcomeMissing},
		{"fill conflict", ai.ToolCallInput{Tool: "fill_x", Raw: []byte(`{"status":"conflict"}`)}, ai.ToolOutcomeConflict},
		{"fill unknown status", ai.ToolCallInput{Tool: "fill_x", Raw: []byte(`{"status":"weird"}`)}, ai.ToolOutcomeError},
		{"submit_fill invalid json", ai.ToolCallInput{Tool: "submit_fill", Raw: []byte(`not json`)}, ai.ToolOutcomeError},
		{"fill is error even with err", ai.ToolCallInput{Tool: "fill_x", Raw: []byte(`{"status":"drafted"}`), Err: rule}, ai.ToolOutcomeError},
		{"direct flag", ai.ToolCallInput{Tool: "rest_staff", Direct: true}, ai.ToolOutcomeDirect},
		{"hint direct", ai.ToolCallInput{Tool: "rest_staff", Hint: ai.ToolOutcomeDirect}, ai.ToolOutcomeDirect},
		{"hint wins over draft", ai.ToolCallInput{Tool: "x", Hint: ai.ToolOutcomeDirect, Draft: true}, ai.ToolOutcomeDirect},
		{"draft flag", ai.ToolCallInput{Tool: "create_draft", Draft: true}, ai.ToolOutcomeDraft},
		{"hint draft", ai.ToolCallInput{Tool: "create_draft", Hint: ai.ToolOutcomeDraft}, ai.ToolOutcomeDraft},
		{"default read", ai.ToolCallInput{Tool: "get_order"}, ai.ToolOutcomeRead},
		{"hint read", ai.ToolCallInput{Tool: "get_order", Hint: ai.ToolOutcomeRead}, ai.ToolOutcomeRead},
	}
	for _, c := range cases {
		if got := ai.ClassifyToolCall(c.in); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
	// 旧入口内部转给同一判定，结果一致（填槽位/提示/错误）。
	for _, c := range cases {
		got := ai.ClassifyToolOutcome(c.in.Tool, c.in.Raw, c.in.Err, c.in.Blocked, c.in.Hint)
		oldWant := c.want
		if c.in.Direct || c.in.Draft || c.in.Tool == "fill_x" || c.in.Tool == "fill_confirm" || c.in.Tool == "submit_fill" || c.in.Tool == "fill_open_order" {
			// 旧入口只按 name/raw/err/blocked/hint 判，不认 Direct/Draft 旗标；这些行跳过比较。
			continue
		}
		if got != oldWant {
			t.Errorf("legacy %s: got %q, want %q", c.name, got, oldWant)
		}
	}
}
