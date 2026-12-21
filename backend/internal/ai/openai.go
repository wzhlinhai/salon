package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	openai "github.com/openai/openai-go/v2"
	"github.com/openai/openai-go/v2/option"
	"github.com/openai/openai-go/v2/packages/param"
	"github.com/openai/openai-go/v2/shared"

	"github.com/wzhlinhai/salon/backend/internal/ops"
)

// DefaultBaseURL 是 DeepSeek 的 OpenAI 兼容接口地址。
const DefaultBaseURL = "https://api.deepseek.com"

// DefaultModel 是 DeepSeek V4.1 Flash 的模型名。
const DefaultModel = "deepseek-flash"

// DefaultMaxTokens 是单次模型调用的默认输出 token 上限（4096）。
// 正常对话回答、结构化 JSON 和开单工具调用均远小于此值；超长内容由 Loop 的 MaxContinuations 续写。
const DefaultMaxTokens int64 = 4096

// OpenAIConfig 是 OpenAI 兼容客户端的配置。
type OpenAIConfig struct {
	BaseURL    string
	APIKey     string
	Model      string
	MaxTokens  int64
	HTTPClient *http.Client
	Headers    map[string]string
}

// OpenAI 用 openai-go 访问 OpenAI 兼容的 Chat Completions + tools 接口。
type OpenAI struct {
	client    openai.Client
	model     string
	maxTokens int64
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
	maxTokens := cfg.MaxTokens
	if maxTokens == 0 {
		maxTokens = DefaultMaxTokens
	}
	return &OpenAI{client: openai.NewClient(opts...), model: cfg.Model, maxTokens: maxTokens}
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
	if o.maxTokens > 0 {
		params.MaxTokens = openai.Int(o.maxTokens)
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
	completion, err := o.client.Chat.Completions.New(ctx, params)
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

// finishToolCall 补全一次调用的空参数；被长度截断的调用参数多半是半截 JSON：不当作格式错误，由工具循环整批丢弃。
func finishToolCall(id, name, arguments string, truncated bool) (ToolCall, error) {
	if arguments == "" {
		arguments = "{}"
	}
	if !truncated && !json.Valid([]byte(arguments)) {
		return ToolCall{}, &ModelError{Err: ErrMalformedResponse}
	}
	return ToolCall{ID: id, Name: name, Arguments: arguments}, nil
}

// maxStreamToolCalls 是一次流式回复里工具调用分片 index 的上限（不含）；一轮不会有这么多调用。
const maxStreamToolCalls = 64

// chatStream 发流式请求（stream: true，用量照 stream_options.include_usage 取）：文字增量逐段交给 onDelta，
// 工具调用的分片按 index 累加，流结束后拼成和非流式一致的回复。流中途出错按模型错误返回，已交出的文字由调用方作废。
func (o *OpenAI) chatStream(ctx context.Context, params openai.ChatCompletionNewParams, onDelta func(string)) (Message, error) {
	params.StreamOptions = openai.ChatCompletionStreamOptionsParam{IncludeUsage: openai.Bool(true)}
	stream := o.client.Chat.Completions.NewStreaming(ctx, params)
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
				onDelta(choice.Delta.Content)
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
