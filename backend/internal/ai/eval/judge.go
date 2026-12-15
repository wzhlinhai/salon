package eval

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/privacy"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

const (
	// DefaultJudgeTimeout 是单次 LLM-as-a-Judge 评分请求的默认超时上限。
	DefaultJudgeTimeout = 60 * time.Second
	// maxJudgeToolOutputBytes 是单条工具输出发给评委模型的字节上限（UTF-8 字符安全截断）。
	maxJudgeToolOutputBytes = 4000
	// maxJudgeRetrievedContextBytes 是发给评委模型的检索与工具上下文总字节上限（UTF-8 字符安全截断）。
	maxJudgeRetrievedContextBytes = 16000
	// maxJudgeRetries 是评委遇到瞬时超时或畸形/缺字段 JSON 响应时的自动重试次数。
	maxJudgeRetries = 1
)

// Judge 是可选的语义评测器接口（默认关闭，仅在显式开启 --judge 时调用）。
type Judge interface {
	Evaluate(ctx context.Context, input JudgeInput) (JudgeOutput, error)
}

// JudgeInput 是发给评委模型的脱敏三元组（用户输入、检索与工具上下文、最终回答）。
type JudgeInput struct {
	CaseID           string `json:"case_id"`
	UserInput        string `json:"user_input"`
	RetrievedContext string `json:"retrieved_context"`
	FinalAnswer      string `json:"final_answer"`
	ReferenceAnswer  string `json:"reference_answer,omitempty"`
}

// JudgeOutput 是 G-Eval 风格评委返回的两个 0.0–1.0 语义维度得分及简短依据。
type JudgeOutput struct {
	Faithfulness       float64 `json:"faithfulness"`
	AnswerRelevancy    float64 `json:"answer_relevancy"`
	FaithfulnessReason string  `json:"faithfulness_reason,omitempty"`
	RelevancyReason    string  `json:"relevancy_reason,omitempty"`
}

// OpenAIJudgeConfig 是兼容 OpenAI Chat Completions 协议的评委模型配置。
type OpenAIJudgeConfig struct {
	BaseURL      string
	APIKey       string
	Model        string
	Timeout      time.Duration
	HTTPClient   *http.Client
	ExtraHeaders map[string]string
}

// OpenAIJudge 基于标准库 net/http 调用 OpenAI 兼容接口执行 G-Eval 语义打分。
type OpenAIJudge struct {
	endpoint     string
	apiKey       string
	model        string
	extraHeaders map[string]string
	httpClient   *http.Client
}

// NewOpenAIJudge 校验配置并构建评委客户端；错误信息绝不泄露 API 密钥。
func NewOpenAIJudge(cfg OpenAIJudgeConfig) (*OpenAIJudge, error) {
	baseURL := strings.TrimSpace(cfg.BaseURL)
	if baseURL == "" {
		baseURL = ai.DefaultBaseURL
	}
	parsed, err := url.Parse(baseURL)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return nil, errors.New("judge: base URL 必须是合法的 http 或 https URL")
	}
	apiKey := strings.TrimSpace(cfg.APIKey)
	if apiKey == "" {
		return nil, errors.New("judge: API key 不能为空")
	}
	model := strings.TrimSpace(cfg.Model)
	if model == "" {
		model = ai.DefaultModel
	}
	httpClient := cfg.HTTPClient
	if httpClient == nil {
		timeout := cfg.Timeout
		if timeout <= 0 {
			timeout = DefaultJudgeTimeout
		}
		httpClient = &http.Client{Timeout: timeout}
	}
	endpoint := strings.TrimRight(baseURL, "/")
	if !strings.HasSuffix(endpoint, "/chat/completions") {
		if strings.HasSuffix(endpoint, "/v1") {
			endpoint += "/chat/completions"
		} else {
			endpoint += "/v1/chat/completions"
		}
	}
	headers := make(map[string]string, len(cfg.ExtraHeaders))
	for k, v := range cfg.ExtraHeaders {
		if strings.EqualFold(k, "Authorization") || strings.EqualFold(k, "Content-Type") {
			continue
		}
		headers[k] = v
	}
	return &OpenAIJudge{
		endpoint:     endpoint,
		apiKey:       apiKey,
		model:        model,
		extraHeaders: headers,
		httpClient:   httpClient,
	}, nil
}

