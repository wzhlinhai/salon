package ai_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/aitrace"
	"github.com/wzhlinhai/salon/backend/internal/ops"
)

// scriptedModel 按调用次数依次给出脚本里的回复；到头后重复最后一条。
type scriptedModel struct {
	replies []ai.Message
	errs    []error
	calls   int
}

func (m *scriptedModel) ModelName() string { return "test-model" }

func (m *scriptedModel) Chat(context.Context, []ai.Message, []ops.Tool) (ai.Message, error) {
	i := min(m.calls, len(m.replies)-1)
	m.calls++
	if i < len(m.errs) && m.errs[i] != nil {
		return ai.Message{}, m.errs[i]
	}
	return m.replies[i], nil
}

func int64p(n int64) *int64 { return &n }

// installRecorder 装一个内存记录器；capture 是正文开关。
func installRecorder(t *testing.T, capture bool) *tracetest.SpanRecorder {
	t.Helper()
	recorder := tracetest.NewSpanRecorder()
	restore := aitrace.Install(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder)), capture)
	t.Cleanup(restore)
	return recorder
}

func spanNamed(t *testing.T, spans []sdktrace.ReadOnlySpan, name string) []sdktrace.ReadOnlySpan {
	t.Helper()
	var out []sdktrace.ReadOnlySpan
	for _, s := range spans {
		if s.Name() == name {
			out = append(out, s)
		}
	}
	return out
}

func attrOf(s sdktrace.ReadOnlySpan, key string) (attribute.Value, bool) {
	for _, kv := range s.Attributes() {
		if string(kv.Key) == key {
			return kv.Value, true
		}
	}
	return attribute.Value{}, false
}

// allText 是全部 span 的全部属性、事件、状态描述和名称拼成的文字：用来断言某段正文有没有漏进去。
func allText(spans []sdktrace.ReadOnlySpan) string {
	var b strings.Builder
	for _, s := range spans {
		b.WriteString(s.Name() + "\n" + s.Status().Description + "\n")
		for _, kv := range s.Attributes() {
			b.WriteString(string(kv.Key) + "=" + kv.Value.String() + "\n")
		}
		for _, e := range s.Events() {
			b.WriteString(e.Name + "\n")
			for _, kv := range e.Attributes {
				b.WriteString(string(kv.Key) + "=" + kv.Value.String() + "\n")
			}
		}
	}
	return b.String()
}

const (
	traceName   = "测试顾客甲"
	traceQuery  = "独特提问XQ1"
	traceAnswer = "独特回答XA2"
	traceResult = "独特工具结果XR3"
	tracePhone  = "13812345678"
)

// tracedLoop 是带一次工具调用的循环：第一次模型调用要调 lookup，第二次给最终回答；模型经去标识。
func tracedLoop(execErr error) ai.Loop {
	id := uuid.New()
	book := &fakeBook{codes: []ai.CustomerCode{{ID: id, Code: "顾客A", Name: traceName}}}
	inner := &scriptedModel{replies: []ai.Message{
		{ToolCalls: []ai.ToolCall{{ID: "call-1", Name: "lookup", Arguments: `{"q":"顾客A"}`}}, Usage: &ai.Usage{InputTokens: int64p(100), CachedInputTokens: int64p(60), OutputTokens: int64p(7)}},
		{Content: traceAnswer + "，顾客A", Usage: &ai.Usage{InputTokens: int64p(120), OutputTokens: int64p(9)}},
	}}
	return ai.Loop{
		Model:  ai.Deidentify(inner, book, nil),
		System: ai.Message{Role: ai.RoleSystem, Content: "s"},
		Execute: func(context.Context, ai.ToolCall) (json.RawMessage, error) {
			if execErr != nil {
				return nil, execErr
			}
			return json.RawMessage(`{"found":"` + traceResult + `","name":"` + traceName + `","phone":"` + tracePhone + `"}`), nil
		},
	}
}

func runTracedLoop(t *testing.T, capture bool, execErr error) []sdktrace.ReadOnlySpan {
	t.Helper()
	recorder := installRecorder(t, capture)
	loop := tracedLoop(execErr)
	ctx, root := aitrace.StartAgent(context.Background(), "staff_conversation", aitrace.Attr(aitrace.KeyStoreID, "store-1"))
	if _, err := loop.Run(ctx, []ai.Message{{Role: ai.RoleUser, Content: traceQuery + traceName}}); err != nil {
		t.Fatal(err)
	}
	aitrace.End(root, "")
	return recorder.Ended()
}

