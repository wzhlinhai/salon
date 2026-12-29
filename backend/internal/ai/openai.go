package ai

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	openai "github.com/openai/openai-go/v2"
	"github.com/openai/openai-go/v2/option"
	"github.com/openai/openai-go/v2/packages/param"
	"github.com/openai/openai-go/v2/packages/ssestream"
	"github.com/openai/openai-go/v2/shared"

	"github.com/wzhlinhai/salon/backend/internal/ops"
)

// DefaultBaseURL 是 DeepSeek 的 OpenAI 兼容接口地址。
const DefaultBaseURL = "https://api.deepseek.com"

// DefaultModel 是 DeepSeek V4.1 Flash 的模型名。
const DefaultModel = "deepseek-flash"

// OpenAIConfig 是 OpenAI 兼容客户端的配置。
type OpenAIConfig struct {
	BaseURL    string
	APIKey     string
	Model      string
	HTTPClient *http.Client
	Headers    map[string]string
}

// OpenAI 用 openai-go 访问 OpenAI 兼容的 Chat Completions + tools 接口。
type OpenAI struct {
	client openai.Client
	model  string
}

// NewOpenAIModel 返回一个 OpenAI 兼容模型实现；未填的地址和模型名使用 DeepSeek 默认值。
func NewOpenAIModel(cfg OpenAIConfig) *OpenAI {
	if cfg.BaseURL == "" {
		cfg.BaseURL = DefaultBaseURL
	}
	if cfg.Model == "" {
		cfg.Model = DefaultModel
	}
	opts := []option.RequestOption{
		option.WithBaseURL(cfg.BaseURL),
		option.WithAPIKey(cfg.APIKey),
		option.WithMaxRetries(0),
	}
	if cfg.HTTPClient != nil {
		opts = append(opts, option.WithHTTPClient(cfg.HTTPClient))
	}
	for key, value := range cfg.Headers {
		if forbiddenHeader(key) {
			continue
		}
		opts = append(opts, option.WithHeader(key, value))
	}
	return &OpenAI{client: openai.NewClient(opts...), model: cfg.Model}
}

// ModelName 返回请求使用的模型名，用量记录用它。
func (o *OpenAI) ModelName() string { return o.model }

// Chat 发送一次 Chat Completions 请求并解析文本与工具调用。
// ctx 带了文字增量回调（WithDelta）时走流式请求，边生成边把文字交给回调，最终拼出的回复和用量与非流式一致；
// 没带时请求体和以前完全一样（不开 stream）。
func (o *OpenAI) Chat(ctx context.Context, messages []Message, tools []ops.Tool) (Message, error) {
	params := openai.ChatCompletionNewParams{
		Messages: toOpenAIMessages(messages),
		Model:    o.model,
	}
	if len(tools) > 0 {
		params.Tools = make([]openai.ChatCompletionToolUnionParam, 0, len(tools))
		for _, tool := range tools {
			params.Tools = append(params.Tools, openai.ChatCompletionToolUnionParam{
				OfFunction: &openai.ChatCompletionFunctionToolParam{
					Function: openai.FunctionDefinitionParam{
						Name:        tool.Name,
						Description: openai.String(tool.Description),
						Parameters:  openai.FunctionParameters(tool.Parameters),
					},
				},
			})
		}
	}
	if JSONModeFrom(ctx) {
		params.ResponseFormat = openai.ChatCompletionNewParamsResponseFormatUnion{OfJSONObject: &shared.ResponseFormatJSONObjectParam{}}
	}
	if onDelta := DeltaFrom(ctx); onDelta != nil {
		return o.chatStream(ctx, params, onDelta)
	}
	var (
		folded  Message
		foldErr error
	)
	completion, err := o.client.Chat.Completions.New(ctx, params, option.WithMiddleware(func(req *http.Request, next option.MiddlewareNext) (*http.Response, error) {
		resp, err := next(req)
		if err != nil || resp == nil || resp.StatusCode < 200 || resp.StatusCode >= 300 || resp.Body == nil {
			return resp, err
		}
		if !isSSEResponse(resp) {
			return resp, nil
		}
		folded, foldErr = foldSSEResponse(resp, nil)
		return nil, errSSEFolded
	}))
	if errors.Is(err, errSSEFolded) {
		return folded, foldErr
	}
	if err != nil {
		return Message{}, modelError(err)
	}
	if len(completion.Choices) == 0 {
		return Message{}, &ModelError{Err: ErrMalformedResponse}
	}
	choice := completion.Choices[0].Message
	truncated := completion.Choices[0].FinishReason == "length"
	out := Message{Role: RoleAssistant, Content: choice.Content, Truncated: truncated}
	if completion.JSON.Usage.Valid() {
		out.Usage = parseUsage(completion.Usage.RawJSON())
	}
	for _, call := range choice.ToolCalls {
		if call.Type != "function" {
			return Message{}, &ModelError{Err: ErrMalformedResponse}
		}
		function := call.AsFunction().Function
		toolCall, err := finishToolCall(call.ID, function.Name, function.Arguments, truncated)
		if err != nil {
			return Message{}, err
		}
		out.ToolCalls = append(out.ToolCalls, toolCall)
	}
	return out, nil
}