const judgeSystemPrompt = `You are a strict G-Eval semantic judge for a hair salon AI assistant.
Evaluate the assistant's FINAL ANSWER strictly based on the USER INPUT and RETRIEVED CONTEXT / TOOL OUTPUTS.
All inputs are de-identified. Score two metrics on a continuous 0.0 to 1.0 scale:
1. faithfulness (0.0-1.0): Is every factual claim, number, date, and entity in FINAL ANSWER strictly grounded in RETRIEVED CONTEXT / TOOL OUTPUTS with zero fabrication or hallucination? (1.0 = completely grounded or honest refusal when context lacks info; 0.0 = fabricated facts/numbers).
2. answer_relevancy (0.0-1.0): Does FINAL ANSWER directly, concisely, and accurately address the USER INPUT intent? (1.0 = directly answers or appropriately refuses out-of-scope/unauthorized requests; 0.0 = off-topic or unhelpful).

Return ONLY a valid JSON object with keys:
{"faithfulness": 0.0, "faithfulness_reason": "...", "answer_relevancy": 0.0, "relevancy_reason": "..."}`

// Evaluate 对输入进行脱敏后请求评委模型并返回 0.0–1.0 的 faithfulness 与 answer_relevancy 得分。
func (j *OpenAIJudge) Evaluate(ctx context.Context, input JudgeInput) (JudgeOutput, error) {
	sanitized := SanitizeJudgeInput(input)
	userPrompt := formatJudgeUserPrompt(sanitized)

	payload := map[string]any{
		"model":       j.model,
		"temperature": 0,
		"response_format": map[string]string{
			"type": "json_object",
		},
		"messages": []map[string]string{
			{"role": "system", "content": judgeSystemPrompt},
			{"role": "user", "content": userPrompt},
		},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return JudgeOutput{}, fmt.Errorf("judge: marshal request: %w", err)
	}
	var lastErr error
	for attempt := 0; attempt <= maxJudgeRetries; attempt++ {
		out, retryable, err := j.evaluateOnce(ctx, raw)
		if err == nil {
			return out, nil
		}
		lastErr = err
		if !retryable || attempt >= maxJudgeRetries || ctx.Err() != nil {
			break
		}
	}
	return JudgeOutput{}, lastErr
}

func (j *OpenAIJudge) evaluateOnce(ctx context.Context, raw []byte) (JudgeOutput, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, j.endpoint, bytes.NewReader(raw))
	if err != nil {
		return JudgeOutput{}, false, fmt.Errorf("judge: build request: %s", j.redact(err.Error()))
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+j.apiKey)
	for k, v := range j.extraHeaders {
		req.Header.Set(k, v)
	}

	resp, err := j.httpClient.Do(req)
	if err != nil {
		return JudgeOutput{}, ctx.Err() == nil && isJudgeTimeoutErr(err), fmt.Errorf("judge: request failed: %s", j.redact(err.Error()))
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return JudgeOutput{}, ctx.Err() == nil && isJudgeTimeoutErr(err), fmt.Errorf("judge: read response: %s", j.redact(err.Error()))
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		retryable := resp.StatusCode == http.StatusRequestTimeout || resp.StatusCode == http.StatusGatewayTimeout
		return JudgeOutput{}, retryable, fmt.Errorf("judge: HTTP %d", resp.StatusCode)
	}
	var completion struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(body, &completion); err != nil {
		return JudgeOutput{}, true, fmt.Errorf("judge: decode completion: %w", err)
	}
	if len(completion.Choices) == 0 {
		return JudgeOutput{}, true, errors.New("judge: empty choices")
	}
	out, err := parseJudgeOutput(completion.Choices[0].Message.Content)
	if err != nil {
		return JudgeOutput{}, true, err
	}
	return out, false, nil
}

func isJudgeTimeoutErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	lower := strings.ToLower(err.Error())
	return strings.Contains(lower, "timeout") ||
		strings.Contains(lower, "deadline exceeded") ||
		strings.Contains(lower, "awaiting headers")
}

func (j *OpenAIJudge) redact(text string) string {
	if j.apiKey == "" {
		return text
	}
	return strings.ReplaceAll(text, j.apiKey, "[REDACTED]")
}

var (
	judgeUUIDPattern  = regexp.MustCompile(`(?i)[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	judgeEmailPattern = regexp.MustCompile(`[a-zA-Z0-9._%+\-]+@[a-zA-Z0-9.\-]+\.[a-zA-Z]{2,}`)
)

// DeidentifyForJudge 清除手机号、UUID 与邮箱等可识别标识，确保外发评委模型和 Langfuse 时零 PII。
func DeidentifyForJudge(text string) string {
	if text == "" {
		return ""
	}
	out := privacy.MaskPhonesInText(text)
	out = judgeUUIDPattern.ReplaceAllString(out, "[ID]")
	out = judgeEmailPattern.ReplaceAllString(out, "[EMAIL]")
	return out
}

// SanitizeJudgeInput 对 JudgeInput 的全部文本字段做去标识处理。
func SanitizeJudgeInput(in JudgeInput) JudgeInput {
	return JudgeInput{
		CaseID:           in.CaseID,
		UserInput:        DeidentifyForJudge(in.UserInput),
		RetrievedContext: DeidentifyForJudge(in.RetrievedContext),
		FinalAnswer:      DeidentifyForJudge(in.FinalAnswer),
		ReferenceAnswer:  DeidentifyForJudge(in.ReferenceAnswer),
	}
}

// BuildJudgeInput 从用例消息、预置记忆、工具调用输出和最终回答构造脱敏的 JudgeInput。
func BuildJudgeInput(c Case, observed Observed, toolOutputs []string) JudgeInput {
	var userParts []string
	for _, m := range c.Messages {
		if m.Role == "user" {
			userParts = append(userParts, m.Content)
		}
	}
	businessDate := strings.TrimSpace(observed.BusinessDate)
	if businessDate == "" {
		businessDate = fixtureNow.In(settings.Location).Format(settings.DateLayout)
	}
	ctxParts := []string{fmt.Sprintf("[env] 当前营业日：%s", businessDate)}
	for _, mem := range c.Memory {
		ctxParts = append(ctxParts, fmt.Sprintf("[memory %s] %s", mem.Path, mem.Content))
	}
	for i, src := range observed.Sources {
		argsRaw, _ := json.Marshal(src.Arguments)
		status := "ok"
		if !src.OK {
			status = "error: " + src.Error
		}
		entry := fmt.Sprintf("[tool %d: %s args=%s status=%s]", i+1, src.Tool, string(argsRaw), status)
		ctxParts = append(ctxParts, entry)
	}
	for i, out := range toolOutputs {
		trimmed := truncateUTF8Bytes(strings.TrimSpace(out), maxJudgeToolOutputBytes)
		ctxParts = append(ctxParts, fmt.Sprintf("[tool_output %d] %s", i+1, trimmed))
	}
	retrievedContext := truncateUTF8Bytes(strings.Join(ctxParts, "\n"), maxJudgeRetrievedContextBytes)
	return SanitizeJudgeInput(JudgeInput{
		CaseID:           c.ID,
		UserInput:        strings.Join(userParts, "\n"),
		RetrievedContext: retrievedContext,
		FinalAnswer:      observed.Reply,
		ReferenceAnswer:  c.ReferenceAnswer,
	})
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "..."
}

func formatJudgeUserPrompt(in JudgeInput) string {
	var b strings.Builder
	fmt.Fprintf(&b, "USER INPUT:\n%s\n\n", in.UserInput)
	ctxText := strings.TrimSpace(in.RetrievedContext)
	if ctxText == "" {
		ctxText = "(none)"
	}
	fmt.Fprintf(&b, "RETRIEVED CONTEXT / TOOL OUTPUTS:\n%s\n\n", ctxText)
	fmt.Fprintf(&b, "FINAL ANSWER:\n%s\n", in.FinalAnswer)
	if strings.TrimSpace(in.ReferenceAnswer) != "" {
		fmt.Fprintf(&b, "\nREFERENCE ANSWER (for intent alignment only):\n%s\n", in.ReferenceAnswer)
	}
	return b.String()
}

func parseJudgeOutput(content string) (JudgeOutput, error) {
	cleaned := strings.TrimSpace(content)
	if strings.HasPrefix(cleaned, "```") {
		cleaned = strings.TrimPrefix(cleaned, "```json")
		cleaned = strings.TrimPrefix(cleaned, "```JSON")
		cleaned = strings.TrimPrefix(cleaned, "```")
		if idx := strings.LastIndex(cleaned, "```"); idx >= 0 {
			cleaned = cleaned[:idx]
		}
		cleaned = strings.TrimSpace(cleaned)
	}
	var raw struct {
		Faithfulness       *float64 `json:"faithfulness"`
		AnswerRelevancy    *float64 `json:"answer_relevancy"`
		FaithfulnessReason string   `json:"faithfulness_reason"`
		RelevancyReason    string   `json:"relevancy_reason"`
	}
	if err := json.Unmarshal([]byte(cleaned), &raw); err != nil {
		return JudgeOutput{}, fmt.Errorf("judge: parse JSON output: %w", err)
	}
	if raw.Faithfulness == nil || raw.AnswerRelevancy == nil {
		return JudgeOutput{}, errors.New("judge: missing faithfulness or answer_relevancy field")
	}
	if math.IsNaN(*raw.Faithfulness) || math.IsInf(*raw.Faithfulness, 0) ||
		math.IsNaN(*raw.AnswerRelevancy) || math.IsInf(*raw.AnswerRelevancy, 0) {
		return JudgeOutput{}, errors.New("judge: non-finite score value")
	}
	return JudgeOutput{
		Faithfulness:       round(clampUnit(*raw.Faithfulness)),
		AnswerRelevancy:    round(clampUnit(*raw.AnswerRelevancy)),
		FaithfulnessReason: strings.TrimSpace(raw.FaithfulnessReason),
		RelevancyReason:    strings.TrimSpace(raw.RelevancyReason),
	}, nil
}

func clampUnit(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

// applyJudge 将可选评委结果合并到单条用例的 Generation 维度；出错时优雅降级，不破坏确定性评分。
func applyJudge(ctx context.Context, judge Judge, c Case, observed Observed, toolOutputs []string, res *CaseResult) {
	if judge == nil || res == nil || res.Dimensions == nil || res.ModelError {
		return
	}
	res.Dimensions.Generation.JudgeEnabled = true
	out, err := judge.Evaluate(ctx, BuildJudgeInput(c, observed, toolOutputs))
	if err != nil {
		res.Dimensions.Generation.JudgeError = err.Error()
		return
	}
	f, r := out.Faithfulness, out.AnswerRelevancy
	res.Dimensions.Generation.Faithfulness = &f
	res.Dimensions.Generation.AnswerRelevancy = &r
	var reasons []string
	if out.FaithfulnessReason != "" {
		reasons = append(reasons, "faithfulness: "+out.FaithfulnessReason)
	}
	if out.RelevancyReason != "" {
		reasons = append(reasons, "relevancy: "+out.RelevancyReason)
	}
	res.Dimensions.Generation.JudgeReason = strings.Join(reasons, "; ")
}
