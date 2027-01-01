// Package ai 是 AI 对话的模型适配与工具循环。
//
// 模型只通过 Model 接口访问；生产实现使用 openai-go 访问 DeepSeek 的 OpenAI 兼容接口，
// 测试使用脚本化的假模型，不访问网络。对话提供读工具、有权限的起草工具和修改草稿参数（ADR-0001、ADR-0004）。
package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/aidirect"
	"github.com/wzhlinhai/salon/backend/internal/aioutcome"
	"github.com/wzhlinhai/salon/backend/internal/drafts"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// Role 是对话消息的角色。
const (
	RoleSystem    = "system"
	RoleUser      = "user"
	RoleAssistant = "assistant"
	RoleTool      = "tool"
)

const (
	// MaxToolResultRunes 是一次工具结果放入模型上下文前最多保留的字符数。
	MaxToolResultRunes = 16000
	// MaxDraftCallsPerAsk 是一次对话最多起草或修改草稿的次数，包括失败的调用。
	MaxDraftCallsPerAsk = 5
	// MaxAnalysisCallsPerAsk 是一次对话最多调 analyze_data 的次数，包括失败的调用（#556，ADR-0016）。
	MaxAnalysisCallsPerAsk = 5
	// AskTimeout 是一次对话的总期限，覆盖提示构造、模型调用和全部工具执行；
	// 循环不设次数和 token 上限，结束靠模型不再调工具或这个期限（中止信号）。
	AskTimeout = 120 * time.Second
	// ToolResultTruncated 是工具结果被截断时追加的说明；员工对话和后台运行共用（TruncateToolResult）。
	ToolResultTruncated = "（结果过长，只给了前一部分；请换更窄的条件或分页重查，不要用这一部分计算总数）"
	// InternalToolError 是不向模型和 sources 暴露内部错误原文时的固定文字；后台运行的工具 5xx 用同一段。
	InternalToolError = "工具执行失败"
)

var (
	// ErrNotConfigured 表示没有配置 AI 模型，HTTP 返回 503。
	ErrNotConfigured = errors.New("AI 未启用")
	// ErrUnavailable 表示模型不可达或返回了无法使用的结果。
	ErrUnavailable = errors.New("AI 暂时不可用")
	// ErrTimeout 表示一次对话超过了总期限。
	ErrTimeout = errors.New("AI 对话超时")
	// ErrMalformedResponse 表示模型响应缺少选项或工具参数不是合法 JSON。
	ErrMalformedResponse = errors.New("AI 返回了无法解析的结果")
)