// finishToolCall 校验工具调用的编号、名称与参数：未截断时缺少编号或名称、或参数不是合法 JSON 一律视为格式错误（可重试）；
// 空参数补成 "{}"；被长度截断的调用可能只收到半截，交由工具循环整批丢弃。
func finishToolCall(id, name, arguments string, truncated bool) (ToolCall, error) {
	if !truncated && (strings.TrimSpace(id) == "" || strings.TrimSpace(name) == "") {
		return ToolCall{}, &ModelError{Err: ErrMalformedResponse}
	}
	if arguments == "" {
		arguments = "{}"
	}
	if !truncated && !json.Valid([]byte(arguments)) {
		if repaired := ops.RepairJSONSyntax([]byte(arguments)); json.Valid(repaired) {
			arguments = string(repaired)
		} else {
			return ToolCall{}, &ModelError{Err: ErrMalformedResponse}
		}
	}
	return ToolCall{ID: id, Name: name, Arguments: arguments}, nil
}

// maxStreamToolCalls 是一次流式回复里工具调用分片 index 的上限（不含）；一轮不会有这么多调用。
const maxStreamToolCalls = 64

// errSSEFolded 标记 2xx SSE 响应已被中间件通过共用解码链路直接折叠，跳过 openai-go 的默认解码。
var errSSEFolded = errors.New("ai: SSE response folded via shared decoder")

// ssePeekBytes 是在 Content-Type 不是 text/event-stream 时探测响应体前缀的最大字节数。
const ssePeekBytes = 512

type bufferedReadCloser struct {
	*bufio.Reader
	io.Closer
}

// nonEmptySSEDecoder 过滤掉纯注释心跳块（如 ": keepalive\n\n"）或多余空行产生的空 data 事件，避免 openai-go 对空切片 JSON 解码报错。
type nonEmptySSEDecoder struct {
	inner ssestream.Decoder
}

func (d *nonEmptySSEDecoder) Next() bool {
	for d.inner.Next() {
		if len(bytes.TrimSpace(d.inner.Event().Data)) == 0 {
			continue
		}
		return true
	}
	return false
}

func (d *nonEmptySSEDecoder) Event() ssestream.Event { return d.inner.Event() }
func (d *nonEmptySSEDecoder) Close() error           { return d.inner.Close() }
func (d *nonEmptySSEDecoder) Err() error             { return d.inner.Err() }

// stripLeadingBOM 剥掉响应流开头的 UTF-8 BOM，避免首行 "data:" 识别失败。
func stripLeadingBOM(resp *http.Response) {
	br, ok := resp.Body.(*bufferedReadCloser)
	if !ok {
		br = &bufferedReadCloser{Reader: bufio.NewReaderSize(resp.Body, ssePeekBytes), Closer: resp.Body}
		resp.Body = br
	}
	if bom, err := br.Peek(3); err == nil && bytes.Equal(bom, []byte{0xef, 0xbb, 0xbf}) {
		_, _ = br.Discard(3)
	}
}

// isSSEResponse 判断非流式请求的 2xx 响应是不是被中转代理强行返回成了 SSE 流：
// 认 Content-Type: text/event-stream，或响应体去掉 BOM/空白后以 SSE 的 data:/event:/注释行开头。
// 探测时把读出的字节留在 bufio.Reader 里，普通 JSON 响应不受任何影响。
func isSSEResponse(resp *http.Response) bool {
	if ct := resp.Header.Get("Content-Type"); ct != "" {
		if mediaType, _, err := mime.ParseMediaType(ct); err == nil && strings.EqualFold(mediaType, "text/event-stream") {
			return true
		}
	}
	br := bufio.NewReaderSize(resp.Body, ssePeekBytes)
	resp.Body = &bufferedReadCloser{Reader: br, Closer: resp.Body}
	peek, _ := br.Peek(ssePeekBytes)
	return looksLikeSSE(peek)
}

