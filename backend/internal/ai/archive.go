package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ops"
)

const (
	// ReadToolResultName 是按段重读工具结果的工具名；压缩时旧结果的占位也指向它。
	ReadToolResultName = "read_tool_result"
	// CompactToolName 是让模型主动要求压缩上下文的工具名。
	CompactToolName = "compact"
	// ArchivePreviewRunes 是超长工具结果存档后，留在上下文里的预览字数。
	ArchivePreviewRunes = 4000
	// compactToolReply 是 compact 工具给模型的回复。
	compactToolReply = "这一批工具执行完后会压缩上下文"
)

// LoopTools 是员工对话、门店运行和员工运行的工具列表末尾固定带的两个工具（汇总运行不带）：
// 由 Loop 自己执行，不经调用方的 Execute；固定出现、顺序不变，免得前缀缓存失效。
var LoopTools = []ops.Tool{
	{
		Name: ReadToolResultName,
		Description: "按段重读一条工具结果的完整原文：tool_call_id 是那次工具调用的编号，offset 是从第几个字开始（默认 0）。" +
			"超长的结果上下文里只留了前一段预览，旧的结果可能被省略；每次最多返回 " + fmt.Sprint(MaxToolResultRunes) + " 字，末尾会说还剩多少、下一段从哪里读。",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"tool_call_id": map[string]any{"type": "string"},
				"offset":       map[string]any{"type": "integer", "minimum": 0},
			},
			"required": []string{"tool_call_id"},
		},
	},
	{
		Name:        CompactToolName,
		Description: "一段事情办完、前面的工具结果不再需要时调用：这一批工具执行完后，上下文会被压缩成摘要，之后接着办。",
		Parameters:  map[string]any{"type": "object", "properties": map[string]any{}},
	},
}

// Archive 存放超长工具结果的完整原文。实现自己绑定归属（后台会话或员工对话）和门店：
// Load 只读得到本归属下 Save 存过的结果。
type Archive interface {
	// Save 存下 toolCallID 这次调用的完整结果，返回编号。
	Save(ctx context.Context, toolCallID, content string) (uuid.UUID, error)
	// Load 按编号取回完整结果；不属于本归属的编号取不到。
	Load(ctx context.Context, id uuid.UUID) (string, error)
}

// shrinkResult 把将写进 history 的工具结果限在 MaxToolResultRunes 内：超长且有 Archive 时存档原文，
// 只留预览和说明，并返回存档编号；没有 Archive 或存档失败时退回 TruncateToolResult。read_tool_result 自己的结果本来就按段给，不处理。
func (l *Loop) shrinkResult(ctx context.Context, call ToolCall, text string) (string, *uuid.UUID) {
	if call.Name == ReadToolResultName && l.hasTool(ReadToolResultName) {
		return text, nil
	}
	total := utf8.RuneCountInString(text)
	if total <= MaxToolResultRunes {
		return text, nil
	}
	if l.Archive == nil || call.ID == "" {
		return TruncateToolResult(text), nil
	}
	id, err := l.Archive.Save(ctx, call.ID, text)
	if err != nil {
		slog.Warn("ai loop: archive tool result failed, truncating", "err", err, "tool", call.Name)
		return TruncateToolResult(text), nil
	}
	preview := string([]rune(text)[:ArchivePreviewRunes])
	return preview + archivedNotice(total), &id
}

// archivedNotice 是存档后留在预览后面的说明：告诉模型完整结果有多长、怎么接着读。
func archivedNotice(total int) string {
	return fmt.Sprintf("（结果过长，上面只是前 %d 字的预览，完整结果共 %d 字；用 %s 按 tool_call_id 和 offset 分段读，不要用预览计算总数）",
		ArchivePreviewRunes, total, ReadToolResultName)
}

func (l *Loop) hasTool(name string) bool {
	for _, tool := range l.Tools {
		if tool.Name == name {
			return true
		}
	}
	return false
}

