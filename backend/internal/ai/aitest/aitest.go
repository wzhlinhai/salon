// Package aitest 为测试提供脚本化、可记录请求的假 ai.Model 实现。
package aitest

import (
	"context"
	"errors"
	"slices"
	"sync"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ops"
)

// Func 把普通函数直接适配为 ai.Model。
type Func func(ctx context.Context, messages []ai.Message, tools []ops.Tool) (ai.Message, error)

func (f Func) Chat(ctx context.Context, messages []ai.Message, tools []ops.Tool) (ai.Message, error) {
	return f(ctx, messages, tools)
}

// Request 记录发给假模型的一次请求快照。
type Request struct {
	Messages []ai.Message
	Tools    []ops.Tool
	JSONMode bool
}

// Model 是线程安全的脚本化假模型：记录每次请求的快照，按 Handler 或 Replies 依次响应。
type Model struct {
	// Name 非空时通过 ModelName() 暴露模型名，为空时 ai.ModelName 返回 UnknownModelName。
	Name string
	// Handler 在每次调用时执行，call 从 1 开始计数；为空时按 Replies 依次返回。
	Handler func(ctx context.Context, call int, messages []ai.Message, tools []ops.Tool) (ai.Message, error)
	// Replies 供无 Handler 时按顺序返回。
	Replies []ai.Message
	// Err 非空且无 Handler 时直接返回该错误。
	Err error

	mu   sync.Mutex
	sent []Request
}

// ModelName 返回假模型的名字，空串会被 ai.ModelName 视为未命名。
func (m *Model) ModelName() string { return m.Name }

// NewModel 创建由回调驱动并自动记录每次请求的假模型。
func NewModel(handler func(ctx context.Context, call int, messages []ai.Message, tools []ops.Tool) (ai.Message, error)) *Model {
	return &Model{Handler: handler}
}

// NewScript 创建按顺序返回固定回复并记录每次请求的假模型。
func NewScript(replies ...ai.Message) *Model {
	return &Model{Replies: replies}
}

func (m *Model) Chat(ctx context.Context, messages []ai.Message, tools []ops.Tool) (ai.Message, error) {
	m.mu.Lock()
	m.sent = append(m.sent, Request{
		Messages: slices.Clone(messages),
		Tools:    slices.Clone(tools),
		JSONMode: ai.JSONModeFrom(ctx),
	})
	call := len(m.sent)
	handler, replies, fixedErr := m.Handler, m.Replies, m.Err
	m.mu.Unlock()
	if handler != nil {
		return handler(ctx, call, messages, tools)
	}
	if fixedErr != nil {
		return ai.Message{}, fixedErr
	}
	if call > len(replies) {
		return ai.Message{}, errors.New("aitest: model has no reply for call")
	}
	return replies[call-1], nil
}

// Calls 返回累计调用次数。
func (m *Model) Calls() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.sent)
}

// Requests 返回所有已记录请求的副本。
func (m *Model) Requests() []Request {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.sent)
}

// Request 返回第 call 次（从 1 起）请求的快照。
func (m *Model) Request(call int) Request {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sent[call-1]
}

// Messages 返回每次请求收到的消息切片列表。
func (m *Model) Messages() [][]ai.Message {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([][]ai.Message, len(m.sent))
	for i, r := range m.sent {
		out[i] = r.Messages
	}
	return out
}

// Assistant 构造一条纯文本 assistant 消息。
func Assistant(content string) ai.Message {
	return ai.Message{Role: ai.RoleAssistant, Content: content}
}

// Const 返回始终回复固定文本并记录请求的假模型。
func Const(content string) *Model {
	return Reply(Assistant(content))
}

// Reply 返回始终回复同一条消息并记录请求的假模型。
func Reply(msg ai.Message) *Model {
	return &Model{Handler: func(context.Context, int, []ai.Message, []ops.Tool) (ai.Message, error) {
		return msg, nil
	}}
}

// Err 返回始终返回固定错误并记录请求的假模型。
func Err(err error) *Model {
	return &Model{Err: err}
}

// ToolCall 构造一条包含单个工具调用的 assistant 消息。
func ToolCall(id, name, args string) ai.Message {
	return ai.Message{
		Role:      ai.RoleAssistant,
		ToolCalls: []ai.ToolCall{{ID: id, Name: name, Arguments: args}},
	}
}