func TestTraceSpanTreeAndAttributes(t *testing.T) {
	spans := runTracedLoop(t, false, nil)
	roots := spanNamed(t, spans, "invoke_agent staff_conversation")
	chats := spanNamed(t, spans, "chat test-model")
	tools := spanNamed(t, spans, "execute_tool lookup")
	if len(roots) != 1 || len(chats) != 2 || len(tools) != 1 || len(spans) != 4 {
		t.Fatalf("span tree wrong: roots=%d chats=%d tools=%d total=%d", len(roots), len(chats), len(tools), len(spans))
	}
	root := roots[0]
	for _, child := range append(chats, tools...) {
		if child.Parent().SpanID() != root.SpanContext().SpanID() || child.SpanContext().TraceID() != root.SpanContext().TraceID() {
			t.Errorf("%s is not a child of the root span", child.Name())
		}
	}
	if v, _ := attrOf(root, aitrace.KeyOperationName); v.AsString() != "invoke_agent" {
		t.Errorf("root operation = %q", v.AsString())
	}
	if v, _ := attrOf(root, aitrace.KeyStoreID); v.AsString() != "store-1" {
		t.Errorf("root store id = %q", v.AsString())
	}
	first := chats[0]
	if v, _ := attrOf(first, aitrace.KeyOperationName); v.AsString() != "chat" {
		t.Errorf("chat operation = %q", v.AsString())
	}
	for key, want := range map[string]string{aitrace.KeyRequestModel: "test-model", aitrace.KeyResponseModel: "test-model", aitrace.KeyProviderName: aitrace.Provider} {
		if v, ok := attrOf(first, key); !ok || v.AsString() != want {
			t.Errorf("%s = %q, want %q", key, v.AsString(), want)
		}
	}
	for key, want := range map[string]int64{aitrace.KeyInputTokens: 100, aitrace.KeyCacheReadTokens: 60, aitrace.KeyOutputTokens: 7} {
		if v, ok := attrOf(first, key); !ok || v.AsInt64() != want {
			t.Errorf("%s = %d, want %d", key, v.AsInt64(), want)
		}
	}
	if v, _ := attrOf(first, aitrace.KeyFinishReasons); strings.Join(v.AsStringSlice(), ",") != "tool_calls" {
		t.Errorf("first finish reasons = %v", v.AsStringSlice())
	}
	if v, _ := attrOf(chats[1], aitrace.KeyFinishReasons); strings.Join(v.AsStringSlice(), ",") != "stop" {
		t.Errorf("second finish reasons = %v", v.AsStringSlice())
	}
	if _, ok := attrOf(chats[1], aitrace.KeyCacheReadTokens); ok {
		t.Error("unknown cache tokens must not be reported as 0")
	}
	tool := tools[0]
	if v, _ := attrOf(tool, aitrace.KeyToolName); v.AsString() != "lookup" {
		t.Errorf("tool name = %q", v.AsString())
	}
	if v, _ := attrOf(tool, aitrace.KeyToolCallID); v.AsString() != "call-1" {
		t.Errorf("tool call id = %q", v.AsString())
	}
	if tool.Status().Code == codes.Error {
		t.Error("successful tool call marked as error")
	}
}

func TestTraceToolFailureMarksSpanError(t *testing.T) {
	spans := runTracedLoop(t, false, ops.Rule("规则不允许"))
	tool := spanNamed(t, spans, "execute_tool lookup")[0]
	if tool.Status().Code != codes.Error {
		t.Fatalf("tool status = %v, want Error", tool.Status().Code)
	}
	if v, ok := attrOf(tool, aitrace.KeyErrorType); !ok || v.AsString() != "tool_http_409" {
		t.Errorf("error.type = %q", v.AsString())
	}
	if strings.Contains(allText(spans), "规则不允许") {
		t.Error("error text leaked into spans")
	}
	for _, chat := range spanNamed(t, spans, "chat test-model") {
		if chat.Status().Code == codes.Error {
			t.Error("chat span marked as error after a tool failure")
		}
	}
}

