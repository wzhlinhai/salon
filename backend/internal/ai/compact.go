package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"unicode/utf8"

	"github.com/wzhlinhai/salon/backend/internal/ops"
)

// RoleCompaction 是后台会话 JSON 里一条压缩记录的角色：它不发给模型，只记下摘要和第一条保留消息的位置。
const RoleCompaction = "compaction"

// SummaryPrefix 是摘要作为一条 user 消息发给模型时的固定开头；压缩函数也靠它认出「上一份摘要」。
const SummaryPrefix = "【之前的摘要】"

const (
	// DefaultContextWindow 是默认的上下文窗口（token）：默认模型 AI_MODEL=deepseek-flash（DeepSeek V4.1 Flash），
	// DeepSeek 官方定价页 https://api-docs.deepseek.com/quick_start/pricing 写的上下文长度是 1M，
	// 2026-11-29 核对；取较小的十进制值 1000000，宁早不晚。
	DefaultContextWindow = 1_000_000
	// ReserveTokens 是给下一次回复和估算误差留的空位：上下文超过「窗口 − 它」就压缩（照 pi 的 reserveTokens）。
	ReserveTokens = 16384
	// KeepRecentTokens 是压缩时保留不动的最近原文量，估算值不少于它（照 pi 的 keepRecentTokens）。
	KeepRecentTokens = 20000

	// summaryMaxRunes 是一份摘要最多保留的字数。Model 接口没有 max_tokens，输出长度只能靠提示约束，
	// 再按这个字数截断兜底：6000 字约合 4096 token 的输出预算（中文按 1 字 0.6–1 token 算）。
	summaryMaxRunes = 6000
	// summaryToolResultRunes 是摘要请求里一条工具结果最多带的字数；摘要不需要整份原始数据，也免得摘要请求自己超窗口。
	summaryToolResultRunes = 2000
)

// CompactConfig 是上下文压缩的三个数：窗口、预留量、保留的最近原文量。全零值表示用默认值。
type CompactConfig struct {
	Window     int
	Reserve    int
	KeepRecent int
}

// DefaultCompactConfig 返回默认的压缩配置：1M 窗口、预留 16384、保留 20000。
func DefaultCompactConfig() CompactConfig {
	return CompactConfig{Window: DefaultContextWindow, Reserve: ReserveTokens, KeepRecent: KeepRecentTokens}
}

// resolved 把全零值换成默认配置。
func (c CompactConfig) resolved() CompactConfig {
	if c == (CompactConfig{}) {
		return DefaultCompactConfig()
	}
	return c
}

// Compaction 是一次压缩的结果：新摘要，和输入消息里第一条保留消息的下标。
type Compaction struct {
	Summary   string
	FirstKept int
}

// Compactor 是两个循环共用的上下文压缩（相当于 pi 的 transformContext）。
// Meta 提供调用者、收件箱、会话和时刻，摘要调用记录时 RunKind 固定为 RunKindCompaction。
type Compactor struct {
	Config CompactConfig
	Model  Model
	Record CallRecorder
	Meta   ModelCall

	// summaryFailed 记下这个 Compactor 的摘要调用失败过。Compactor 只活在一次提问或一次运行里，
	// 所以失败后这次循环剩下的各轮都跳过压缩；否则服务商持续失败时每轮都重试，白白多花请求和等待。
	summaryFailed bool
}

