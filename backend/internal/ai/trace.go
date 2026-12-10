package ai

import (
	"context"
	"encoding/json"
	"strconv"

	"go.opentelemetry.io/otel/trace"

	"github.com/wzhlinhai/salon/backend/internal/aitrace"
	"github.com/wzhlinhai/salon/backend/internal/ops"
)

// 追踪（#619）：模型调用和工具执行各一个 span，属性见 aitrace。这个文件把 ai 的类型接到 aitrace 上。

// finishChatSpan 把一次模型调用的结果记进 chat span 并结束它。
func finishChatSpan(span trace.Span, model Model, message Message, err error) {
	if err != nil {
		aitrace.ChatDone(span, "", nil, "", modelErrorType(err))
		return
	}
	var usage *aitrace.Usage
	if message.Usage != nil {
		usage = &aitrace.Usage{Input: message.Usage.InputTokens, CacheRead: message.Usage.CachedInputTokens, Output: message.Usage.OutputTokens}
	}
	finish := "stop"
	switch {
	case message.Truncated:
		finish = "length"
	case len(message.ToolCalls) > 0:
		finish = "tool_calls"
	}
	// 客户端只知道请求用的模型名，响应里的模型名就取它。
	aitrace.ChatDone(span, traceModelName(model), usage, finish, "")
}

// traceModelName 是追踪里的模型名：模型说不出名字时为空（不写 "unknown"，免得被当成真的模型名）。
func traceModelName(m Model) string {
	if name := ModelName(m); name != UnknownModelName {
		return name
	}
	return ""
}

// modelErrorType 是模型调用失败的 error.type：只有类型或状态码，不带正文（同 CallErrorText）。
func modelErrorType(err error) string { return CallErrorText(err) }

// toolErrorType 是工具执行失败的 error.type：操作层给了状态码就用它，否则是 tool_error。
func toolErrorType(err error) string {
	if status := ops.StatusOf(err); status > 0 {
		return "tool_http_" + strconv.Itoa(status)
	}
	return "tool_error"
}

// traceMessage 是 gen_ai.input.messages / gen_ai.output.messages 里的一条消息（约定的 parts 结构，只取用到的几种）。
type traceMessage struct {
	Role  string      `json:"role"`
	Parts []tracePart `json:"parts"`
}

type tracePart struct {
	Type      string `json:"type"`
	Content   string `json:"content,omitempty"`
	ID        string `json:"id,omitempty"`
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments,omitempty"`
	Response  string `json:"response,omitempty"`
}

// traceMessages 把消息转成约定的结构。传进来的必须已经是去标识后、真正发给模型的那一份。
func traceMessages(messages []Message) string {
	out := make([]traceMessage, 0, len(messages))
	for _, m := range messages {
		tm := traceMessage{Role: m.Role}
		if m.Role == RoleTool {
			tm.Parts = append(tm.Parts, tracePart{Type: "tool_call_response", ID: m.ToolCallID, Response: m.Content})
		} else {
			if m.Content != "" {
				tm.Parts = append(tm.Parts, tracePart{Type: "text", Content: m.Content})
			}
			for _, call := range m.ToolCalls {
				tm.Parts = append(tm.Parts, tracePart{Type: "tool_call", ID: call.ID, Name: call.Name, Arguments: call.Arguments})
			}
		}
		out = append(out, tm)
	}
	raw, err := json.Marshal(out)
	if err != nil {
		return ""
	}
	return string(raw)
}

// traceRequest 在正文开关打开时把去标识后发出的请求放进 ctx 里的 chat span；调用方只能传真正发给模型的那一份。
func traceRequest(ctx context.Context, sent []Message) {
	if aitrace.CaptureContent() {
		aitrace.SetContent(trace.SpanFromContext(ctx), aitrace.KeyInputMessages, traceMessages(sent))
	}
}

// traceReply 同上，放模型的回复（还没把代号换回真名的那一份）。
func traceReply(ctx context.Context, reply Message) {
	if aitrace.CaptureContent() {
		reply.Role = RoleAssistant
		aitrace.SetContent(trace.SpanFromContext(ctx), aitrace.KeyOutputMessages, traceMessages([]Message{reply}))
	}
}

// textHider 是能把一段文字去标识的模型（去标识的那个）：工具的参数和结果在放进 span 前经它处理。
// 模型没有实现它（没经去标识）就不放工具正文：宁可不放，不放原文。
type textHider interface {
	HideForTrace(ctx context.Context, text string, args bool) (string, bool)
}

// traceToolContent 在开关打开时把去标识后的工具参数或结果放进工具 span。
func (l *Loop) traceToolContent(ctx context.Context, span trace.Span, key, text string, args bool) {
	if !aitrace.CaptureContent() || text == "" {
		return
	}
	hider, ok := l.Model.(textHider)
	if !ok {
		return
	}
	if hidden, ok := hider.HideForTrace(ctx, text, args); ok {
		aitrace.SetContent(span, key, hidden)
	}
}