func TestTraceModelFailureMarksChatSpanError(t *testing.T) {
	recorder := installRecorder(t, false)
	model := &scriptedModel{replies: []ai.Message{{}}, errs: []error{&ai.ModelError{Status: 400, Err: errors.New("正文XX")}}}
	loop := ai.Loop{Model: model, System: ai.Message{Role: ai.RoleSystem, Content: "s"}}
	if _, err := loop.Run(context.Background(), []ai.Message{{Role: ai.RoleUser, Content: "问"}}); err == nil {
		t.Fatal("want error")
	}
	chat := spanNamed(t, recorder.Ended(), "chat test-model")[0]
	if chat.Status().Code != codes.Error {
		t.Fatalf("chat status = %v", chat.Status().Code)
	}
	if v, _ := attrOf(chat, aitrace.KeyErrorType); v.AsString() != "model_http_400" {
		t.Errorf("error.type = %q", v.AsString())
	}
	if strings.Contains(allText(recorder.Ended()), "正文XX") {
		t.Error("model error text leaked")
	}
}

func TestTraceDefaultsCarryNoContent(t *testing.T) {
	text := allText(runTracedLoop(t, false, nil))
	for _, secret := range []string{traceQuery, traceAnswer, traceResult, traceName, "顾客A"} {
		if strings.Contains(text, secret) {
			t.Errorf("default spans contain content %q:\n%s", secret, text)
		}
	}
}

func TestTraceCaptureCarriesOnlyDeidentifiedContent(t *testing.T) {
	spans := runTracedLoop(t, true, nil)
	text := allText(spans)
	if strings.Contains(text, traceName) || strings.Contains(text, tracePhone) {
		t.Fatalf("real customer name or phone leaked into spans:\n%s", text)
	}
	for _, want := range []string{traceQuery, traceAnswer, traceResult, "顾客A"} {
		if !strings.Contains(text, want) {
			t.Errorf("capture on but %q missing:\n%s", want, text)
		}
	}
	tool := spanNamed(t, spans, "execute_tool lookup")[0]
	if v, ok := attrOf(tool, aitrace.KeyToolCallArguments); !ok || !strings.Contains(v.AsString(), "顾客A") {
		t.Errorf("tool arguments = %q", v.AsString())
	}
	if v, ok := attrOf(tool, aitrace.KeyToolCallResult); !ok || strings.Contains(v.AsString(), traceName) || !strings.Contains(v.AsString(), traceResult) {
		t.Errorf("tool result = %q", v.AsString())
	}
	chats := spanNamed(t, spans, "chat test-model")
	if v, ok := attrOf(chats[0], aitrace.KeyInputMessages); !ok || !strings.Contains(v.AsString(), traceQuery) {
		t.Errorf("input messages = %q", v.AsString())
	}
	if v, ok := attrOf(chats[1], aitrace.KeyOutputMessages); !ok || !strings.Contains(v.AsString(), traceAnswer) {
		t.Errorf("output messages = %q", v.AsString())
	}
}

// 模型没有经去标识（没实现 HideForTrace）时，开关打开也不放任何正文。
func TestTraceCaptureWithoutDeidentifyCarriesNoContent(t *testing.T) {
	recorder := installRecorder(t, true)
	model := &scriptedModel{replies: []ai.Message{
		{ToolCalls: []ai.ToolCall{{ID: "c", Name: "lookup", Arguments: `{"q":"` + traceName + `"}`}}},
		{Content: traceAnswer},
	}}
	loop := ai.Loop{Model: model, System: ai.Message{Role: ai.RoleSystem, Content: "s"}, Execute: func(context.Context, ai.ToolCall) (json.RawMessage, error) {
		return json.RawMessage(`"` + traceResult + `"`), nil
	}}
	if _, err := loop.Run(context.Background(), []ai.Message{{Role: ai.RoleUser, Content: traceQuery}}); err != nil {
		t.Fatal(err)
	}
	text := allText(recorder.Ended())
	for _, secret := range []string{traceQuery, traceAnswer, traceResult, traceName} {
		if strings.Contains(text, secret) {
			t.Errorf("content %q leaked without de-identification", secret)
		}
	}
}

