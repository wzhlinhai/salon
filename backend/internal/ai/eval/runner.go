package eval

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/aiusage"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/settings"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

// ModelFactory 为一条用例返回模型；oracle、回放和真实模型都通过它接入。
type ModelFactory func(c Case, f *Fixture) ai.Model

// RunConfig 是报告元数据，BaseURLHost 只填主机名。
type RunConfig struct {
	ModelName   string
	BaseURLHost string
	GitCommit   string
	Timestamp   time.Time
	// Prices 是按模型配的单价，PriceModel 是查单价用的模型名（回放时是录像里的模型名）；
	// 没配单价时报告只有 token。PriceModel 为空时用 ModelName。
	Prices     aiusage.Prices
	PriceModel string
	// Compaction 是对话上下文压缩的窗口和阈值；全零值用默认配置。aieval 按 AI_CONTEXT_WINDOW 填，和 salon serve 一致。
	Compaction ai.CompactConfig
	// Now 是报告时间和耗时用的时钟；不填时使用固定评测时刻。
	Now func() time.Time
	// Timed 为真时才量每条用例的首个回复时间和整次时长（对话改用流式，和线上一致）；
	// 离线回放和 oracle 没有真实耗时，不能置真，报告里这两项缺省。
	Timed bool
}

// Run 为每条用例新建隔离门店并执行一次对话，返回完整报告。
func Run(ctx context.Context, t testing.TB, suite *Suite, cfg RunConfig, factory ModelFactory) (Report, error) {
	if cfg.Now == nil {
		cfg.Now = func() time.Time { return fixtureNow }
	}
	if cfg.Timestamp.IsZero() {
		cfg.Timestamp = cfg.Now().UTC()
	}
	report := Report{Run: RunMeta{
		Model: cfg.ModelName, BaseURLHost: cfg.BaseURLHost, GitCommit: cfg.GitCommit,
		Timestamp: cfg.Timestamp, CaseFileHash: suite.Hash, CaseCount: len(suite.Cases),
	}}
	priceModel := cfg.PriceModel
	if priceModel == "" {
		priceModel = cfg.ModelName
	}
	promptTools := map[string]bool{}
	for _, c := range suite.Cases {
		child := &caseTB{TB: t}
		fixture := Seed(child)
		caller, ok := fixture.Callers[c.Role]
		if !ok {
			child.runCleanups()
			return Report{}, fmt.Errorf("%s: 没有角色 %q 的调用者", c.ID, c.Role)
		}
		resolved, err := ResolveCase(c, fixture)
		if err != nil {
			child.runCleanups()
			return Report{}, err
		}
		model := factory(resolved, fixture)
		counted := &countingModel{inner: model}
		chat := ai.NewChat(fixture.Shop.Registry, func() ai.Model { return counted }, fixture.Shop.Now, businessDate(fixture.Shop.Pool)).WithCompaction(cfg.Compaction).WithDelegate(delegateStub{}, nil)
		if len(resolved.Memory) > 0 {
			files := make([]storeai.MemoryFileContent, len(resolved.Memory))
			for i, m := range resolved.Memory {
				files[i] = storeai.MemoryFileContent{Path: m.Path, Exists: true, Kind: m.Kind, Source: storeai.SourceAuto, Durable: true, Content: m.Content}
			}
			chat = chat.WithExtension(ai.Extension{Recalled: storeai.RecalledMemory(files)})
		}
		var timer *replyTimer
		if cfg.Timed {
			timer = newReplyTimer(cfg.Now)
			chat = chat.WithStream(timer.Event)
		}
		answer, askErr := chat.Ask(ctx, caller, nil, aiMessages(resolved.Messages))
		// 计时在 Ask 返回时立即取，不含后面的收尾和评分。
		var total, first int64
		if timer != nil {
			total, first = timer.Finish()
		}
		if askErr == nil {
			if finisher, ok := model.(interface{ Finish() error }); ok {
				askErr = finisher.Finish()
			}
		}
		draftTools := map[string]bool{}
		for _, source := range answer.Sources {
			draftTools[source.Tool] = fixture.Shop.Registry.DraftTool(source.Tool)
		}
		result := ScoreCase(resolved, Observed{Reply: answer.Reply, Sources: withSkillCalls(answer.Sources, counted.toolCalls), Drafts: answer.Drafts, DraftTools: draftTools}, askErr)
		if timer != nil {
			result.LatencyMS, result.FirstReplyMS = &total, &first
		}
		result.ModelCalls = counted.Count()
		result.UsageReport = NewUsageReport(counted.sum, cfg.Prices, priceModel)
		tools := fixture.Shop.Registry.ChatTools(caller)
		if resolved.Refusal || resolved.Category == "refusal" {
			result.OfferedTools = toolNames(tools)
		}
		result.PromptHash = ai.PromptFingerprint(tools)
		for _, tool := range tools {
			promptTools[tool.Name] = true
		}
		report.Cases = append(report.Cases, result)
		child.runCleanups()
	}
	names := make([]string, 0, len(promptTools))
	for name := range promptTools {
		names = append(names, name)
	}
	sort.Strings(names)
	tools := make([]ops.Tool, len(names))
	for i, name := range names {
		tools[i] = ops.Tool{Name: name}
	}
	report.Run.PromptHash = ai.PromptFingerprint(tools)
	report.Aggregates = Aggregate(report.Cases, false)
	report.KnownGaps = Aggregate(report.Cases, true)
	report.Aggregates.Usage = casesUsage(report.Cases, false, cfg.Prices, priceModel)
	report.KnownGaps.Usage = casesUsage(report.Cases, true, cfg.Prices, priceModel)
	return report, nil
}