// ToolCall 是模型请求的一次函数调用。
type ToolCall struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// Message 是对话中的一条消息。assistant 消息可带 tool_calls，tool 消息带 tool_call_id。
type Message struct {
	Role       string     `json:"role"`
	Content    string     `json:"content"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	// Summary 和 FirstKept 只在 Role 为 RoleCompaction 的压缩记录上有值：摘要正文，和第一条保留消息在会话数组里的下标。
	Summary   string `json:"summary,omitempty"`
	FirstKept int    `json:"first_kept,omitempty"`
	// Request 也只在压缩记录上有值：压缩时落在摘要范围里的当前请求原文，组上下文时放在摘要后面。
	Request string `json:"request,omitempty"`
	// ArchiveID 只在工具结果上有值：这条结果超长，history 里只有预览，完整原文存在存档里（Archive）这个编号下。
	ArchiveID *uuid.UUID `json:"archive_id,omitempty"`
	// Failed 只在工具结果上有值：这次调用出错、被拦下或被中断。只给运行记录看，发给模型的文字不变，也不发这个字段。
	Failed bool `json:"failed,omitempty"`
	// Usage 是模型这次响应带回的用量，只在内存里传给记账和评测：不进会话的持久化 JSON，也不发回模型。
	Usage *Usage `json:"-"`
	// Truncated 表示模型因为输出长度上限（finish_reason 为 length）而被截断，只在内存里传给工具循环：不进会话的持久化 JSON，也不发回模型。
	Truncated bool `json:"-"`
	// Images 是随这条 user 消息发给模型的图片，只在内存里：不进会话的持久化 JSON 和调用过程，图片原件在对话附件表里。
	Images []Image `json:"-"`
}

// Image 是发给模型的一张图片：类型（image/jpeg 等）和原字节。图片没法去标识，原样发出。
type Image struct {
	MediaType string
	Data      []byte
}

// Model 是一次聊天补全的模型适配接口。
type Model interface {
	Chat(ctx context.Context, messages []Message, tools []ops.Tool) (Message, error)
}

// ParseJSONReply 把 JSON 模式下模型的回复严格解成 v：被长度截断的回复、带前置解释或代码围栏的回复都解不出，返回 false。
func ParseJSONReply(reply Message, v any) bool {
	return !reply.Truncated && json.Unmarshal([]byte(reply.Content), v) == nil
}

// ModelError 是模型访问失败的类型化错误。Status 是上游 HTTP 状态码，拿不到时为 0。
type ModelError struct {
	Status int
	Err    error
	// RetryAfter 是上游用 Retry-After 头要求等待的时间，没给或不是秒数时为 0。
	RetryAfter time.Duration
	// ContextTooLong 表示上游报了上下文超长（context_length_exceeded，或 400 且信息提到 context length）；不带正文。
	ContextTooLong bool
}

func (e *ModelError) Error() string { return ErrUnavailable.Error() }

func (e *ModelError) Unwrap() error { return e.Err }

// Is 让调用方用 errors.Is(err, ErrUnavailable) 判断模型不可用，同时保留底层错误。
func (e *ModelError) Is(target error) bool {
	return target == ErrUnavailable || (e.Err != nil && errors.Is(e.Err, target))
}

// Source 是一次工具调用的来源记录，用于把回答追溯到操作、参数和结果。
type Source struct {
	Tool      string         `json:"tool"`
	Arguments map[string]any `json:"arguments"`
	OK        bool           `json:"ok"`
	Error     string         `json:"error,omitempty"`
}

// DraftView 是本次对话创建或修改的草稿及其只读预览。
type DraftView = drafts.DraftView

// Answer 是一次对话的最终回答、按顺序记录的全部工具调用来源和本次创建或修改的草稿。
type Answer struct {
	Reply   string      `json:"reply"`
	Sources []Source    `json:"sources"`
	Drafts  []DraftView `json:"drafts"`
	// Actions 是这次回答里 AI 直接办了的低风险操作（ADR-0014），给对话页显示「已改：…」和撤回按钮。
	Actions []aidirect.ActionView `json:"actions"`
	// Choices 是填槽位工具（工单 #615）给员工出的点选卡片，按出卡顺序；每张是 slotfill.StoredFillCard 的入库 JSON，带出卡的 tool_call_id。
	// 卡片里有候选顾客的姓名，只给人看：发给模型的工具结果里已经去掉。
	Choices []json.RawMessage `json:"choices,omitempty"`
	// Cards 是这次回答里只读工具出的结果卡片（工单 #616），按调用顺序；卡片只带操作名和参数，前端按本人权限再取数。
	Cards []ResultCard `json:"cards,omitempty"`
	// Skills 是这次回答里成功加载过的技能：名字到加载次数。只给技能使用统计，不进接口的返回。
	Skills map[string]int `json:"-"`
	// PeakContextRatio 是本次回答期间估算上下文占有效预算窗口的峰值比例；不进接口 JSON。
	PeakContextRatio float64 `json:"-"`
	// ToolSteps 是本次回答期间发起的工具调用总步数；不进接口 JSON。
	ToolSteps int `json:"-"`
	// LoopDetected 表示本次回答是否触发了打转/重复调用护栏；不进接口 JSON。
	LoopDetected bool `json:"-"`
	// Compactions 是本次回答期间旧轮次摘要压缩的次数；不进接口 JSON。
	Compactions int `json:"-"`
}

// Chat 执行工具循环（读、起草和修改草稿参数）。模型由 provider 提供，未配置时返回 ErrNotConfigured。
type Chat struct {
	registry       *ops.Registry
	model          func() Model
	now            func() time.Time
	businessDate   BusinessDateFunc
	timeout        time.Duration
	record         CallRecorder
	toolRecord     ToolCallRecorder
	conversationID *uuid.UUID
	extension      Extension
	compaction     CompactConfig
	archive        Archive
	request        func(Message) bool
	sleep          func(ctx context.Context, d time.Duration) error
	off            ConstraintsOff
	mcp            *MCP
	mcpCheck       func(ctx context.Context, texts []string) error
	stream         StreamFunc
	trace          TraceFunc
	// guard 是员工对话的护栏参数（预算、单价、收尾余量）；guardOn 为 false 时不设护栏。
	guard   GuardConfig
	guardOn bool
	// runID 是这一轮员工对话的 AI 运行编号（触发事件 ID）；Ask 把它放进工具执行的 ctx，
	// 供直接执行/起草按运行幂等（#727）。没有（评测等）时为零值。
	runID uuid.UUID
	// stop 和 steer 见 WithStop、WithSteer。
	stop  <-chan struct{}
	steer func(ctx context.Context) (Steer, error)
	// authorized 见 WithAuthorization。
	authorized func(Message) bool
}

// Extension 是调用方给一次对话附加的工具和提示：工具由调用方自己执行，不进操作注册表。
// Guide 是跟在固定说明后面的固定文字，Memory 放在每天变的内容之后、每人不同的内容之前（前缀缓存的顺序）。
type Extension struct {
	Tools  []ops.Tool
	Call   func(ctx context.Context, name, args string) (json.RawMessage, error)
	Guide  string
	Memory string
	// Analyzer 是员工对话的数据分析工具 analyze_data（#556）；nil 表示没有（没配执行器）。
	// 它按调用者给工具说明，调用时再检查一遍权限，所以不放进 Tools。
	Analyzer Analyzer
	// Browser 是员工对话的商家后台只读浏览工具 browse_*（#560，ADR-0017）；nil 表示没有（门店没连接任何平台，或评测不配）。
	// 工具按调用者的权限给，调用时再检查一遍，所以不放进 Tools；每次提问结束（成功、失败、中止）都调它的 End。
	Browser Browser
	// Recalled 是本轮按相关性召回的记忆。它不进系统提示（那会让每轮的前缀都变，缓存失效），
	// 而是作为一条用户消息插在最新的员工请求之前；只给这一次模型调用看，不存库。
	Recalled string
	// Direct 是员工对话里的 AI 直接执行（ADR-0014）；nil 表示没有（评测和测试不配时一律起草）。
	// 它只用于员工自己的对话：门店 AI 的运行和员工后台运行不走 Chat.Ask，一律起草。
	Direct Direct
	// ExtraSkills 是本店已由老板批准生效的门店流程；只进入 LayerMemory 动态区块与 load_skill，不影响提示词模板与指纹。
	ExtraSkills []Skill
	// external 是系统提示里的外部工具区块文字，由 Ask 按这次提问可用的外部工具填；deferred 是按需取用的起草工具区块文字（tool-trim），由 Chat 按调用者填。
	external, deferred string
	// noSkills 表示提示里不放技能目录（skills 约束被关）；noHowTo 表示固定说明里去掉两段教做法的话（howto 约束被关）；都由 Chat 填。
	noSkills, noHowTo bool
}

// AnalyzeDataName 是数据分析工具名。
const AnalyzeDataName = "analyze_data"

// Analyzer 是 analyze_data 的实现（internal/analysisdata）：Tool 按调用者的权限给工具定义，没有权限时 ok 为 false；
// Call 执行一次调用，调用者没有权限时返回 ops.ErrUnknownOperation。
type Analyzer interface {
	Tool(caller ops.Caller) (tool ops.Tool, ok bool)
	Call(ctx context.Context, caller ops.Caller, args string) (json.RawMessage, error)
}

// BrowsePrefix 是商家后台浏览工具名的共同前缀；以它开头的调用交给 Extension.Browser 执行。
const BrowsePrefix = "browse_"

// Browser 是 browse_* 工具的实现（internal/aibrowse）：Tools 按调用者的权限给工具定义（没有权限或没有已连接的平台时为空），
// Call 执行一次调用（调用者没有权限时返回 ops.ErrUnknownOperation），End 结束这次提问里打开的浏览会话、存回登录态，可重复调用。
type Browser interface {
	Tools(caller ops.Caller) []ops.Tool
	Call(ctx context.Context, caller ops.Caller, name, args string) (json.RawMessage, error)
	End(ctx context.Context)
}

// Direct 是 Extension.Direct 的接口，由 aidirect.Executor 实现：Handles 说明一个工具是不是名单里的低风险操作，
// Execute 尝试直接办；没办（Result.Executed 为 false）时调用方照常起草，并把 Result.Note 告诉模型。
type Direct interface {
	Handles(name string) bool
	Execute(ctx context.Context, caller ops.Caller, call aidirect.Call) (aidirect.Result, error)
}

func (e Extension) handles(name string) bool {
	for _, tool := range e.Tools {
		if tool.Name == name {
			return true
		}
	}
	return false
}

// BusinessDateFunc 把一个时刻换算成调用者门店的营业日。
type BusinessDateFunc func(ctx context.Context, caller ops.Caller, now time.Time) (time.Time, error)

// NewChat 返回对话服务。model 在每次请求时读取，便于测试替换且不把密钥放进注册表。
// WithRunID 设置这一轮运行编号，Ask 会把它放进工具上下文（aidirect.WithRunID），用于重放幂等（#727）。
func (c *Chat) WithRunID(id uuid.UUID) *Chat {
	c.runID = id
	return c
}

func NewChat(registry *ops.Registry, model func() Model, now func() time.Time, businessDate BusinessDateFunc) *Chat {
	return &Chat{registry: registry, model: model, now: now, businessDate: businessDate, timeout: AskTimeout}
}

// WithCallRecorder 设置模型调用记录器；不设置时不记录。返回自身，便于链式构造。
func (c *Chat) WithCallRecorder(record CallRecorder) *Chat {
	c.record = record
	return c
}

// WithToolRecorder 设置工具调用零隐私遥测记录器和所属对话编号；不设置时不记录。返回自身，便于链式构造。
func (c *Chat) WithToolRecorder(record ToolCallRecorder, conversationID *uuid.UUID) *Chat {
	c.toolRecord = record
	c.conversationID = conversationID
	return c
}

// WithCompaction 设置上下文压缩的窗口和阈值；不设置时用默认值（DefaultCompactConfig）。返回自身，便于链式构造。
func (c *Chat) WithCompaction(cfg CompactConfig) *Chat {
	c.compaction = cfg
	return c
}

// WithArchive 设置超长工具结果的存档；不设置时超长结果直接截断。返回自身，便于链式构造。
func (c *Chat) WithArchive(archive Archive) *Chat {
	c.archive = archive
	return c
}

// WithRequestFilter 设置哪些 user 消息可以算压缩后要原样留着的「当前请求」（例如排除系统转来的说明）；不设置时都算。返回自身，便于链式构造。
func (c *Chat) WithRequestFilter(request func(Message) bool) *Chat {
	c.request = request
	return c
}

// WithSleep 设置模型调用重试的等待函数；不设置时真实等待，测试注入立即返回的函数。返回自身，便于链式构造。
func (c *Chat) WithSleep(sleep func(ctx context.Context, d time.Duration) error) *Chat {
	c.sleep = sleep
	return c
}

// WithConstraintsOff 关掉 ai 包里的可关约束（skills、howto、number-bounce、loop-guard、tool-trim，见 constraints.go）；
// 不设置（nil）时全开，和以前完全一样。plan 在调用方的扩展里（storeai），不在这里。返回自身，便于链式构造。
func (c *Chat) WithConstraintsOff(off ConstraintsOff) *Chat {
	c.off = off
	return c
}

// WithMCP 设置外部工具（MCP）：m 为 nil 表示没有；check 在每次外部调用发出前检查参数里的全部字符串，返回错误就拒绝这次调用。返回自身，便于链式构造。
func (c *Chat) WithMCP(m *MCP, check func(ctx context.Context, texts []string) error) *Chat {
	c.mcp, c.mcpCheck = m, check
	return c
}

// WithStream 设置增量事件的接收函数：模型文字、开始调工具、重试；不设置时和以前完全一样（模型一次返回完整回复）。返回自身，便于链式构造。
func (c *Chat) WithStream(stream StreamFunc) *Chat {
	c.stream = stream
	return c
}

// TraceFunc 在一次提问结束时收到这次的模型消息序列（工具调用、工具结果、回复）和结果（成功为 nil）；
// 成功和失败都会调，失败时是停下来之前的那一段。ctx 不带提问的期限和取消。
type TraceFunc func(ctx context.Context, messages []Message, err error)

// WithTrace 设置提问结束时接收调用过程的函数（#597）；不设置时和以前完全一样。返回自身，便于链式构造。
func (c *Chat) WithTrace(trace TraceFunc) *Chat {
	c.trace = trace
	return c
}

// WithGuard 设置员工对话的护栏：收尾余量（不超过 WrapUpMarginCap）、花费预算和单价；
// 不设置时和以前完全一样。返回自身，便于链式构造。
func (c *Chat) WithGuard(conversation GuardConfig) *Chat {
	conversation.Margin = min(conversation.Margin, WrapUpMarginCap)
	c.guard, c.guardOn = conversation, true
	return c
}

// WithExtension 给对话附加工具和提示；不设置时和以前完全一样。返回自身，便于链式构造。
func (c *Chat) WithExtension(e Extension) *Chat {
	c.extension = e
	return c
}

// tools 是这次提问给模型的工具列表：注册表里调用者默认发的对话工具（tool-trim 开着时只含常用起草工具）、扩展工具、load_skill、tool_search、外部工具、循环内置工具，顺序固定；
// deferred 是按需用 tool_search 取用的起草工具。mcpSearch 是外部工具带来的 tool_search，有按需取用的起草工具时不论有没有外部工具都带 tool_search。
func (c *Chat) tools(caller ops.Caller, mcpSearch []ops.Tool) (tools, deferred []ops.Tool) {
	tools, deferred = SplitChatTools(c.registry, caller, c.off)
	tools = append(tools, c.extension.Tools...)
	if c.extension.Analyzer != nil {
		if tool, ok := c.extension.Analyzer.Tool(caller); ok {
			tools = append(tools, tool)
		}
	}
	if c.extension.Browser != nil {
		tools = append(tools, c.extension.Browser.Tools(caller)...)
	}
	if !c.off.Has(ConstraintSkills) {
		tools = append(tools, LoadSkillTool)
	}
	if len(deferred) > 0 {
		mcpSearch = []ops.Tool{DeferredToolSearchTool}
	}
	return append(append(tools, mcpSearch...), LoopTools...), deferred
}

// PromptFingerprint 返回这个对话给 caller 的提示词指纹：系统提示模板加扩展的固定说明，再加工具名（不含外部工具 MCP：它由配置决定，不是代码）；
// 按需取用的起草工具的区块文字由代码和调用者的权限决定，进指纹。
// 线上和评测用同一个构造函数组对话，所以各自算出的指纹相同；以后有人只改一边，对比它们的测试就会红。
func (c *Chat) PromptFingerprint(caller ops.Caller) string {
	tools, deferred := c.tools(caller, nil)
	return promptFingerprint(Extension{Guide: c.extension.Guide, deferred: deferredPromptText(deferred), noSkills: c.off.Has(ConstraintSkills), noHowTo: c.off.Has(ConstraintHowTo)}, tools)
}

// Guarded 报告这个对话设了员工对话护栏（WithGuard）；测试用它断言线上和评测的构造没有漏掉护栏。
func (c *Chat) Guarded() bool { return c.guardOn }

// Ask 用调用者本人的权限回答一组 user/assistant 消息；draftID 是人在草稿卡上点「修改」的那张草稿。
// 员工点了停止时返回 ErrStopped，同时 Answer 带上停止前已经起草、直接办了和查到的（Reply 为空）。
func (c *Chat) Ask(ctx context.Context, caller ops.Caller, draftID *uuid.UUID, history []Message) (Answer, error) {
	model := c.model()
	if model == nil {
		return Answer{}, ErrNotConfigured
	}
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	ctx = WithInteractiveCircuitPriority(ctx)
	ctx = aidirect.WithRunID(ctx, c.runID)
	caller.Channel = ops.ChannelAI
	now := c.now()
	day := settings.Date(now)
	if c.businessDate != nil {
		d, err := c.businessDate(ctx, caller, now)
		if err != nil {
			return Answer{}, askError(ctx, err)
		}
		day = d
	}
	// 这次提问可用的外部工具：没有时 mcp 为 nil，工具列表和提示都和没配置时一样。
	mcp := c.mcp.Open(ctx, RunKindChat, c.mcpCheck)
	if c.extension.Browser != nil {
		// 浏览会话在这次提问结束时一律关掉、存回登录态：成功、失败、中止都一样。
		defer c.extension.Browser.End(ctx)
	}
	tools, deferred := c.tools(caller, mcp.SearchTools())
	extension := c.extension
	extension.external, extension.deferred = mcp.PromptBlock().Text, deferredPromptText(deferred)
	extension.noSkills, extension.noHowTo = c.off.Has(ConstraintSkills), c.off.Has(ConstraintHowTo)
	base := ctx
	ctx, release := StopContext(base, c.stop)
	defer release()
	sources := []Source{}
	answerDrafts := []DraftView{}
	skillLoads := map[string]int{}
	draftIndex := map[uuid.UUID]int{}
	allowedDrafts := map[uuid.UUID]bool{}
	if draftID != nil {
		if err := c.registry.CheckDraftEdit(ctx, caller, now, *draftID); err != nil {
			return Answer{}, askError(ctx, err)
		}
		allowedDrafts[*draftID] = true
	}
	draftCalls, analysisCalls := 0, 0
	turn := slices.Clone(history)
	staffWords := c.staffWords(turn)
	var actionsMu sync.Mutex
	answerActions := []aidirect.ActionView{}
	executedCalls := map[string]bool{}
	var answerChoices []json.RawMessage
	var answerCards []ResultCard
	isDraftCall := func(name string) bool {
		return name == "update_draft_params" || c.registry.DraftTool(name) || c.registry.FillTool(name)
	}
	// 一次提问内的工具循环只在内存里压缩，不写库：工具调用本来就不进会话消息表（Loop.OnCompact 为 nil）。
	var guard *Guard
	if c.guardOn {
		config := c.guard
		extraReads := config.ReadOnly
		config.ReadOnly = func(name string) bool {
			return c.registry.IsReadTool(name) || name == LoadSkillName || name == ReadToolResultName || (extraReads != nil && extraReads(name))
		}
		extraMutates := config.Mutates
		// 浏览工具里除 browse_read 外都会换页面：之后同样的 browse_read 读到的是另一页，不算重复。
		config.Mutates = func(name string) bool {
			return isDraftCall(name) || (strings.HasPrefix(name, BrowsePrefix) && name != BrowsePrefix+"read") || (extraMutates != nil && extraMutates(name))
		}
		config.NoLoopCheck = c.off.Has(ConstraintLoopGuard)
		guard = NewGuard(config)
	}
	system := Message{Role: RoleSystem, Content: systemPrompt(caller, day, extension)}
	// facts 是回答里的数字能引用的事实（numbers.go）：系统提示、历史里的话和之前的回答、本次提问里的全部工具结果。
	facts := NewNumberFacts()
	// external 是本次提问里发给模型的外部文字片段（output_source.go）：回答里不注明来源地复述它们要打回、再不过就去掉。
	var external ExternalText
	facts.AddText(system.Content)
	loop := Loop{
		Model: model, Tools: tools, System: system,
		Meta:           ModelCall{TenantID: caller.TenantID, StoreID: caller.StoreID, RunKind: RunKindChat, CalledAt: now},
		Record:         guard.Recorder(c.record),
		ToolRecord:     c.toolRecord,
		ToolChannel:    ToolChannelChat,
		ConversationID: c.conversationID,
		Compaction:     c.compaction, Archive: c.archive, Request: c.notNotice(c.request), Sleep: c.sleep, Stream: c.stream,
		CompactionRules: c.registry.CompactionRules(),
		ExtraSkills:     extension.ExtraSkills,
		Execute: func(ctx context.Context, call ToolCall) (json.RawMessage, error) {
			if call.Name == AnalyzeDataName {
				if c.extension.Analyzer == nil {
					return nil, ops.ErrUnknownOperation
				}
				return c.extension.Analyzer.Call(ctx, caller, call.Arguments)
			}
			if c.extension.Browser != nil && strings.HasPrefix(call.Name, BrowsePrefix) {
				return c.extension.Browser.Call(ctx, caller, call.Name, call.Arguments)
			}
			ctx = uninterrupted{Context: ctx, base: base}
			if c.extension.handles(call.Name) && call.Name != "update_draft_params" {
				return c.extension.Call(ctx, call.Name, call.Arguments)
			}
			resolver := aioutcome.Resolver{Registry: c.registry, Direct: c.extension.Direct}
			if direct := c.extension.Direct; direct != nil && direct.Handles(call.Name) {
				out, err := resolver.ResolveDirect(ctx, caller, call.Name, json.RawMessage(call.Arguments), staffWords)
				if err != nil {
					return nil, err
				}
				if out.Kind == aioutcome.KindExecuted {
					actionsMu.Lock()
					executedCalls[call.ID] = true
					answerActions = append(answerActions, *out.Action)
					actionsMu.Unlock()
				}
				return out.Result, nil
			}
			fillCtx := ctx
			if c.registry.FillTool(call.Name) && c.extension.Direct != nil {
				fillCtx = aioutcome.WithChatDirect(ctx)
			}
			raw, err := c.registry.CallChatTool(fillCtx, caller, call.Name, []byte(call.Arguments))
			if err != nil {
				return raw, err
			}
			if card := resultCard(call.Name, call.ID, call.Arguments); card != nil {
				actionsMu.Lock()
				repeated := sameCard(answerCards, *card)
				if !repeated {
					answerCards = append(answerCards, *card)
				}
				actionsMu.Unlock()
				if !repeated && c.stream != nil {
					if text, err := json.Marshal(card); err == nil {
						c.stream(StreamEvent{Kind: StreamCard, Text: string(text)})
					}
				}
				return withCardNote(raw), nil
			}
			if !c.registry.FillTool(call.Name) {
				return raw, nil
			}
			out, ok := aioutcome.DecodeFillResult(raw, call.ID)
			if !ok {
				return raw, nil
			}
			if out.Kind == aioutcome.KindDirect {
				res, err := resolver.ResolveTarget(ctx, caller, now, out.Target, staffWords)
				if err != nil {
					return nil, err
				}
				if res.Kind == aioutcome.KindExecuted {
					actionsMu.Lock()
					executedCalls[call.ID] = true
					answerActions = append(answerActions, *res.Action)
					actionsMu.Unlock()
					return res.Result, nil
				}
				return aioutcome.ModelJSON(res)
			}
			if out.Kind == aioutcome.KindChoose && out.Choices != nil && out.Card != nil {
				if cardJSON, err := json.Marshal(out.Choices); err == nil {
					actionsMu.Lock()
					answerChoices = append(answerChoices, cardJSON)
					actionsMu.Unlock()
				}
				if c.stream != nil {
					if viewJSON, err := json.Marshal(out.Card); err == nil {
						c.stream(StreamEvent{Kind: StreamChoices, Text: string(viewJSON)})
					}
				}
			}
			return out.Result, nil
		},
		OnCompacted: guard.Reset,
		ModelDone: func(ctx context.Context, err error) *Stop {
			if err != nil {
				if Stopped(ctx) {
					return &Stop{Err: ErrStopped}
				}
				return &Stop{Err: askError(ctx, err)}
			}
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return &Stop{Err: ErrTimeout}
			}
			return nil
		},
	}
	if guard != nil {
		// 进软收尾后对话没有结束工具：不再发工具，模型只能直接回复；每次软收尾只追加一次提醒。
		loop.ModelTools = func(tools []ops.Tool) []ops.Tool {
			if guard.Reason() != "" {
				return nil
			}
			return tools
		}
	}
	loop.BeforeModel = func(ctx context.Context, _ []Message) ([]Message, error) {
		if Stopped(ctx) {
			return nil, ErrStopped
		}
		if guard != nil {
			guard.Check(ctx)
			if text, ok := guard.Notice(ConversationWrapUpNotice); ok {
				return []Message{{Role: RoleUser, Content: text}}, nil
			}
		}
		// 软收尾时没有工具可用，补充的话留给下一次回答。
		if c.steer == nil || guard.Reason() != "" {
			return nil, nil
		}
		added, err := c.steer(uninterrupted{Context: ctx, base: base})
		if err != nil {
			return nil, err
		}
		for _, id := range added.DraftIDs {
			// 改不了的草稿不放行，模型去改时按规则拒绝。
			if c.registry.CheckDraftEdit(ctx, caller, now, id) == nil {
				allowedDrafts[id] = true
			}
		}
		// 连同先前的话一起重算：前后任何一句带了附件，这一轮往后都要起草。
		turn = append(turn, added.Messages...)
		staffWords = c.staffWords(turn)
		facts.AddHistory(added.Messages, false, nil)
		return added.Messages, nil
	}
	loop.MCP, loop.Deferred = mcp, deferred
	replayed := map[string]bool{}
	loop.ToolSkipRecord = func(call ToolCall) bool { return replayed[call.ID] }
	loop.ToolOutcome = func(call ToolCall, result ToolResult) string {
		if result.Failed() {
			return ToolOutcomeError
		}
		actionsMu.Lock()
		executed := executedCalls[call.ID]
		actionsMu.Unlock()
		direct := executed || call.Name == "memory_write" || call.Name == "memory_delete" || call.Name == planUpdateToolName || call.Name == CompactToolName
		return ClassifyToolCall(ToolCallInput{Tool: call.Name, Raw: result.Raw, Err: result.Err, Blocked: result.Blocked, Direct: direct, Draft: isDraftCall(call.Name)})
	}
	loop.BeforeTool = func(ctx context.Context, call ToolCall) (string, bool) {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return "已中止：" + ErrTimeout.Error(), true
		}
		if Stopped(ctx) {
			return "已中止：" + ErrStopped.Error(), true
		}
		if guard.Reason() != "" {
			// 已经在收尾：模型没有工具可用，仍然调了的一律不执行。
			return WrapUpToolBlocked, false
		}
		if text, replay := guard.BeforeCall(call); replay {
			replayed[call.ID] = true
			return text, false
		}
		// 没取定义就调的按需起草工具会在 Loop 里被规则错误拒绝、不执行，不占起草次数。
		draftCall := isDraftCall(call.Name) && (!loop.isDeferred(call.Name) || loop.hasTool(call.Name))
		if draftCall {
			draftCalls++
		}
		if call.Name == AnalyzeDataName {
			analysisCalls++
			if analysisCalls > MaxAnalysisCallsPerAsk {
				return AnalysisLimitError().Error(), false
			}
		}
		switch {
		case draftCall && draftCalls > MaxDraftCallsPerAsk:
			return DraftLimitError().Error(), false
		case call.Name == "update_draft_params":
			if id, ok := draftIDFromArguments(call.Arguments); !ok || !allowedDrafts[id] {
				return ops.Rule("只能修改本次对话起草的草稿").Error(), false
			}
		}
		return "", false
	}
	loop.AfterTool = func(ctx context.Context, call ToolCall, result *ToolResult) {
		ctx = uninterrupted{Context: ctx, base: base}
		defer guard.AfterCall(call, result)
		if replayed[call.ID] {
			// 重复的只读调用没有重新执行，来源里已经有第一次的记录。
			return
		}
		source := Source{Tool: call.Name, Arguments: objectArguments(call.Arguments)}
		switch {
		case result.Blocked:
			source.Error = result.Text
		case errors.Is(result.Err, ops.ErrUnknownOperation):
			source.Error = "工具不存在或不可用：" + call.Name
		case result.Err != nil:
			source.Error = ToolErrorText(result.Err)
		default:
			source.OK = true
		}
		if source.Error != "" {
			result.Text = source.Error
		}
		if source.OK && call.Name == LoadSkillName {
			if name := SkillArgument(call.Arguments); name != "" {
				skillLoads[name]++
			}
		}
		// 回答里的数字能引用这条结果（用循环截短、存档之前的全文）；计划清单的结果是模型自己写的，不算事实。
		if !result.Blocked && call.Name != planUpdateToolName {
			facts.AddTool(result.Text)
			// 草稿的参数和预览里是员工和模型自己写的话，不算别人的外部文字。
			if !isDraftCall(call.Name) && !draftReadTools[call.Name] {
				external.Add(result.Text)
			}
		}
		actionsMu.Lock()
		executed := executedCalls[call.ID]
		actionsMu.Unlock()
		if source.OK && isDraftCall(call.Name) && !executed {
			if view, ok := c.draftView(ctx, caller, now, result.Raw); ok {
				allowedDrafts[view.ID] = true
				if i, exists := draftIndex[view.ID]; exists {
					answerDrafts[i] = view
				} else {
					draftIndex[view.ID] = len(answerDrafts)
					answerDrafts = append(answerDrafts, view)
				}
			}
		}
		// read_tool_result、compact、load_skill 和 tool_search 是循环自己的工具，员工页面上不该看到。
		if call.Name == ReadToolResultName || call.Name == CompactToolName || call.Name == LoadSkillName || call.Name == ToolSearchName {
			return
		}
		// sources 记的是未截断的文字；进模型上下文的结果由循环限长（超长的存档）。
		sources = append(sources, source)
	}
	loop.AfterRound = func(ctx context.Context, _ []ToolCall) *Stop {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return &Stop{Err: ErrTimeout}
		}
		if Stopped(ctx) {
			return &Stop{Err: ErrStopped}
		}
		return nil
	}
	messages := make([]Message, len(history))
	copy(messages, history)
	messages = c.insertRecalled(messages)
	facts.AddHistory(messages, true, nil)
	// 回答里有核对不过的数字，或原样复述了没注明来源的外部文字，就打回让模型改：数字最多 MaxNumberBounces 次，来源最多 MaxSourceBounces 次；
	// 进了软收尾没有工具可用，不打回，由下面标注或去掉。打回提示是 user 消息，进 history，和数字打回一样随运行记录留下。
	bounces, sourceBounces := 0, 0
	loop.BeforeStop = func(_ context.Context, history []Message) ([]Message, error) {
		if guard.Reason() != "" || len(history) == 0 {
			return nil, nil
		}
		reply := history[len(history)-1].Content
		var notices []Message
		// 看着图回答时不为数字打回：图里读出来的数字本来就核对不了，留到最后标注。
		if !c.off.Has(ConstraintNumberBounce) && bounces < MaxNumberBounces && !hasImages(history) {
			// 压缩出来的摘要也是事实；压缩前的工具结果已在 facts 里。
			for _, message := range history {
				if isSummaryMessage(message) {
					facts.AddText(message.Content)
				}
			}
			if problems := facts.Check(reply); len(problems.Numbers()) > 0 {
				bounces++
				notices = append(notices, Message{Role: RoleUser, Content: problems.BounceNotice()})
			}
		}
		if sourceBounces < MaxSourceBounces {
			if fragments, _ := external.Unattributed(reply, humanTexts(history)...); len(fragments) > 0 {
				sourceBounces++
				slog.Info("ai output check: unattributed external text, bouncing the answer", "fragments", len(fragments))
				notices = append(notices, Message{Role: RoleUser, Content: SourceBounceNotice(fragments)})
			}
		}
		if len(notices) > 0 {
			// 被打回的这一轮回答已经流式发出去了：让页面丢掉。
			loop.streamReset()
		}
		return notices, nil
	}
	messages, err := loop.Run(ctx, messages)
	if c.trace != nil {
		c.trace(context.WithoutCancel(ctx), messages, err)
	}
	if err != nil && Stopped(ctx) {
		return Answer{Sources: sources, Drafts: answerDrafts, Actions: answerActions, Cards: answerCards, Skills: skillLoads}, ErrStopped
	}
	if err != nil {
		return Answer{}, err
	}
	reply := messages[len(messages)-1].Content
	// 重答后仍原样复述没注明来源的外部文字（或在软收尾里没机会重答）：把那段去掉、换成一句说明，不再调模型。
	if fragments, spans := external.Unattributed(reply, humanTexts(messages)...); len(spans) > 0 {
		slog.Warn("ai output check: unattributed external text stripped from the answer", "fragments", len(fragments))
		reply = StripSpans(reply, spans)
	}
	// 打回用完或在软收尾里：核对不过的数字不静默放行，在回答末尾标注。
	if unchecked := facts.Check(reply).Numbers(); len(unchecked) > 0 {
		if hasImages(messages) {
			reply = AppendImageNumbers(reply, unchecked)
		} else {
			reply = AppendUnverified(reply, unchecked)
		}
	}
	if guard.Reason() != "" && !strings.HasPrefix(strings.TrimSpace(reply), ConversationIncompletePrefix) {
		// 进了软收尾：开头标明没查完不能只靠提示，模型没照做就由这里补上。
		reply = ConversationIncompletePrefix + reply
	}
	stats := loop.Stats()
	return Answer{
		Reply: reply, Sources: sources, Drafts: answerDrafts, Actions: answerActions, Choices: answerChoices, Cards: answerCards, Skills: skillLoads,
		PeakContextRatio: stats.PeakContextRatio,
		ToolSteps:        stats.ToolSteps,
		LoopDetected:     guard.LoopDetected(),
		Compactions:      stats.Compactions,
	}, nil
}

// staffWords 是员工本轮自己说的话：最后一条回答之后的员工请求（不含运行追加的提醒和系统转来的说明），每句一条。
// 直接执行的分类器只认这些话作为授权；更早的轮次、记忆和工具结果里的话都不算。
// 这一轮带了附件就一句都不算：要改什么写在图片或文件里，照它办的事都要起草、由人核对。
func (c *Chat) staffWords(history []Message) []string {
	request := c.notNotice(c.request)
	var words []string
	for i := len(history) - 1; i >= 0; i-- {
		m := history[i]
		if m.Role == RoleAssistant {
			break
		}
		if IsAttachment(m) {
			return nil
		}
		if m.Role == RoleUser && request(m) && (c.authorized == nil || c.authorized(m)) && !isSummaryMessage(m) && strings.TrimSpace(m.Content) != "" {
			words = append([]string{m.Content}, words...)
		}
	}
	return words
}

// withNote 给起草的工具结果（一个 JSON 对象）加一个 note 字段，告诉模型为什么没有直接办；note 为空或结果不是对象时原样返回。
func withNote(raw json.RawMessage, note string) json.RawMessage {
	if note == "" {
		return raw
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return raw
	}
	fields["note"], _ = json.Marshal(note)
	out, err := json.Marshal(fields)
	if err != nil {
		return raw
	}
	return out
}

// withCardNote 在留了结果卡片的只读结果上加 card_note，告诉模型员工已经看到卡片。
// 不用 note：顾客档案等结果自带 note 字段（员工写的备注），盖掉就丢了数据；结果里已有 card_note 或不是对象时原样返回。
func withCardNote(raw json.RawMessage) json.RawMessage {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return raw
	}
	if _, taken := fields[ResultCardNoteField]; taken {
		return raw
	}
	fields[ResultCardNoteField], _ = json.Marshal(ResultCardNote)
	out, err := json.Marshal(fields)
	if err != nil {
		return raw
	}
	return out
}

// notNotice 在调用方给的「当前请求」判断上再排除运行自己追加的提醒（NoticePrefix 开头的 user 消息，包括数字打回）和已选槽位上下文，它们不是请求；没给判断时也一样。
func (c *Chat) notNotice(request func(Message) bool) func(Message) bool {
	return func(m Message) bool {
		if strings.HasPrefix(m.Content, NoticePrefix) || strings.HasPrefix(m.Content, "【已选槽位】") {
			return false
		}
		return request == nil || request(m)
	}
}

// insertRecalled 把召回的记忆作为用户消息插在最新的员工请求之前；找不到请求时插在最后一条用户消息之前。
func (c *Chat) insertRecalled(messages []Message) []Message {
	text := strings.TrimSpace(c.extension.Recalled)
	if text == "" {
		return messages
	}
	at := -1
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role != RoleUser {
			continue
		}
		if c.request == nil || c.request(messages[i]) {
			at = i
			break
		}
		if at < 0 {
			at = i
		}
	}
	if at < 0 {
		return messages
	}
	out := make([]Message, 0, len(messages)+1)
	out = append(out, messages[:at]...)
	out = append(out, Message{Role: RoleUser, Content: text})
	return append(out, messages[at:]...)
}

func draftIDFromArguments(raw string) (uuid.UUID, bool) {
	var in struct {
		ID uuid.UUID `json:"id"`
	}
	if json.Unmarshal([]byte(raw), &in) != nil || in.ID == uuid.Nil {
		return uuid.Nil, false
	}
	return in.ID, true
}

// draftView 算对话里给人看的草稿卡。卡片只给人看、不发给模型，所以按人的通道算：
// result.Raw 是 AI 通道执行的结果，里面的手机号已经打码，只用它认出是哪张草稿，参数和预览都重读、重算。
func (c *Chat) draftView(ctx context.Context, caller ops.Caller, now time.Time, raw json.RawMessage) (DraftView, bool) {
	d, ok := aioutcome.ExtractDraft(raw)
	if !ok {
		return DraftView{}, false
	}
	human := caller
	human.Channel = ops.ChannelHTTP
	view := DraftView{Draft: d}
	// 没有预览权限就不用读草稿了。
	if err := c.registry.CheckPreviewPermission(human, d.Operation); err != nil {
		view.PreviewError = err.Error()
		return view, true
	}
	found := false
	err := c.registry.RunCommitted(ctx, human, now, func(ctx context.Context, env ops.Env) error {
		views, err := drafts.ViewsByIDs(ctx, c.registry, env, []uuid.UUID{d.ID})
		if err != nil {
			return err
		}
		view, found = views[d.ID]
		return nil
	})
	if err == nil && found {
		return view, true
	}
	if err != nil {
		slog.Error("draft view re-read failed", "err", err, "draft_id", d.ID)
	}
	// 读不到（不该发生）就用这次运行的结果现算预览。
	view = DraftView{Draft: d}
	preview, err := drafts.PreviewDraft(ctx, c.registry, ops.Env{Now: now, Caller: human}, d.Operation, d.Params)
	if err != nil {
		if ops.StatusOf(err) >= 500 {
			slog.Error("draft preview failed", "err", err, "draft_id", d.ID, "operation", d.Operation)
			view.PreviewError = "预览生成失败"
		} else {
			view.PreviewError = err.Error()
		}
	} else {
		view.Preview = preview
	}
	return view, true
}

func askError(ctx context.Context, err error) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return ErrTimeout
	}
	return err
}

func objectArguments(raw string) map[string]any {
	out := map[string]any{}
	_ = json.Unmarshal([]byte(raw), &out)
	if out == nil {
		out = map[string]any{}
	}
	return out
}

// AnalysisLimitError 是数据分析次数超过 MaxAnalysisCallsPerAsk 时返回给模型的工具错误。
func AnalysisLimitError() error {
	return ops.Rule(fmt.Sprintf("一次对话最多运行 %d 次数据分析，请用已有的结果回答", MaxAnalysisCallsPerAsk))
}

// DraftLimitError 是起草次数超过 MaxDraftCallsPerAsk 时返回给模型的工具错误；员工对话和员工收件箱运行共用。
func DraftLimitError() error {
	return ops.Rule(fmt.Sprintf("一次对话最多起草 %d 张草稿", MaxDraftCallsPerAsk))
}