// 模型或工具 panic 时 span 也要结束并标 Error，panic 照旧往上走。
func TestTracePanicEndsSpansAsError(t *testing.T) {
	t.Run("tool", func(t *testing.T) {
		recorder := installRecorder(t, false)
		model := &scriptedModel{replies: []ai.Message{{ToolCalls: []ai.ToolCall{{ID: "c", Name: "lookup", Arguments: `{}`}}}}}
		loop := ai.Loop{Model: model, System: ai.Message{Role: ai.RoleSystem, Content: "s"}, Execute: func(context.Context, ai.ToolCall) (json.RawMessage, error) {
			panic("tool boom")
		}}
		requirePanic(t, func() { _, _ = loop.Run(context.Background(), []ai.Message{{Role: ai.RoleUser, Content: "问"}}) })
		requireErrorSpan(t, recorder.Ended(), "execute_tool lookup")
	})
	t.Run("model", func(t *testing.T) {
		recorder := installRecorder(t, false)
		requirePanic(t, func() { _, _ = ai.ChatRecorded(context.Background(), panicModel{}, nil, nil, ai.ModelCall{}, nil) })
		requireErrorSpan(t, recorder.Ended(), "chat")
	})
}

type panicModel struct{}

func (panicModel) Chat(context.Context, []ai.Message, []ops.Tool) (ai.Message, error) {
	panic("model boom")
}

func requirePanic(t *testing.T, f func()) {
	t.Helper()
	defer func() {
		if recover() == nil {
			t.Error("the panic was swallowed")
		}
	}()
	f()
}

func requireErrorSpan(t *testing.T, spans []sdktrace.ReadOnlySpan, name string) {
	t.Helper()
	found := spanNamed(t, spans, name)
	if len(found) != 1 {
		t.Fatalf("%s spans ended = %d, want 1", name, len(found))
	}
	if found[0].Status().Code != codes.Error {
		t.Errorf("%s status = %v, want Error", name, found[0].Status().Code)
	}
	if v, _ := attrOf(found[0], aitrace.KeyErrorType); v.AsString() != "panic" {
		t.Errorf("%s error.type = %q", name, v.AsString())
	}
}

// 模型说不出名字时 span 只叫 chat，不写模型名属性（也不写 unknown）。
func TestTraceUnnamedModelHasNoModelAttributes(t *testing.T) {
	recorder := installRecorder(t, false)
	if _, err := ai.ChatRecorded(context.Background(), panicFree{}, nil, nil, ai.ModelCall{}, nil); err != nil {
		t.Fatal(err)
	}
	chat := spanNamed(t, recorder.Ended(), "chat")
	if len(chat) != 1 {
		t.Fatalf("chat spans = %d", len(chat))
	}
	for _, key := range []string{aitrace.KeyRequestModel, aitrace.KeyResponseModel} {
		if _, ok := attrOf(chat[0], key); ok {
			t.Errorf("%s must not be set for an unnamed model", key)
		}
	}
}

type panicFree struct{}

func (panicFree) Chat(context.Context, []ai.Message, []ops.Tool) (ai.Message, error) {
	return ai.Message{Content: "x"}, nil
}

// captureModel 记录收到的请求消息，并返回固定回复。
type captureModel struct {
	received [][]ai.Message
	reply    ai.Message
}

func (m *captureModel) ModelName() string { return "capture-model" }

func (m *captureModel) Chat(_ context.Context, messages []ai.Message, _ []ops.Tool) (ai.Message, error) {
	cp := make([]ai.Message, len(messages))
	copy(cp, messages)
	m.received = append(m.received, cp)
	return m.reply, nil
}

