package ai_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ai/aitest"
	"github.com/wzhlinhai/salon/backend/internal/ops"
)

// streamServer 是一个假的 OpenAI 兼容服务：流式请求按 chunks 逐条发 SSE，非流式请求发 plain；记下每次请求体。
type streamServer struct {
	mu       sync.Mutex
	bodies   []map[string]any
	chunks   []string
	plain    string
	failures int
}

func (s *streamServer) handler(t *testing.T) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
			return
		}
		s.mu.Lock()
		s.bodies = append(s.bodies, body)
		failing := s.failures > 0
		if failing {
			s.failures--
		}
		s.mu.Unlock()
		if failing {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if body["stream"] != true {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(s.plain))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, chunk := range s.chunks {
			_, _ = fmt.Fprintf(w, "data: %s\n\n", chunk)
		}
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	})
}

const (
	chunkHead  = `{"id":"c1","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"role":"assistant","content":""}}]}`
	chunkUsage = `{"id":"c1","object":"chat.completion.chunk","created":1,"model":"m","choices":[],"usage":{"prompt_tokens":120,"completion_tokens":30,"total_tokens":150,"prompt_tokens_details":{"cached_tokens":100}}}`
)

func contentChunk(text string) string {
	raw, _ := json.Marshal(text)
	return fmt.Sprintf(`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"content":%s}}]}`, raw)
}

func finishChunk(reason string) string {
	return fmt.Sprintf(`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{},"finish_reason":%q}]}`, reason)
}

func toolPiece(index int, id, name, arguments string) string {
	raw, _ := json.Marshal(arguments)
	call := fmt.Sprintf(`{"index":%d,"function":{"name":%q,"arguments":%s}`, index, name, raw)
	if id != "" {
		call = fmt.Sprintf(`{"index":%d,"id":%q,"type":"function","function":{"name":%q,"arguments":%s}`, index, id, name, raw)
	}
	return fmt.Sprintf(`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"tool_calls":[%s}]}}]}`, call)
}

const plainReply = `{"id":"c1","object":"chat.completion","created":1,"model":"m","choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant","content":"你好呀","tool_calls":[
	{"id":"call_1","type":"function","function":{"name":"list_performance","arguments":"{\"date\":\"2026-11-05\"}"}},
	{"id":"call_2","type":"function","function":{"name":"list_orders","arguments":"{\"n\":2}"}}]}}],
	"usage":{"prompt_tokens":120,"completion_tokens":30,"total_tokens":150,"prompt_tokens_details":{"cached_tokens":100}}}`

func newStreamServer(t *testing.T, s *streamServer) *ai.OpenAI {
	server := httptest.NewServer(s.handler(t))
	t.Cleanup(server.Close)
	return ai.NewOpenAIModel(ai.OpenAIConfig{BaseURL: server.URL, APIKey: "k", Model: "m"})
}

func streamingChunks() []string {
	return []string{
		chunkHead, contentChunk("你"), contentChunk("好"), contentChunk("呀"),
		toolPiece(0, "call_1", "list_performance", `{"da`), toolPiece(1, "call_2", "list_orders", `{`),
		toolPiece(0, "", "", `te":"2026-`), toolPiece(1, "", "", `"n":2}`), toolPiece(0, "", "", `11-05"}`),
		finishChunk("tool_calls"), chunkUsage,
	}
}

