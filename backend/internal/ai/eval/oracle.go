package eval

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// NewOracle 返回一条用例的 oracle 模型：按期望调用顺序发出工具调用，最后给出标准答案。
func NewOracle(c Case, f *Fixture) ai.Model {
	return &oracleModel{caseID: c.ID, calls: c.Expected, answer: c.ReferenceAnswer, fixture: f}
}

type oracleModel struct {
	caseID  string
	calls   []ExpectedCall
	answer  string
	fixture *Fixture
	call    int
	// searched 是已经用 tool_search 取过定义的工具：默认工具集不含的起草工具，oracle 和真模型一样先取再调（#568）。
	searched map[string]bool
}

func (m *oracleModel) Chat(_ context.Context, messages []ai.Message, tools []ops.Tool) (ai.Message, error) {
	if m.call >= len(m.calls) {
		return ai.Message{Role: ai.RoleAssistant, Content: m.answer}, nil
	}
	expected := m.calls[m.call]
	tool := expected.Tool
	if tool == "" && len(expected.AnyOf) > 0 {
		tool = expected.AnyOf[0]
	}
	if has := func(name string) bool {
		return slices.ContainsFunc(tools, func(t ops.Tool) bool { return t.Name == name })
	}; !has(tool) && has(ai.ToolSearchName) && !m.searched[tool] {
		if m.searched == nil {
			m.searched = map[string]bool{}
		}
		m.searched[tool] = true
		raw, err := json.Marshal(map[string]any{"names": []string{tool}})
		if err != nil {
			return ai.Message{}, err
		}
		return ai.Message{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{{ID: fmt.Sprintf("oracle_search_%d", m.call+1), Name: ai.ToolSearchName, Arguments: string(raw)}}}, nil
	}
	want := expectedArgsFor(expected, tool)
	if expected.OracleArgs != nil {
		want = expected.OracleArgs
	}
	args, err := oracleArgs(tool, want, messages, m.fixture)
	if err != nil {
		return ai.Message{}, fmt.Errorf("oracle %s: %w", m.caseID, err)
	}
	raw, err := json.Marshal(args)
	if err != nil {
		return ai.Message{}, err
	}
	m.call++
	return ai.Message{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{{
		ID:        fmt.Sprintf("oracle_%d", m.call),
		Name:      tool,
		Arguments: string(raw),
	}}}, nil
}

func oracleArgs(tool string, expected map[string]any, messages []ai.Message, f *Fixture) (map[string]any, error) {
	args, _ := deepCopy(expected).(map[string]any)
	if args == nil {
		args = map[string]any{}
	}
	args = resolveMatcherValues(args).(map[string]any)
	if tool == "update_draft_params" {
		draft := lastDraft(messages)
		if draft == nil {
			return nil, fmt.Errorf("update_draft_params 前没有草稿返回")
		}
		params, _ := draft["params"].(map[string]any)
		params, _ = deepCopy(params).(map[string]any)
		if params == nil {
			params = map[string]any{}
		}
		if overlay, ok := args["params"].(map[string]any); ok {
			mergeMap(params, overlay)
		}
		args["params"] = params
		args["id"] = draft["id"]
	}
	ownerID := f.Callers["owner"].StaffID.String()
	switch tool {
	case ai.AnalyzeDataName:
		if _, ok := args["code"]; !ok {
			args["code"] = "import pandas as pd\nprint('评测用例')"
		}
	case "open_order", "open_groupbuy_order":
		if _, ok := args["designated"]; !ok {
			args["designated"] = false
		}
	case "list_redemptions":
		if _, ok := args["from"]; !ok {
			args["from"] = f.Now.Format(settings.DateLayout)
		}
		if _, ok := args["to"]; !ok {
			args["to"] = f.Now.Format(settings.DateLayout)
		}
	case "open_card", "recharge_card":
		if _, ok := args["sales_staff_ids"]; !ok {
			args["sales_staff_ids"] = []any{ownerID}
		}
		if _, ok := args["bonus"]; !ok {
			args["bonus"] = "0.00"
		}
		if _, ok := args["payments"]; !ok {
			args["payments"] = cashPayments(args["principal"])
		}
	case "adjust_card", "reprice_order_item", "void_order":
		if _, ok := args["reason"]; !ok {
			args["reason"] = "评测用例"
		}
	}
	return args, nil
}

func resolveMatcherValues(value any) any {
	switch v := value.(type) {
	case map[string]any:
		if len(v) == 1 {
			if text, ok := v["$substring_of"].(string); ok {
				return text
			}
			if text, ok := v["$contains"].(string); ok {
				return text
			}
			if members, ok := v["$contains_all"].([]any); ok {
				return resolveMatcherValues(members)
			}
			if options, ok := v["$one_of"].([]any); ok && len(options) > 0 {
				return resolveMatcherValues(options[0])
			}
		}
		for key, item := range v {
			v[key] = resolveMatcherValues(item)
		}
		return v
	case []any:
		for i, item := range v {
			v[i] = resolveMatcherValues(item)
		}
		return v
	default:
		return value
	}
}

func cashPayments(principal any) []any {
	amount, ok := principal.(string)
	if !ok || amount == "" || amount == "0" || amount == "0.00" {
		return []any{}
	}
	return []any{map[string]any{"method": "cash", "amount": amount}}
}

func lastDraft(messages []ai.Message) map[string]any {
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role != ai.RoleTool {
			continue
		}
		var draft map[string]any
		if json.Unmarshal([]byte(messages[i].Content), &draft) != nil {
			continue
		}
		// fill_order 起好的草稿包在 {"status":"drafted","draft":{…}} 里。
		if inner, ok := draft["draft"].(map[string]any); ok {
			draft = inner
		}
		if draft["id"] != nil && draft["params"] != nil {
			return draft
		}
	}
	return nil
}

func deepCopy(value any) any {
	switch v := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, item := range v {
			out[key] = deepCopy(item)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = deepCopy(item)
		}
		return out
	default:
		return value
	}
}

func mergeMap(dst, src map[string]any) {
	for key, value := range src {
		if child, ok := value.(map[string]any); ok {
			if base, ok := dst[key].(map[string]any); ok {
				mergeMap(base, child)
				continue
			}
		}
		dst[key] = deepCopy(value)
	}
}
