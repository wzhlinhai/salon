package ai_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ops"
)

func TestOpenAIRequestAndToolCalls(t *testing.T) {
	var request map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/chat/completions" {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer test-key" {
			t.Errorf("Authorization = %q", got)
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("decode request: %v", err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"id":"chatcmpl-1","object":"chat.completion","created":1,"model":"deepseek-flash",
			"choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant","content":"","tool_calls":[
				{"id":"call_1","type":"function","function":{"name":"list_performance","arguments":"{\"date_from\":\"2026-11-05\",\"date_to\":\"2026-11-05\"}"}}
			]}}]
		}`))
	}))
	defer server.Close()

	model := ai.NewOpenAIModel(ai.OpenAIConfig{BaseURL: server.URL, APIKey: "test-key", Model: "deepseek-flash"})
	message, err := model.Chat(context.Background(), []ai.Message{{Role: ai.RoleUser, Content: "查今天业绩"}}, []ops.Tool{{
		Name:        "list_performance",
		Description: "按营业日查询业绩",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"date_from": map[string]any{"type": "string", "format": "date"},
				"date_to":   map[string]any{"type": "string", "format": "date"},
			},
			"required": []string{"date_from", "date_to"},
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if message.Content != "" || len(message.ToolCalls) != 1 || message.ToolCalls[0].ID != "call_1" || message.ToolCalls[0].Name != "list_performance" || message.ToolCalls[0].Arguments != `{"date_from":"2026-11-05","date_to":"2026-11-05"}` {
		t.Fatalf("message = %+v", message)
	}
	if request["model"] != "deepseek-flash" {
		t.Fatalf("model = %v", request["model"])
	}
	if _, ok := request["thinking"]; ok {
		t.Fatal("DeepSeek-specific thinking must not be sent")
	}
	for _, key := range []string{"max_tokens", "max_completion_tokens"} {
		if _, ok := request[key]; ok {
			t.Fatalf("request must not cap output tokens, got %s = %v", key, request[key])
		}
	}
	tools := request["tools"].([]any)
	function := tools[0].(map[string]any)["function"].(map[string]any)
	if tools[0].(map[string]any)["type"] != "function" || function["name"] != "list_performance" {
		t.Fatalf("tools = %v", tools)
	}
	if _, ok := function["strict"]; ok {
		t.Fatal("strict mode is not enabled in P0-30")
	}
	parameters := function["parameters"].(map[string]any)
	if parameters["type"] != "object" || parameters["properties"].(map[string]any)["date_from"] == nil {
		t.Fatalf("parameters = %v", parameters)
	}
}

func TestOpenAIRejectsMalformedToolArguments(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"x","object":"chat.completion","created":1,"model":"deepseek-flash","choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant","content":"","tool_calls":[{"id":"call_1","type":"function","function":{"name":"broken","arguments":"{"}}]}}]}`))
	}))
	defer server.Close()
	model := ai.NewOpenAIModel(ai.OpenAIConfig{BaseURL: server.URL, APIKey: "test-key"})
	_, err := model.Chat(context.Background(), []ai.Message{{Role: ai.RoleUser, Content: "x"}}, nil)
	var modelErr *ai.ModelError
	if !errors.As(err, &modelErr) {
		t.Fatalf("not a ModelError: %T %v", err, err)
	}
	if !errors.Is(err, ai.ErrMalformedResponse) {
		t.Fatalf("not malformed: %T %v", modelErr.Err, modelErr.Err)
	}
}

func TestOpenAIRejectsToolCallMissingIDOrName(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"missing_id", `{"id":"x","object":"chat.completion","created":1,"model":"deepseek-flash","choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant","content":"","tool_calls":[{"id":"","type":"function","function":{"name":"get_me","arguments":"{}"}}]}}]}`},
		{"missing_name", `{"id":"x","object":"chat.completion","created":1,"model":"deepseek-flash","choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant","content":"","tool_calls":[{"id":"call_1","type":"function","function":{"name":" ","arguments":"{}"}}]}}]}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			model := ai.NewOpenAIModel(ai.OpenAIConfig{BaseURL: server.URL, APIKey: "test-key"})
			_, err := model.Chat(context.Background(), []ai.Message{{Role: ai.RoleUser, Content: "x"}}, nil)
			if !errors.Is(err, ai.ErrMalformedResponse) {
				t.Fatalf("err = %v, want ErrMalformedResponse", err)
			}
		})
	}
}

func TestOpenAIHTTPErrorsAreTyped(t *testing.T) {
	const body = `{"error":{"message":"upstream-body-secret","type":"server_error","param":null,"code":null}}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(body))
	}))
	defer server.Close()
	model := ai.NewOpenAIModel(ai.OpenAIConfig{BaseURL: server.URL, APIKey: "test-key"})
	_, err := model.Chat(context.Background(), []ai.Message{{Role: ai.RoleUser, Content: "x"}}, nil)
	var modelErr *ai.ModelError
	if !errors.As(err, &modelErr) || modelErr.Status != http.StatusInternalServerError || !errors.Is(err, ai.ErrUnavailable) {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(modelErr.Err.Error(), "HTTP 500") {
		t.Fatalf("wrapped err = %v, want HTTP status", modelErr.Err)
	}
	for _, text := range []string{"upstream-body-secret", server.URL} {
		if strings.Contains(modelErr.Err.Error(), text) || strings.Contains(err.Error(), text) {
			t.Fatalf("err = %v, must not contain %q", err, text)
		}
	}
}