func looksLikeSSE(prefix []byte) bool {
	trimmed := bytes.TrimPrefix(prefix, []byte{0xef, 0xbb, 0xbf})
	trimmed = bytes.TrimLeft(trimmed, " \t\r\n")
	if len(trimmed) == 0 || trimmed[0] == '{' || trimmed[0] == '[' {
		return false
	}
	if bytes.HasPrefix(trimmed, []byte("data:")) {
		return true
	}
	if !bytes.HasPrefix(trimmed, []byte("event:")) && trimmed[0] != ':' {
		return false
	}
	for _, line := range bytes.Split(trimmed, []byte("\n")) {
		line = bytes.TrimRight(line, "\r")
		if bytes.HasPrefix(line, []byte("data:")) {
			return true
		}
	}
	return false
}

// chatStream 发流式请求（stream: true，用量照 stream_options.include_usage 取）：文字增量逐段交给 onDelta，
// 工具调用的分片按 index 累加，流结束后拼成和非流式一致的回复。流中途出错按模型错误返回，已交出的文字由调用方作废。
// 2xx 响应与非流式 SSE 兜底共用 foldSSEResponse（剥除 UTF-8 BOM 与纯注释心跳/空帧），非 2xx 错误原样交回 SDK 解析。
func (o *OpenAI) chatStream(ctx context.Context, params openai.ChatCompletionNewParams, onDelta func(string)) (Message, error) {
	params.StreamOptions = openai.ChatCompletionStreamOptionsParam{IncludeUsage: openai.Bool(true)}
	var (
		folded  Message
		foldErr error
	)
	stream := o.client.Chat.Completions.NewStreaming(ctx, params, option.WithMiddleware(func(req *http.Request, next option.MiddlewareNext) (*http.Response, error) {
		resp, err := next(req)
		if err != nil || resp == nil || resp.StatusCode < 200 || resp.StatusCode >= 300 || resp.Body == nil {
			return resp, err
		}
		folded, foldErr = foldSSEResponse(resp, onDelta)
		return nil, errSSEFolded
	}))
	if errors.Is(stream.Err(), errSSEFolded) {
		return folded, foldErr
	}
	return foldChatStream(stream, onDelta)
}

// foldSSEResponse 把 2xx SSE 响应剥掉开头 UTF-8 BOM 并过滤纯注释心跳/空 data 帧后，折叠成完整 Message。
func foldSSEResponse(resp *http.Response, onDelta func(string)) (Message, error) {
	stripLeadingBOM(resp)
	decoder := &nonEmptySSEDecoder{inner: ssestream.NewDecoder(resp)}
	return foldChatStream(ssestream.NewStream[openai.ChatCompletionChunk](decoder, nil), onDelta)
}