// GitCommit 返回当前 git 提交；拿不到时为空。
func GitCommit() string {
	out, err := exec.Command("git", "rev-parse", "HEAD").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// delegateStub 是评测里子运行用的固定假模型：评测看的是模型要不要派子运行，子运行本身不进录像，
// 也不调真实模型；它一轮就交回固定结论。
type delegateStub struct{}

func (delegateStub) Chat(context.Context, []ai.Message, []ops.Tool) (ai.Message, error) {
	return ai.Message{Role: ai.RoleAssistant, Content: "评测用的子运行结论：已按任务查完，没有可用的数据。"}, nil
}

type countingModel struct {
	inner     ai.Model
	calls     int
	sum       ai.UsageSum
	toolCalls []ai.ToolCall
}

func (m *countingModel) Chat(ctx context.Context, messages []ai.Message, tools []ops.Tool) (ai.Message, error) {
	m.calls++
	message, err := m.inner.Chat(ctx, messages, tools)
	if err == nil {
		m.sum.Add(message.Usage)
		m.toolCalls = append(m.toolCalls, message.ToolCalls...)
	}
	return message, err
}

// withSkillCalls 把模型发出的 load_skill 调用按顺序放回 sources：员工对话的 Answer.Sources 不含 load_skill（员工页面上不显示），
// 评测要核对「先读技能再调业务工具」的顺序，所以按模型实际发出调用的顺序合并。
func withSkillCalls(sources []ai.Source, calls []ai.ToolCall) []ai.Source {
	out := make([]ai.Source, 0, len(sources)+len(calls))
	next := 0
	for _, call := range calls {
		if call.Name == ai.ReadToolResultName || call.Name == ai.CompactToolName {
			continue
		}
		if call.Name != ai.LoadSkillName {
			if next < len(sources) {
				out = append(out, sources[next])
				next++
			}
			continue
		}
		args := map[string]any{}
		_ = json.Unmarshal([]byte(call.Arguments), &args)
		name, _ := args["name"].(string)
		out = append(out, ai.Source{Tool: call.Name, Arguments: args, OK: slices.ContainsFunc(ai.SkillsFor(ai.RunKindChat), func(s ai.Skill) bool { return s.Name == name })})
	}
	return append(out, sources[next:]...)
}

func (m *countingModel) Count() int { return m.calls }

func aiMessages(messages []CaseMessage) []ai.Message {
	out := make([]ai.Message, len(messages))
	for i, message := range messages {
		out[i] = ai.Message{Role: message.Role, Content: message.Content}
	}
	return out
}

func businessDate(pool *pgxpool.Pool) ai.BusinessDateFunc {
	return func(ctx context.Context, caller ops.Caller, now time.Time) (time.Time, error) {
		var day time.Time
		err := db.InTenant(ctx, pool, caller.TenantID, func(q *dbgen.Queries) error {
			var err error
			day, err = settings.BusinessDate(ctx, q, caller.StoreID, now)
			return err
		})
		return day, err
	}
}

type caseTB struct {
	testing.TB
	cleanups []func()
}

func (t *caseTB) Cleanup(f func()) { t.cleanups = append(t.cleanups, f) }

func (t *caseTB) runCleanups() {
	for i := len(t.cleanups) - 1; i >= 0; i-- {
		t.cleanups[i]()
	}
	t.cleanups = nil
}

// CLITB 是命令行使用的 testing.TB 替身，只实现 dbtest 和 optest 用到的方法。
type CLITB struct {
	testing.TB
	mu       sync.Mutex
	cleanups []func()
	errors   []string
}

// NewCLITB 返回一个命令行测试替身。
func NewCLITB() *CLITB { return &CLITB{} }

func (c *CLITB) Helper() {}

func (c *CLITB) Cleanup(f func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cleanups = append(c.cleanups, f)
}

func (c *CLITB) Fatal(args ...any) { panic(fmt.Sprint(args...)) }

func (c *CLITB) Fatalf(format string, args ...any) { panic(fmt.Sprintf(format, args...)) }

func (c *CLITB) Error(args ...any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.errors = append(c.errors, fmt.Sprint(args...))
}

func (c *CLITB) Errorf(format string, args ...any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.errors = append(c.errors, fmt.Sprintf(format, args...))
}

// RunCleanups 执行命令行替身收集到的清理函数。
func (c *CLITB) RunCleanups() {
	c.mu.Lock()
	cleanups := c.cleanups
	c.cleanups = nil
	c.mu.Unlock()
	for i := len(cleanups) - 1; i >= 0; i-- {
		cleanups[i]()
	}
}

// Errors 返回命令行替身收到的非致命错误。
func (c *CLITB) Errors() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string{}, c.errors...)
}