func TestOpenAIExtraHeaders(t *testing.T) {
	var headers http.Header
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		headers = r.Header.Clone()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"x","object":"chat.completion","created":1,"model":"deepseek-flash","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"完成"}}]}`))
	}))
	defer server.Close()
	model := ai.NewOpenAIModel(ai.OpenAIConfig{
		BaseURL: server.URL,
		APIKey:  "test-key",
		Headers: map[string]string{
			"x-opencode-session": "salon",
			"Authorization":      "Bearer override",
			"content-type":       "text/plain",
		},
	})
	if _, err := model.Chat(context.Background(), []ai.Message{{Role: ai.RoleUser, Content: "x"}}, nil); err != nil {
		t.Fatal(err)
	}
	if got := headers.Get("x-opencode-session"); got != "salon" {
		t.Fatalf("x-opencode-session = %q", got)
	}
	if got := headers.Get("Authorization"); got != "Bearer test-key" {
		t.Fatalf("Authorization = %q, extra headers must not override it", got)
	}
	if got := headers.Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type = %q, extra headers must not override it", got)
	}
}

func TestOpenAIReasoningContentAndFinishReason(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"x","object":"chat.completion","created":1,"model":"deepseek-v4.1-flash","choices":[{"index":0,"finish_reason":"gateway_completed","message":{"role":"assistant","content":"","reasoning_content":"先查一下","tool_calls":[{"id":"call_1","type":"function","function":{"name":"get_me","arguments":"{}"}}]}}]}`))
	}))
	defer server.Close()
	model := ai.NewOpenAIModel(ai.OpenAIConfig{BaseURL: server.URL, APIKey: "test-key", Model: "deepseek-v4.1-flash"})
	message, err := model.Chat(context.Background(), []ai.Message{{Role: ai.RoleUser, Content: "x"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if message.Content != "" || len(message.ToolCalls) != 1 || message.ToolCalls[0].ID != "call_1" || message.ToolCalls[0].Name != "get_me" || message.ToolCalls[0].Arguments != "{}" {
		t.Fatalf("message = %+v", message)
	}
}

func TestOpenAITimeoutIsTyped(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(200 * time.Millisecond)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer server.Close()
	model := ai.NewOpenAIModel(ai.OpenAIConfig{BaseURL: server.URL, APIKey: "test-key", HTTPClient: &http.Client{Timeout: 20 * time.Millisecond}})
	_, err := model.Chat(context.Background(), []ai.Message{{Role: ai.RoleUser, Content: "x"}}, nil)
	var modelErr *ai.ModelError
	if !errors.As(err, &modelErr) || !errors.Is(err, ai.ErrUnavailable) {
		t.Fatalf("err = %v", err)
	}
}

func TestOpenAIEmptyChoicesIsMalformed(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"x","object":"chat.completion","created":1,"model":"deepseek-flash","choices":[]}`))
	}))
	defer server.Close()
	model := ai.NewOpenAIModel(ai.OpenAIConfig{BaseURL: server.URL, APIKey: "test-key"})
	_, err := model.Chat(context.Background(), []ai.Message{{Role: ai.RoleUser, Content: "x"}}, nil)
	if !errors.Is(err, ai.ErrMalformedResponse) {
		t.Fatalf("err = %v, want ErrMalformedResponse", err)
	}
}