// 带增量回调时发 stream: true 和 include_usage，文字按到达顺序交给回调，工具调用的分片按 index 拼好，用量和非流式一致。
func TestOpenAIStreamsDeltasToolCallsAndUsage(t *testing.T) {
	s := &streamServer{chunks: streamingChunks(), plain: plainReply}
	model := newStreamServer(t, s)
	var deltas []string
	ctx := ai.WithDelta(context.Background(), func(text string) { deltas = append(deltas, text) })
	streamed, err := model.Chat(ctx, []ai.Message{{Role: ai.RoleUser, Content: "查"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(deltas, []string{"你", "好", "呀"}) {
		t.Fatalf("deltas = %q", deltas)
	}
	if s.bodies[0]["stream"] != true {
		t.Fatalf("stream = %v, want true", s.bodies[0]["stream"])
	}
	options, _ := s.bodies[0]["stream_options"].(map[string]any)
	if options["include_usage"] != true {
		t.Fatalf("stream_options = %v, want include_usage", s.bodies[0]["stream_options"])
	}
	plain, err := model.Chat(context.Background(), []ai.Message{{Role: ai.RoleUser, Content: "查"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(streamed, plain) {
		t.Fatalf("streamed = %+v, plain = %+v, want the same message", streamed, plain)
	}
	if streamed.Content != "你好呀" || len(streamed.ToolCalls) != 2 ||
		streamed.ToolCalls[0].Arguments != `{"date":"2026-11-05"}` || streamed.ToolCalls[1].Name != "list_orders" || streamed.ToolCalls[1].Arguments != `{"n":2}` {
		t.Fatalf("streamed = %+v", streamed)
	}
	if streamed.Usage == nil || streamed.Usage.InputTokens == nil || *streamed.Usage.InputTokens != 120 ||
		*streamed.Usage.OutputTokens != 30 || streamed.Usage.CachedInputTokens == nil || *streamed.Usage.CachedInputTokens != 100 {
		t.Fatalf("usage = %+v", streamed.Usage)
	}
}

// 不传回调时请求体里没有 stream 和 stream_options：行为和流式出现前完全一样。
func TestOpenAIWithoutCallbackDoesNotStream(t *testing.T) {
	s := &streamServer{chunks: streamingChunks(), plain: plainReply}
	model := newStreamServer(t, s)
	if _, err := model.Chat(context.Background(), []ai.Message{{Role: ai.RoleUser, Content: "查"}}, nil); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"stream", "stream_options"} {
		if _, ok := s.bodies[0][key]; ok {
			t.Fatalf("request without a delta callback must not carry %q: %v", key, s.bodies[0])
		}
	}
}

// 流中途出错按模型错误返回（可重试的 5xx 也一样），不吞掉已发的文字之外的任何东西。
func TestOpenAIStreamHTTPErrorIsTyped(t *testing.T) {
	s := &streamServer{failures: 1}
	model := newStreamServer(t, s)
	ctx := ai.WithDelta(context.Background(), func(string) {})
	_, err := model.Chat(ctx, []ai.Message{{Role: ai.RoleUser, Content: "查"}}, nil)
	var modelErr *ai.ModelError
	if !errors.As(err, &modelErr) || modelErr.Status != http.StatusInternalServerError {
		t.Fatalf("err = %v, want a typed 500", err)
	}
}

// 经过 Loop 的流式调用，CallRecorder 收到的用量和非流式一致（记账口径不变）。
func TestStreamedCallRecordsTheSameUsageAsPlain(t *testing.T) {
	s := &streamServer{chunks: streamingChunks(), plain: plainReply}
	model := newStreamServer(t, s)
	run := func(stream ai.StreamFunc) *ai.Usage {
		var recorded []ai.ModelCall
		loop := ai.Loop{
			Model: model, System: ai.Message{Role: ai.RoleSystem, Content: "s"}, Stream: stream,
			Record:  func(_ context.Context, call ai.ModelCall) { recorded = append(recorded, call) },
			Execute: func(context.Context, ai.ToolCall) (json.RawMessage, error) { return nil, context.Canceled },
			Hooks:   ai.Hooks{AfterRound: func(context.Context, []ai.ToolCall) *ai.Stop { return &ai.Stop{} }},
		}
		if _, err := loop.Run(context.Background(), []ai.Message{{Role: ai.RoleUser, Content: "查"}}); err != nil {
			t.Fatal(err)
		}
		if len(recorded) != 1 || !recorded[0].OK {
			t.Fatalf("recorded = %+v", recorded)
		}
		return recorded[0].Usage
	}
	streamed := run(func(ai.StreamEvent) {})
	plain := run(nil)
	if streamed == nil || !reflect.DeepEqual(streamed, plain) {
		t.Fatalf("streamed usage = %+v, plain usage = %+v", streamed, plain)
	}
}

// deltaModel 每次调用先按脚本交出文字增量再返回；失败的步骤返回 500 型模型错误。
type deltaModel struct {
	steps []deltaStep
	calls int
}

type deltaStep struct {
	deltas []string
	reply  ai.Message
	err    error
}

func (m *deltaModel) Chat(ctx context.Context, _ []ai.Message, _ []ops.Tool) (ai.Message, error) {
	step := m.steps[m.calls]
	m.calls++
	if onDelta := ai.DeltaFrom(ctx); onDelta != nil {
		for _, text := range step.deltas {
			onDelta(text)
		}
	}
	return step.reply, step.err
}

func eventTexts(events []ai.StreamEvent) []string {
	out := make([]string, len(events))
	for i, event := range events {
		out[i] = string(event.Kind) + ":" + event.Text
	}
	return out
}

// 模型文字、开始调工具、再来的文字按发生顺序送出；工具只给中文名，不带参数和结果。
func TestLoopStreamsDeltasAndToolNamesInOrder(t *testing.T) {
	const secret = "顾客手机号 13800000000"
	model := &deltaModel{steps: []deltaStep{
		{deltas: []string{"我查", "一下"}, reply: ai.Message{Content: "我查一下", ToolCalls: []ai.ToolCall{{ID: "1", Name: "list_performance", Arguments: `{"q":"` + secret + `"}`}}}},
		{deltas: []string{"好了"}, reply: ai.Message{Content: "好了"}},
	}}
	var events []ai.StreamEvent
	loop := ai.Loop{
		Model: model, System: ai.Message{Role: ai.RoleSystem, Content: "s"},
		Tools:  []ops.Tool{{Name: "list_performance", Description: "查询营业日业绩：按日期范围汇总"}},
		Stream: func(e ai.StreamEvent) { events = append(events, e) },
		Execute: func(context.Context, ai.ToolCall) (json.RawMessage, error) {
			return json.RawMessage(`"` + secret + `"`), nil
		},
	}
	if _, err := loop.Run(context.Background(), []ai.Message{{Role: ai.RoleUser, Content: "问"}}); err != nil {
		t.Fatal(err)
	}
	want := []string{"delta:我查", "delta:一下", "tool:查询营业日业绩", "delta:好了"}
	if got := eventTexts(events); !reflect.DeepEqual(got, want) {
		t.Fatalf("events = %q, want %q", got, want)
	}
	for _, text := range eventTexts(events) {
		if strings.Contains(text, secret) || strings.Contains(text, "date") {
			t.Fatalf("event %q must not carry tool arguments or results", text)
		}
	}
}

// 不设 Stream 时模型拿不到增量回调：和以前一样一次返回完整回复。
func TestLoopWithoutStreamGivesTheModelNoCallback(t *testing.T) {
	seen := false
	loop := ai.Loop{
		Model: aitest.Func(func(ctx context.Context, _ []ai.Message, _ []ops.Tool) (ai.Message, error) {
			seen = ai.DeltaFrom(ctx) != nil
			return ai.Message{Content: "好"}, nil
		}),
		System: ai.Message{Role: ai.RoleSystem, Content: "s"},
	}
	if _, err := loop.Run(context.Background(), []ai.Message{{Role: ai.RoleUser, Content: "问"}}); err != nil {
		t.Fatal(err)
	}
	if seen {
		t.Fatal("a loop without Stream must not hand the model a delta callback")
	}
}

// 这一轮模型调用重试时先送 reset，前面已送的文字作废，重试后的文字接着送。
func TestLoopStreamsResetOnRetry(t *testing.T) {
	model := &deltaModel{steps: []deltaStep{
		{deltas: []string{"半截"}, err: &ai.ModelError{Status: http.StatusInternalServerError}},
		{deltas: []string{"完整的回答"}, reply: ai.Message{Content: "完整的回答"}},
	}}
	var events []ai.StreamEvent
	loop := ai.Loop{
		Model: model, System: ai.Message{Role: ai.RoleSystem, Content: "s"},
		Stream: func(e ai.StreamEvent) { events = append(events, e) },
		Sleep:  func(context.Context, time.Duration) error { return nil },
	}
	if _, err := loop.Run(context.Background(), []ai.Message{{Role: ai.RoleUser, Content: "问"}}); err != nil {
		t.Fatal(err)
	}
	want := []string{"delta:半截", "reset:", "delta:完整的回答"}
	if got := eventTexts(events); !reflect.DeepEqual(got, want) {
		t.Fatalf("events = %q, want %q", got, want)
	}
}

// 重试的 reset 在退避等待之前发出：等待期间前端不再显示作废的半截文字。
func TestLoopStreamsResetBeforeTheRetryWait(t *testing.T) {
	model := &deltaModel{steps: []deltaStep{
		{deltas: []string{"半截"}, err: &ai.ModelError{Status: http.StatusInternalServerError}},
		{reply: ai.Message{Content: "好"}},
	}}
	var events []ai.StreamEvent
	var seenAtWait []string
	loop := ai.Loop{
		Model: model, System: ai.Message{Role: ai.RoleSystem, Content: "s"},
		Stream: func(e ai.StreamEvent) { events = append(events, e) },
		Sleep: func(context.Context, time.Duration) error {
			seenAtWait = eventTexts(events)
			return nil
		},
	}
	if _, err := loop.Run(context.Background(), []ai.Message{{Role: ai.RoleUser, Content: "问"}}); err != nil {
		t.Fatal(err)
	}
	if want := []string{"delta:半截", "reset:"}; !reflect.DeepEqual(seenAtWait, want) {
		t.Fatalf("events when the wait began = %q, want %q", seenAtWait, want)
	}
}

// 工具调用分片的 index 超过上限按格式错误处理，不去撑大内存。
func TestOpenAIStreamRejectsAHugeToolCallIndex(t *testing.T) {
	s := &streamServer{chunks: []string{chunkHead, toolPiece(1000000, "call_1", "list_orders", `{}`), finishChunk("tool_calls"), chunkUsage}}
	model := newStreamServer(t, s)
	ctx := ai.WithDelta(context.Background(), func(string) {})
	_, err := model.Chat(ctx, []ai.Message{{Role: ai.RoleUser, Content: "查"}}, nil)
	if !errors.Is(err, ai.ErrMalformedResponse) {
		t.Fatalf("err = %v, want ErrMalformedResponse", err)
	}
}

// 稀疏或从 1 开始的工具调用分片 index 不会凭空造出空的工具调用。
func TestOpenAIStreamSparseToolCallIndicesDoNotEmitPhantomCall(t *testing.T) {
	s := &streamServer{chunks: []string{
		chunkHead,
		toolPiece(1, "call_1", "list_orders", `{"n":1}`),
		toolPiece(3, "call_2", "list_performance", `{}`),
		finishChunk("tool_calls"),
		chunkUsage,
	}}
	model := newStreamServer(t, s)
	ctx := ai.WithDelta(context.Background(), func(string) {})
	msg, err := model.Chat(ctx, []ai.Message{{Role: ai.RoleUser, Content: "查"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []ai.ToolCall{
		{ID: "call_1", Name: "list_orders", Arguments: `{"n":1}`},
		{ID: "call_2", Name: "list_performance", Arguments: `{}`},
	}
	if !reflect.DeepEqual(msg.ToolCalls, want) {
		t.Fatalf("tool calls = %+v, want %+v", msg.ToolCalls, want)
	}
}

// 流式工具调用缺少 id 或函数名时按格式错误处理，避免把坏调用写进会话历史。
func TestOpenAIStreamRejectsToolCallMissingIDOrName(t *testing.T) {
	cases := []struct {
		name  string
		piece string
	}{
		{"missing_id", toolPiece(0, "", "list_orders", `{}`)},
		{"missing_name", toolPiece(0, "call_1", "", `{}`)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := &streamServer{chunks: []string{chunkHead, tc.piece, finishChunk("tool_calls"), chunkUsage}}
			model := newStreamServer(t, s)
			ctx := ai.WithDelta(context.Background(), func(string) {})
			_, err := model.Chat(ctx, []ai.Message{{Role: ai.RoleUser, Content: "查"}}, nil)
			if !errors.Is(err, ai.ErrMalformedResponse) {
				t.Fatalf("err = %v, want ErrMalformedResponse", err)
			}
		})
	}
}

// 循环自己的内部工具（读存档、压缩等）不报「正在做什么」。
func TestLoopDoesNotAnnounceItsInternalTools(t *testing.T) {
	model := &deltaModel{steps: []deltaStep{
		{reply: ai.Message{ToolCalls: []ai.ToolCall{{ID: "1", Name: ai.ReadToolResultName, Arguments: `{}`}}}},
		{reply: ai.Message{Content: "好"}},
	}}
	var events []ai.StreamEvent
	loop := ai.Loop{
		Model: model, System: ai.Message{Role: ai.RoleSystem, Content: "s"}, Tools: ai.LoopTools,
		Stream:  func(e ai.StreamEvent) { events = append(events, e) },
		Execute: func(context.Context, ai.ToolCall) (json.RawMessage, error) { return json.RawMessage(`"ok"`), nil },
	}
	if _, err := loop.Run(context.Background(), []ai.Message{{Role: ai.RoleUser, Content: "问"}}); err != nil {
		t.Fatal(err)
	}
	if len(events) != 0 {
		t.Fatalf("events = %q, want none", eventTexts(events))
	}
}