// Compact 在每次调模型前调用：估算的上下文超过「窗口 − 预留量」时，保留最近 KeepRecent token 的原文，
// 更早的部分（含上一份摘要）让模型写成六栏摘要，返回「摘要 user 消息 + 保留的原文」；
// 没超过、没有可摘要的部分或摘要调用失败时原样返回 messages 和 nil（失败只记日志，由模型调用自己处理超窗口）；
// 失败过一次后，同一个 Compactor 不再重试摘要。
// messages 开头的 system 消息永不进摘要；紧跟其后以 SummaryPrefix 开头的 user 消息是上一份摘要，新摘要在它的基础上增量地写。
// tools 的定义计入估算。返回的保留消息清掉了 Usage：它们记的是压缩前的上下文用量，不再适用。
func (c *Compactor) Compact(ctx context.Context, messages []Message, tools []ops.Tool) ([]Message, *Compaction) {
	cfg := c.Config.resolved()
	if c.summaryFailed {
		return messages, nil
	}
	if estimateContext(messages, tools) <= cfg.Window-cfg.Reserve {
		return messages, nil
	}
	system := 0
	for system < len(messages) && messages[system].Role == RoleSystem {
		system++
	}
	start, previous := system, ""
	if start < len(messages) && isSummaryMessage(messages[start]) {
		previous = strings.TrimPrefix(messages[start].Content, SummaryPrefix)
		start++
	}
	cut := findCut(messages, start, cfg.KeepRecent)
	if cut <= start {
		return messages, nil
	}
	summary, err := c.summarize(ctx, previous, messages[start:cut])
	if err != nil {
		c.summaryFailed = true
		slog.Warn("ai compaction: summary call failed, sending the original context", "err", err, "store_id", c.Meta.StoreID)
		return messages, nil
	}
	out := make([]Message, 0, system+1+len(messages)-cut)
	out = append(out, messages[:system]...)
	out = append(out, Message{Role: RoleUser, Content: SummaryPrefix + summary})
	for _, message := range messages[cut:] {
		message.Usage = nil
		out = append(out, message)
	}
	return out, &Compaction{Summary: summary, FirstKept: cut}
}

func isSummaryMessage(m Message) bool {
	return m.Role == RoleUser && strings.HasPrefix(m.Content, SummaryPrefix)
}

// findCut 从末尾往前累计估算 token，累计到 keep 后把切点前移到最近的合法切点，返回第一条保留消息的下标。
// 合法切点是 user 或 assistant 消息的开头：tool 消息永远不当切点，assistant 的 tool_calls 和它后面的工具结果因此总在同一边。
// 切点前移（保留得更多）而不是后移，保证保留的原文估算不少于 keep。
// 全部消息加起来不到 keep、或前移到 start 都说明没有可摘要的部分，返回 start。
func findCut(messages []Message, start, keep int) int {
	total := 0
	for i := len(messages) - 1; i >= start; i-- {
		total += estimateMessage(messages[i])
		if total < keep {
			continue
		}
		for ; i > start; i-- {
			if role := messages[i].Role; role == RoleUser || role == RoleAssistant {
				return i
			}
		}
		return start
	}
	return start
}

// estimateContext 估算整个上下文的 token：最近一条带用量的 assistant 响应的 input_tokens 加上它和之后的消息的估算；
// 没有这样的响应（第一次调用、或服务商没给用量）时全部用估算，工具定义也计入。
func estimateContext(messages []Message, tools []ops.Tool) int {
	for i := len(messages) - 1; i >= 0; i-- {
		message := messages[i]
		if message.Role == RoleAssistant && message.Usage != nil && message.Usage.InputTokens != nil {
			total := int(*message.Usage.InputTokens)
			for _, later := range messages[i:] {
				total += estimateMessage(later)
			}
			return total
		}
	}
	total := estimateTools(tools)
	for _, message := range messages {
		total += estimateMessage(message)
	}
	return total
}

// estimateMessage 估算一条消息的 token：每个 rune 记 1 token。DeepSeek 文档的换算是中文约 0.6、英文约 0.3 token/字符，
// 按 1 计是有意保守，宁可早压缩。
func estimateMessage(m Message) int {
	total := utf8.RuneCountInString(m.Content)
	for _, call := range m.ToolCalls {
		total += utf8.RuneCountInString(call.Name) + utf8.RuneCountInString(call.Arguments)
	}
	return total
}

func estimateTools(tools []ops.Tool) int {
	if len(tools) == 0 {
		return 0
	}
	raw, err := json.Marshal(tools)
	if err != nil {
		return 0
	}
	return utf8.RuneCount(raw)
}