func TestOpenAIEmptyToolArgumentsBecomeObject(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"x","object":"chat.completion","created":1,"model":"deepseek-flash","choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant","content":"","tool_calls":[{"id":"call_1","type":"function","function":{"name":"get_me","arguments":""}}]}}]}`))
	}))
	defer server.Close()
	model := ai.NewOpenAIModel(ai.OpenAIConfig{BaseURL: server.URL, APIKey: "test-key"})
	message, err := model.Chat(context.Background(), []ai.Message{{Role: ai.RoleUser, Content: "x"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(message.ToolCalls) != 1 || message.ToolCalls[0].Arguments != "{}" {
		t.Fatalf("tool calls = %+v", message.ToolCalls)
	}
}

// 工具参数仅有尾逗号或外层 markdown 代码块围栏时可无歧义修复为合法 JSON，且绝不改动其中的金额/字符串值。
func TestOpenAIRepairsMildToolArgumentSyntaxWithoutMutatingValues(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"x","object":"chat.completion","created":1,"model":"deepseek-flash","choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant","content":"","tool_calls":[{"id":"call_1","type":"function","function":{"name":"recharge","arguments":"` + "```json\\n{\\\"amount\\\":\\\"100.00\\\",\\\"note\\\":\\\"a,}\\\",}\\n```" + `"}}]}}]}`))
	}))
	defer server.Close()
	model := ai.NewOpenAIModel(ai.OpenAIConfig{BaseURL: server.URL, APIKey: "test-key"})
	message, err := model.Chat(context.Background(), []ai.Message{{Role: ai.RoleUser, Content: "x"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(message.ToolCalls) != 1 || message.ToolCalls[0].Arguments != `{"amount":"100.00","note":"a,}"}` {
		t.Fatalf("tool calls = %+v", message.ToolCalls)
	}
}

func TestOpenAIOutboundMessages(t *testing.T) {
	var request map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("decode request: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"x","object":"chat.completion","created":1,"model":"deepseek-flash","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"完成"}}]}`))
	}))
	defer server.Close()
	model := ai.NewOpenAIModel(ai.OpenAIConfig{BaseURL: server.URL, APIKey: "test-key"})
	message, err := model.Chat(context.Background(), []ai.Message{
		{Role: ai.RoleSystem, Content: "系统"},
		{Role: ai.RoleUser, Content: "问题"},
		{Role: ai.RoleAssistant, Content: "先查一下", ToolCalls: []ai.ToolCall{{ID: "call_1", Name: "get_me", Arguments: "{}"}}},
		{Role: ai.RoleTool, Content: "结果", ToolCallID: "call_1", Failed: true},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if message.Content != "完成" || len(message.ToolCalls) != 0 {
		t.Fatalf("message = %+v", message)
	}
	messages := request["messages"].([]any)
	if len(messages) != 4 {
		t.Fatalf("messages = %v", messages)
	}
	if messages[0].(map[string]any)["role"] != "system" || messages[0].(map[string]any)["content"] != "系统" ||
		messages[1].(map[string]any)["role"] != "user" || messages[1].(map[string]any)["content"] != "问题" {
		t.Fatalf("messages = %v", messages)
	}
	assistant := messages[2].(map[string]any)
	if assistant["role"] != "assistant" || assistant["content"] != "先查一下" {
		t.Fatalf("assistant = %v", assistant)
	}
	calls := assistant["tool_calls"].([]any)
	function := calls[0].(map[string]any)["function"].(map[string]any)
	if calls[0].(map[string]any)["id"] != "call_1" || function["name"] != "get_me" || function["arguments"] != "{}" {
		t.Fatalf("tool calls = %v", calls)
	}
	tool := messages[3].(map[string]any)
	if tool["role"] != "tool" || tool["content"] != "结果" || tool["tool_call_id"] != "call_1" {
		t.Fatalf("tool message = %v", tool)
	}
	if _, has := tool["failed"]; has || len(tool) != 3 {
		t.Fatalf("tool message carries the failed flag to the model: %v", tool)
	}
}

// JSON 模式按调用开启：开的请求体带 response_format（非流式、流式都一样），不开的没有这个字段。
func TestOpenAIJSONModeIsPerCall(t *testing.T) {
	var bodies []map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request map[string]any
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("decode request: %v", err)
		}
		bodies = append(bodies, request)
		if request["stream"] == true {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"id\":\"1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"{}\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"1","object":"chat.completion","created":1,"model":"m","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"{}"}}]}`))
	}))
	defer server.Close()
	model := ai.NewOpenAIModel(ai.OpenAIConfig{BaseURL: server.URL, APIKey: "k", Model: "m"})
	messages := []ai.Message{{Role: ai.RoleUser, Content: "x"}}
	ctx := context.Background()
	for _, c := range []context.Context{ctx, ai.WithJSONMode(ctx), ai.WithJSONMode(ai.WithDelta(ctx, func(string) {})), ai.WithDelta(ctx, func(string) {})} {
		if _, err := model.Chat(c, messages, nil); err != nil {
			t.Fatal(err)
		}
	}
	want := []bool{false, true, true, false}
	if len(bodies) != len(want) {
		t.Fatalf("requests = %d", len(bodies))
	}
	for i, on := range want {
		format, has := bodies[i]["response_format"]
		if has != on {
			t.Fatalf("request %d: response_format = %v, want present=%v", i, format, on)
		}
		if on && format.(map[string]any)["type"] != "json_object" {
			t.Fatalf("request %d: response_format = %v", i, format)
		}
	}
}

