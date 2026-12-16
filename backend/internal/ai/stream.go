package ai

import (
	"context"
	"strings"

	"github.com/wzhlinhai/salon/backend/internal/ops"
)

// StreamKind 是流式输出里一个事件的种类。
type StreamKind string

// 流式事件的种类。
const (
	// StreamDelta 是模型生成的一段文字，Text 是这一段。
	StreamDelta StreamKind = "delta"
	// StreamTool 是开始调某个工具，Text 只有工具的中文名，不带参数和结果。
	StreamTool StreamKind = "tool"
	// StreamReset 是这一轮模型调用要重试：前面已经交出的文字作废。
	StreamReset StreamKind = "reset"
	// StreamChoices 是填槽位工具（工单 #615）给员工出了一张点选卡片，Text 是卡片的 JSON（slotfill.FillCard，带 tool_call_id，不含载荷）。
	StreamChoices StreamKind = "choices"
	// StreamCard 是一次只读工具调成功、出了一张结果卡片（工单 #616），Text 是卡片的 JSON（ResultCard）。
	StreamCard StreamKind = "card"
)

// StreamEvent 是员工对话在运行中往外送的一个增量事件。
type StreamEvent struct {
	Kind StreamKind
	Text string
}

// StreamFunc 接收流式事件。它在模型调用和工具循环所在的 goroutine 里同步调用，必须快速返回、不能阻塞。
type StreamFunc func(StreamEvent)

type deltaKey struct{}

// WithDelta 返回带文字增量回调的 ctx：模型客户端见到它就改用流式请求，每收到一段文字调用一次 f。
// 不带它时模型客户端的请求和以前完全一样。
func WithDelta(ctx context.Context, f func(string)) context.Context {
	return context.WithValue(ctx, deltaKey{}, f)
}

// DeltaFrom 取回 WithDelta 挂在 ctx 上的文字增量回调，没有时为 nil；模型实现（OpenAI 客户端、测试里的假模型）用它决定要不要边生成边交出文字。
func DeltaFrom(ctx context.Context) func(string) {
	f, _ := ctx.Value(deltaKey{}).(func(string))
	return f
}

type jsonModeKey struct{}

// WithJSONMode 返回要求模型只回一个 JSON 对象的 ctx：OpenAI 客户端见到它就在请求体里带 response_format: {"type":"json_object"}。
// 按调用开启，不是全局开关；不带它的调用请求体里没有这个字段。开启后回复被长度截断（Message.Truncated）要当失败处理，调用方不能解析半截 JSON。
func WithJSONMode(ctx context.Context) context.Context {
	return context.WithValue(ctx, jsonModeKey{}, true)
}

// JSONModeFrom 报告 ctx 是否带了 WithJSONMode；模型实现用它决定请求体里要不要 response_format。
func JSONModeFrom(ctx context.Context) bool {
	on, _ := ctx.Value(jsonModeKey{}).(bool)
	return on
}

// planUpdateToolName 是计划清单工具的名字（storeai 里定义）：它有自己的 plan 事件，不再另发 tool 事件。
const planUpdateToolName = "plan_update"

// streamHidden 报告这个工具是不是循环自己的内部工具：员工页面上不显示它们在做什么。
func streamHidden(name string) bool {
	return name == ReadToolResultName || name == CompactToolName || name == LoadSkillName || name == ToolSearchName || name == planUpdateToolName
}

// ToolLabel 是给员工看的工具中文名：取工具说明里第一个标点之前的部分；没有说明时用工具名。
func ToolLabel(tools []ops.Tool, name string) string {
	for _, tool := range tools {
		if tool.Name != name {
			continue
		}
		label := tool.Description
		if i := strings.IndexAny(label, "：，。（；"); i >= 0 {
			label = label[:i]
		}
		if label = strings.TrimSpace(label); label != "" {
			return label
		}
	}
	return name
}
