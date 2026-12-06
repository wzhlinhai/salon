package ai

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/wzhlinhai/salon/backend/internal/ops"
)

// isDeferred 报告 name 是不是这次运行里按需取用的起草工具（Loop.Deferred）。
func (l *Loop) isDeferred(name string) bool {
	return slices.ContainsFunc(l.Deferred, func(t ops.Tool) bool { return t.Name == name })
}

// addTools 把新取到的工具追加到工具列表末尾（已在列表里的不重复），不动前面已有的顺序。
func (l *Loop) addTools(added []ops.Tool) {
	for _, tool := range added {
		if !l.hasTool(tool.Name) {
			l.Tools = append(slices.Clip(l.Tools), tool)
		}
	}
}

// toolSearch 执行 tool_search：names 里每个名字要么是按需取用的起草工具（Deferred），要么是可用的外部工具（MCP）；
// 返回它们的说明和参数，added 是本次新取到、要加进工具列表末尾的工具。没有按需取用的起草工具时就是外部工具原来的 tool_search。
// 权限外的起草工具不在 Deferred 里，取它和取一个不存在的名字一样被拒绝。
func (l *Loop) toolSearch(arguments string) (raw json.RawMessage, added []ops.Tool, err error) {
	if len(l.Deferred) == 0 {
		return l.MCP.search(arguments)
	}
	var in struct {
		Names []string `json:"names"`
	}
	if err := json.Unmarshal([]byte(arguments), &in); err != nil || len(in.Names) == 0 || len(in.Names) > maxToolSearchNames {
		return nil, nil, ops.Rule(fmt.Sprintf("参数应为 names（工具名数组，1 到 %d 个）", maxToolSearchNames))
	}
	for _, name := range in.Names {
		if !l.isDeferred(name) && !l.MCP.has(name) {
			available := make([]string, 0, len(l.Deferred))
			for _, tool := range l.Deferred {
				available = append(available, tool.Name)
			}
			available = append(available, l.MCP.Names()...)
			return nil, nil, ops.Rule("没有名为 " + name + " 的可取用工具；可取用的工具：" + strings.Join(available, "、"))
		}
	}
	var out strings.Builder
	seen := map[string]bool{}
	for _, name := range in.Names {
		if seen[name] {
			continue
		}
		seen[name] = true
		if i := slices.IndexFunc(l.Deferred, func(t ops.Tool) bool { return t.Name == name }); i >= 0 {
			tool := l.Deferred[i]
			schema, _ := json.Marshal(tool.Parameters)
			fmt.Fprintf(&out, "%s\n说明：%s\n参数（JSON Schema）：%s\n\n", name, tool.Description, schema)
			added = append(added, tool)
			continue
		}
		text, tool := l.MCP.describe(name)
		out.WriteString(text)
		if tool != nil {
			added = append(added, *tool)
		}
	}
	out.WriteString("以上工具已加进工具列表，从下一步起可以直接调用。")
	return json.RawMessage(out.String()), added, nil
}

// restoreSearched 从 history 恢复取过定义的工具：重放里面的 tool_search 调用，规则错误的跳过；返回要加进工具列表的工具。
func (l *Loop) restoreSearched(history []Message) []ops.Tool {
	if len(l.Deferred) == 0 {
		return l.MCP.restore(history)
	}
	var added []ops.Tool
	for _, message := range history {
		for _, call := range message.ToolCalls {
			if call.Name != ToolSearchName {
				continue
			}
			if _, tools, err := l.toolSearch(call.Arguments); err == nil {
				added = append(added, tools...)
			}
		}
	}
	return added
}