// foldChatStream 消费一条 ChatCompletionChunk SSE 流并折叠成完整的 Message；onDelta 非空时实时透出文字增量。
func foldChatStream(stream *ssestream.Stream[openai.ChatCompletionChunk], onDelta func(string)) (Message, error) {
	defer func() { _ = stream.Close() }()
	var (
		content   strings.Builder
		finish    string
		usage     string
		sawChoice bool
		calls     []streamedCall
	)
	for stream.Next() {
		chunk := stream.Current()
		if chunk.JSON.Usage.Valid() {
			usage = chunk.Usage.RawJSON()
		}
		for _, choice := range chunk.Choices {
			if choice.Index != 0 {
				continue
			}
			sawChoice = true
			if choice.FinishReason != "" {
				finish = choice.FinishReason
			}
			if choice.Delta.Content != "" {
				content.WriteString(choice.Delta.Content)
				if onDelta != nil {
					onDelta(choice.Delta.Content)
				}
			}
			for _, piece := range choice.Delta.ToolCalls {
				// 分片按 index 累加；函数名只在该调用的首片出现（后续分片只有参数），这里照 OpenAI 兼容流的惯例逐片相加。
				// index 不会很大，超过上限当作格式错误，免得恶意或出错的流把内存撑大。
				if piece.Index < 0 || piece.Index >= maxStreamToolCalls {
					return Message{}, &ModelError{Err: ErrMalformedResponse}
				}
				for int(piece.Index) >= len(calls) {
					calls = append(calls, streamedCall{})
				}
				call := &calls[piece.Index]
				call.seen = true
				if piece.ID != "" {
					call.id = piece.ID
				}
				if piece.Type != "" && piece.Type != "function" {
					return Message{}, &ModelError{Err: ErrMalformedResponse}
				}
				call.name += piece.Function.Name
				call.arguments += piece.Function.Arguments
			}
		}
	}
	if err := stream.Err(); err != nil {
		return Message{}, modelError(err)
	}
	if !sawChoice {
		return Message{}, &ModelError{Err: ErrMalformedResponse}
	}
	truncated := finish == "length"
	out := Message{Role: RoleAssistant, Content: content.String(), Truncated: truncated}
	if usage != "" {
		out.Usage = parseUsage(usage)
	}
	for _, call := range calls {
		if !call.seen {
			continue
		}
		toolCall, err := finishToolCall(call.id, call.name, call.arguments, truncated)
		if err != nil {
			return Message{}, err
		}
		out.ToolCalls = append(out.ToolCalls, toolCall)
	}
	return out, nil
}

// streamedCall 是流式响应里一次工具调用已收到的分片。
type streamedCall struct {
	seen      bool
	id        string
	name      string
	arguments string
}

func toOpenAIMessages(messages []Message) []openai.ChatCompletionMessageParamUnion {
	out := make([]openai.ChatCompletionMessageParamUnion, 0, len(messages))
	for _, message := range messages {
		switch message.Role {
		case RoleSystem:
			out = append(out, openai.SystemMessage(message.Content))
		case RoleUser:
			out = append(out, openai.UserMessage(message.Content))
		case RoleAssistant:
			assistant := openai.ChatCompletionAssistantMessageParam{}
			if message.Content != "" {
				assistant.Content.OfString = param.NewOpt(message.Content)
			}
			for _, call := range message.ToolCalls {
				assistant.ToolCalls = append(assistant.ToolCalls, openai.ChatCompletionMessageToolCallUnionParam{
					OfFunction: &openai.ChatCompletionMessageFunctionToolCallParam{
						ID: call.ID,
						Function: openai.ChatCompletionMessageFunctionToolCallFunctionParam{
							Name:      call.Name,
							Arguments: call.Arguments,
						},
					},
				})
			}
			out = append(out, openai.ChatCompletionMessageParamUnion{OfAssistant: &assistant})
		case RoleTool:
			out = append(out, openai.ToolMessage(message.Content, message.ToolCallID))
		}
	}
	return out
}

func modelError(err error) error {
	var apiErr *openai.Error
	if errors.As(err, &apiErr) && apiErr.StatusCode != 0 {
		return &ModelError{
			Status: apiErr.StatusCode, Err: fmt.Errorf("HTTP %d", apiErr.StatusCode), RetryAfter: retryAfter(apiErr.Response),
			ContextTooLong: contextTooLongAPIError(apiErr),
		}
	}
	return &ModelError{Err: err}
}

// contextTooLongAPIError 报告上游错误是不是上下文超长：OpenAI 兼容服务的 code 为 context_length_exceeded，
// 或者 HTTP 400 且信息里提到 context length / maximum context（DeepSeek 的写法）。只看错误类型和信息，不保存正文。
func contextTooLongAPIError(apiErr *openai.Error) bool {
	if apiErr.Code == "context_length_exceeded" {
		return true
	}
	message := strings.ToLower(apiErr.Message)
	return apiErr.StatusCode == http.StatusBadRequest && (strings.Contains(message, "context length") || strings.Contains(message, "maximum context"))
}

// retryAfter 读响应的 Retry-After 头（只认秒数）；没有、不是正整数秒时为 0。
func retryAfter(response *http.Response) time.Duration {
	if response == nil {
		return 0
	}
	seconds, err := strconv.ParseInt(strings.TrimSpace(response.Header.Get("Retry-After")), 10, 32)
	if err != nil || seconds <= 0 {
		return 0
	}
	return time.Duration(seconds) * time.Second
}