// 员工原话（exempt）发给模型时原样保留，但写进 OTel span 的 gen_ai.input.messages 必须去标识：
// 顾客姓名和手机号都不能漏进 span 属性。
func TestTraceCaptureDeidentifiesExemptMessages(t *testing.T) {
	recorder := installRecorder(t, true)
	id := uuid.New()
	book := &fakeBook{codes: []ai.CustomerCode{{ID: id, Code: "顾客A", Name: traceName}}}
	inner := &captureModel{reply: ai.Message{Content: traceAnswer + "，顾客A"}}
	exempt := func(m ai.Message) bool { return m.Role == ai.RoleUser }
	loop := ai.Loop{
		Model:  ai.Deidentify(inner, book, exempt),
		System: ai.Message{Role: ai.RoleSystem, Content: "系统提示：" + traceName},
	}
	userMsg := "给" + traceName + " " + tracePhone + " 开剪发单"
	ctx, root := aitrace.StartAgent(context.Background(), "staff_conversation", aitrace.Attr(aitrace.KeyStoreID, "store-1"))
	if _, err := loop.Run(ctx, []ai.Message{{Role: ai.RoleUser, Content: userMsg}}); err != nil {
		t.Fatal(err)
	}
	aitrace.End(root, "")

	// 1. 模型仍收到正常的 out：exempt 的员工消息原样发送，非 exempt 的系统消息已去标识。
	if len(inner.received) != 1 || len(inner.received[0]) != 2 {
		t.Fatalf("model received = %#v", inner.received)
	}
	if got := inner.received[0][0].Content; strings.Contains(got, traceName) || !strings.Contains(got, "顾客A") {
		t.Errorf("non-exempt system message to model = %q, want de-identified", got)
	}
	if got := inner.received[0][1].Content; got != userMsg {
		t.Errorf("exempt user message to model = %q, want %q", got, userMsg)
	}

	// 2. 导出的 span 属性中绝不能出现真实顾客姓名或完整手机号。
	spans := recorder.Ended()
	text := allText(spans)
	if strings.Contains(text, traceName) {
		t.Fatalf("real customer name leaked into spans:\n%s", text)
	}
	if strings.Contains(text, tracePhone) {
		t.Fatalf("real customer phone leaked into spans:\n%s", text)
	}
	chats := spanNamed(t, spans, "chat capture-model")
	if len(chats) != 1 {
		t.Fatalf("chat spans = %d, want 1", len(chats))
	}
	inputAttr, ok := attrOf(chats[0], aitrace.KeyInputMessages)
	if !ok {
		t.Fatalf("missing %s attribute on chat span", aitrace.KeyInputMessages)
	}
	if got := inputAttr.AsString(); !strings.Contains(got, "顾客A") || !strings.Contains(got, "138****5678") {
		t.Errorf("gen_ai.input.messages = %q, want de-identified code and masked phone", got)
	}
}

// 模型复述员工原话里的顾客姓名和手机号时，输出正文和工具调用参数写进 span 前也必须去标识。
func TestTraceCaptureDeidentifiesModelEchoInReplyAndToolArguments(t *testing.T) {
	recorder := installRecorder(t, true)
	book := &fakeBook{codes: []ai.CustomerCode{{ID: uuid.New(), Code: "顾客A", Name: traceName}}}
	inner := &scriptedModel{replies: []ai.Message{
		{Role: ai.RoleAssistant, Content: "复述 " + traceName + " " + tracePhone, ToolCalls: []ai.ToolCall{{ID: "c1", Name: "lookup", Arguments: `{"name":"` + traceName + `","phone":"` + tracePhone + `"}`}}},
		{Role: ai.RoleAssistant, Content: "最终回复：" + traceName + " " + tracePhone},
	}}
	loop := ai.Loop{
		Model:  ai.Deidentify(inner, book, nil),
		System: ai.Message{Role: ai.RoleSystem, Content: "系统提示"},
		Execute: func(context.Context, ai.ToolCall) (json.RawMessage, error) {
			return json.RawMessage(`{"ok":true}`), nil
		},
	}
	ctx, root := aitrace.StartAgent(context.Background(), "staff_conversation", aitrace.Attr(aitrace.KeyStoreID, "store-1"))
	if _, err := loop.Run(ctx, []ai.Message{{Role: ai.RoleUser, Content: "查 " + traceName}}); err != nil {
		t.Fatal(err)
	}
	aitrace.End(root, "")
	spans := recorder.Ended()
	text := allText(spans)
	if strings.Contains(text, traceName) || strings.Contains(text, tracePhone) {
		t.Fatalf("echoed customer name or phone leaked into spans:\n%s", text)
	}
	chats := spanNamed(t, spans, "chat test-model")
	if len(chats) != 2 {
		t.Fatalf("chat spans = %d, want 2", len(chats))
	}
	for _, chat := range chats {
		out, ok := attrOf(chat, aitrace.KeyOutputMessages)
		if !ok {
			t.Fatalf("missing %s on chat span", aitrace.KeyOutputMessages)
		}
		if got := out.AsString(); !strings.Contains(got, "顾客A") || !strings.Contains(got, "138****5678") {
			t.Errorf("gen_ai.output.messages = %q, want customer code and masked phone", got)
		}
	}
}