// 非流式请求被中转代理强行返回 text/event-stream 或带 data: 前缀的 SSE 响应时，自动折叠成普通 Message（文本、工具调用、用量、截断状态齐全）。
func TestOpenAINonStreamingAutoFoldsSSEResponse(t *testing.T) {
	sseBody := strings.Join([]string{
		`: proxy keepalive`,
		``,
		`data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"role":"assistant","content":"你"}}]}`,
		``,
		`data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"content":"好"}}]}`,
		``,
		`data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"list_orders","arguments":"{\"da"}}]}}]}`,
		``,
		`data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"te\":\"2026-11-05\"}"}}]}}]}`,
		``,
		`data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
		``,
		`data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"m","choices":[],"usage":{"prompt_tokens":80,"completion_tokens":20,"total_tokens":100}}`,
		``,
		`data: [DONE]`,
		``,
	}, "\n")

	cases := []struct {
		name        string
		contentType string
		body        string
	}{
		{"event_stream_header", "text/event-stream; charset=utf-8", sseBody},
		{"json_header_with_data_prefix", "application/json", strings.TrimPrefix(sseBody, ": proxy keepalive\n\n")},
		{"plain_header_with_comment_and_data", "text/plain", "\xef\xbb\xbf" + sseBody},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var sawStreamField bool
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req map[string]any
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Errorf("decode request: %v", err)
				}
				_, sawStreamField = req["stream"]
				w.Header().Set("Content-Type", tc.contentType)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()

			model := ai.NewOpenAIModel(ai.OpenAIConfig{BaseURL: server.URL, APIKey: "k", Model: "m"})
			msg, err := model.Chat(context.Background(), []ai.Message{{Role: ai.RoleUser, Content: "查"}}, nil)
			if err != nil {
				t.Fatalf("unexpected err: %v", err)
			}
			if sawStreamField {
				t.Fatal("non-streaming request must still omit stream field")
			}
			if msg.Role != ai.RoleAssistant || msg.Content != "你好" || msg.Truncated {
				t.Fatalf("msg = %+v", msg)
			}
			if len(msg.ToolCalls) != 1 || msg.ToolCalls[0].ID != "call_1" || msg.ToolCalls[0].Name != "list_orders" || msg.ToolCalls[0].Arguments != `{"date":"2026-11-05"}` {
				t.Fatalf("tool calls = %+v", msg.ToolCalls)
			}
			if msg.Usage == nil || msg.Usage.InputTokens == nil || *msg.Usage.InputTokens != 80 || msg.Usage.OutputTokens == nil || *msg.Usage.OutputTokens != 20 {
				t.Fatalf("usage = %+v", msg.Usage)
			}
		})
	}
}

// 非流式 SSE 自动折叠绝不掩盖真实错误：401/403/429/400（即便带 text/event-stream 头）和 200 SSE 内嵌 error 均原样按错误返回。
func TestOpenAINonStreamingSSEFallbackDoesNotMaskRealErrors(t *testing.T) {
	httpCases := []struct {
		name           string
		status         int
		contentType    string
		retryAfter     string
		body           string
		wantTooLong    bool
		wantRetryAfter time.Duration
	}{
		{"auth_401_event_stream", http.StatusUnauthorized, "text/event-stream", "", `{"error":{"message":"invalid api key","code":"invalid_api_key"}}`, false, 0},
		{"quota_429_event_stream", http.StatusTooManyRequests, "text/event-stream", "12", `{"error":{"message":"rate limit exceeded","code":"rate_limit_exceeded"}}`, false, 12 * time.Second},
		{"context_400_event_stream", http.StatusBadRequest, "text/event-stream", "", `{"error":{"message":"maximum context length exceeded","code":"context_length_exceeded"}}`, true, 0},
	}
	for _, tc := range httpCases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", tc.contentType)
				if tc.retryAfter != "" {
					w.Header().Set("Retry-After", tc.retryAfter)
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()

			model := ai.NewOpenAIModel(ai.OpenAIConfig{BaseURL: server.URL, APIKey: "k", Model: "m"})
			_, err := model.Chat(context.Background(), []ai.Message{{Role: ai.RoleUser, Content: "x"}}, nil)
			var modelErr *ai.ModelError
			if !errors.As(err, &modelErr) {
				t.Fatalf("err = %v, want *ModelError", err)
			}
			if modelErr.Status != tc.status {
				t.Fatalf("status = %d, want %d", modelErr.Status, tc.status)
			}
			if modelErr.ContextTooLong != tc.wantTooLong {
				t.Fatalf("ContextTooLong = %v, want %v", modelErr.ContextTooLong, tc.wantTooLong)
			}
			if modelErr.RetryAfter != tc.wantRetryAfter {
				t.Fatalf("RetryAfter = %v, want %v", modelErr.RetryAfter, tc.wantRetryAfter)
			}
		})
	}

	t.Run("sse_200_embedded_error", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"error\":{\"message\":\"insufficient_quota\",\"type\":\"insufficient_quota\"}}\n\ndata: [DONE]\n\n"))
		}))
		defer server.Close()
		model := ai.NewOpenAIModel(ai.OpenAIConfig{BaseURL: server.URL, APIKey: "k", Model: "m"})
		_, err := model.Chat(context.Background(), []ai.Message{{Role: ai.RoleUser, Content: "x"}}, nil)
		var modelErr *ai.ModelError
		if !errors.As(err, &modelErr) {
			t.Fatalf("err = %v, want *ModelError", err)
		}
	})
}

// 正常流式请求（WithDelta）与非流式 SSE 兜底共用 BOM 剥除和纯注释心跳/空帧过滤，且非 2xx 错误仍完整保留状态码与 Retry-After。
func TestOpenAIChatStreamHandlesBOMAndCommentKeepalives(t *testing.T) {
	t.Run("bom_and_keepalives", func(t *testing.T) {
		var sawStream bool
		sseBody := "\xef\xbb\xbf" + strings.Join([]string{
			`: proxy keepalive`,
			``,
			`data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"role":"assistant","content":"你"}}]}`,
			``,
			`: heartbeat`,
			``,
			`data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"content":"好"}}]}`,
			``,
			`data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"list_orders","arguments":"{\"date\":\"2026-11-05\"}"}}]}}]}`,
			``,
			`data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
			``,
			`data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"m","choices":[],"usage":{"prompt_tokens":80,"completion_tokens":20,"total_tokens":100}}`,
			``,
			`data: [DONE]`,
			``,
		}, "\n")

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req map[string]any
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Errorf("decode request: %v", err)
			}
			sawStream, _ = req["stream"].(bool)
			w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
			_, _ = w.Write([]byte(sseBody))
		}))
		defer server.Close()

		var deltas []string
		ctx := ai.WithDelta(context.Background(), func(s string) { deltas = append(deltas, s) })
		model := ai.NewOpenAIModel(ai.OpenAIConfig{BaseURL: server.URL, APIKey: "k", Model: "m"})
		msg, err := model.Chat(ctx, []ai.Message{{Role: ai.RoleUser, Content: "查"}}, nil)
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if !sawStream {
			t.Fatal("streaming request must send stream=true")
		}
		if strings.Join(deltas, "|") != "你|好" {
			t.Fatalf("deltas = %v, want [你 好]", deltas)
		}
		if msg.Content != "你好" || len(msg.ToolCalls) != 1 || msg.ToolCalls[0].Name != "list_orders" || msg.ToolCalls[0].Arguments != `{"date":"2026-11-05"}` {
			t.Fatalf("msg = %+v", msg)
		}
		if msg.Usage == nil || msg.Usage.InputTokens == nil || *msg.Usage.InputTokens != 80 || msg.Usage.OutputTokens == nil || *msg.Usage.OutputTokens != 20 {
			t.Fatalf("usage = %+v", msg.Usage)
		}
	})

	t.Run("non_2xx_error_preserved", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("Retry-After", "9")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"message":"rate limit","code":"rate_limit_exceeded"}}`))
		}))
		defer server.Close()

		ctx := ai.WithDelta(context.Background(), func(string) {})
		model := ai.NewOpenAIModel(ai.OpenAIConfig{BaseURL: server.URL, APIKey: "k", Model: "m"})
		_, err := model.Chat(ctx, []ai.Message{{Role: ai.RoleUser, Content: "查"}}, nil)
		var modelErr *ai.ModelError
		if !errors.As(err, &modelErr) {
			t.Fatalf("err = %v, want *ModelError", err)
		}
		if modelErr.Status != http.StatusTooManyRequests || modelErr.RetryAfter != 9*time.Second {
			t.Fatalf("modelErr = %+v, want status=429 retryAfter=9s", modelErr)
		}
	})
}