// summarize 让模型把 previous（上一份摘要，可为空）和 older 写成新摘要。摘要请求只有一条 system 和一条 user，不带工具定义。
func (c Compactor) summarize(ctx context.Context, previous string, older []Message) (string, error) {
	if c.Model == nil {
		return "", ErrNotConfigured
	}
	var request strings.Builder
	if previous != "" {
		request.WriteString("<上一份摘要>\n" + previous + "\n</上一份摘要>\n\n")
	}
	request.WriteString("<对话>\n" + serializeForSummary(older) + "\n</对话>\n\n")
	if previous != "" {
		request.WriteString("在上一份摘要的基础上，把<对话>里的新内容并进去，输出更新后的完整摘要。")
	} else {
		request.WriteString("为<对话>写摘要。")
	}
	meta := c.Meta
	meta.RunKind = RunKindCompaction
	reply, err := ChatRecorded(ctx, c.Model, []Message{
		{Role: RoleSystem, Content: summarySystemPrompt},
		{Role: RoleUser, Content: request.String()},
	}, nil, meta, c.Record)
	if err != nil {
		return "", err
	}
	summary := strings.TrimSpace(reply.Content)
	if summary == "" {
		return "", errors.New("empty summary")
	}
	if utf8.RuneCountInString(summary) > summaryMaxRunes {
		summary = string([]rune(summary)[:summaryMaxRunes])
	}
	return summary, nil
}

// summarySystemPrompt 是摘要请求的提示：六栏结构照 pi 的压缩摘要格式。
// 对话作为文本放进 user 消息而不是原样发给模型，免得模型把它当成要接着回答的对话。
const summarySystemPrompt = `你要把一段对话压缩成一份结构化摘要，供另一位模型接着工作。只输出摘要本身，不要回答对话里的问题，不要调用工具。

照 pi 的压缩摘要格式，按下面六栏写，某一栏没有内容就写「无」：

## 目标
[用户想完成什么]

## 约束与偏好
- [用户提过的要求和偏好]

## 进展
### 已完成
- [x] [做完的事]

### 进行中
- [ ] [正在做的事]

### 卡住
- [遇到的问题，没有就写无]

## 关键决定
- **[决定]**：[理由]

## 下一步
1. [接下来该做什么]

## 关键上下文
- [接着工作必须用到的数据，例如对象编号、金额、日期]

规则：
- 如果给了<上一份摘要>，在它的基础上更新：保留仍然有用的信息，做完的事移到已完成，加入<对话>里的新进展，过时的删掉；不要重写成另一份。
- ` + SummaryPrivacyRule + `
- 保留确切的编号、金额、日期和名称，不要编造对话里没有的内容。
- 全文不超过 4000 字。`

// SummaryPrivacyRule 是摘要提示里的隐私要求：摘要会留在会话里长期发给模型，不能带出顾客的身份信息。
const SummaryPrivacyRule = "摘要里不得写顾客姓名和手机号：原文里出现时，姓名写成「某位顾客」，手机号直接省略。"

// serializeForSummary 把消息写成纯文本，每条一段；工具结果截到 summaryToolResultRunes 字。
func serializeForSummary(messages []Message) string {
	var b strings.Builder
	for _, m := range messages {
		switch m.Role {
		case RoleUser:
			b.WriteString("[用户] " + m.Content + "\n")
		case RoleAssistant:
			if m.Content != "" {
				b.WriteString("[助手] " + m.Content + "\n")
			}
			for _, call := range m.ToolCalls {
				fmt.Fprintf(&b, "[助手调用工具] %s(%s)\n", call.Name, call.Arguments)
			}
		case RoleTool:
			result := m.Content
			if utf8.RuneCountInString(result) > summaryToolResultRunes {
				result = string([]rune(result)[:summaryToolResultRunes]) + "（后略）"
			}
			b.WriteString("[工具结果] " + result + "\n")
		}
	}
	return strings.TrimSpace(b.String())
}