// builtinTool 执行 Loop 自己的工具（read_tool_result、compact、load_skill、delegate、tool_search、外部工具 mcp__* 和没取过定义的按需起草工具）（工具列表里有它们时；外部工具由 MCPRun 判断）：handled 为 false 表示不是，交给调用方的 Execute。
func (l *Loop) builtinTool(ctx context.Context, history []Message, call ToolCall, compact *bool) (raw json.RawMessage, handled bool, err error) {
	switch {
	case call.Name == ReadToolResultName && l.hasTool(ReadToolResultName):
		raw, err = l.readToolResult(ctx, history, call.Arguments)
		return raw, true, err
	case call.Name == CompactToolName && l.hasTool(CompactToolName):
		*compact = true
		return json.RawMessage(compactToolReply), true, nil
	case call.Name == DelegateName && l.Delegate != nil && l.hasTool(DelegateName):
		raw, err = l.runDelegate(ctx, call)
		return raw, true, err
	case call.Name == LoadSkillName && l.hasTool(LoadSkillName):
		raw, err = loadSkill(l.Meta.RunKind, call.Arguments)
		if err != nil && len(l.ExtraSkills) > 0 {
			raw, err = loadSkillWithExtra(l.Meta.RunKind, l.ExtraSkills, call.Arguments)
		}
		return raw, true, err
	case call.Name == ToolSearchName && (l.MCP != nil || len(l.Deferred) > 0) && l.hasTool(ToolSearchName):
		var added []ops.Tool
		raw, added, err = l.toolSearch(call.Arguments)
		l.addTools(added)
		return raw, true, err
	case l.isDeferred(call.Name) && !l.hasTool(call.Name):
		// 按需取用的起草工具没取过定义就调：不执行。取过的从下一轮起在工具列表里，照常经调用方的 Execute（权限检查在那里）。
		return nil, true, ops.Rule("先用 " + ToolSearchName + " 取定义：" + call.Name)
	case strings.HasPrefix(call.Name, MCPToolPrefix) && l.MCP != nil:
		raw, err = l.MCP.call(ctx, call)
		return raw, true, err
	}
	return nil, false, nil
}

// readToolResult 返回 history 里 tool_call_id 对应的工具结果的一段：有存档就读存档，没有就是 history 里的原文。
// 只认 history 里有的 tool_call_id，所以读不到别的会话、别的员工的结果。
func (l *Loop) readToolResult(ctx context.Context, history []Message, arguments string) (json.RawMessage, error) {
	var in struct {
		ToolCallID string `json:"tool_call_id"`
		Offset     int    `json:"offset"`
	}
	if err := json.Unmarshal([]byte(arguments), &in); err != nil || in.ToolCallID == "" || in.Offset < 0 {
		return nil, ops.Rule("参数应为 tool_call_id（字符串）和 offset（不小于 0 的整数）")
	}
	var found *Message
	for i := len(history) - 1; i >= 0; i-- {
		if history[i].Role == RoleTool && history[i].ToolCallID == in.ToolCallID {
			found = &history[i]
			break
		}
	}
	if found == nil {
		return nil, ops.Rule("没有编号为 " + in.ToolCallID + " 的工具结果")
	}
	content := found.Content
	if found.ArchiveID != nil {
		if l.Archive == nil {
			return nil, errors.New("ai loop: archived tool result without archive")
		}
		full, err := l.Archive.Load(ctx, *found.ArchiveID)
		if err != nil {
			return nil, err
		}
		content = full
	}
	runes := []rune(content)
	if in.Offset >= len(runes) {
		return nil, ops.Rule(fmt.Sprintf("offset 超出范围：这条结果共 %d 字", len(runes)))
	}
	end := min(in.Offset+MaxToolResultRunes, len(runes))
	segment := string(runes[in.Offset:end])
	if end < len(runes) {
		segment += fmt.Sprintf("\n（还剩 %d 字，下一段 offset=%d）", len(runes)-end, end)
	} else {
		segment += "\n（已读完）"
	}
	return json.RawMessage(segment), nil
}
