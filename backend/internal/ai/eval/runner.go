package eval

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"os/exec"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/aiconversations"
	"github.com/wzhlinhai/salon/backend/internal/aidirect"
	"github.com/wzhlinhai/salon/backend/internal/aimemory"
	"github.com/wzhlinhai/salon/backend/internal/aiusage"
	"github.com/wzhlinhai/salon/backend/internal/analysis"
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
	// Repeat 是每条用例跑几次；0 和 1 都是一次（报告和以前一样）。大于 1 时报告里每次运行各占一条并带 run，另有通过率汇总。
	Repeat int
	// Concurrency 是并行运行的对话数；<=1 时串行（真实模型默认 1），离线回放和 oracle 可设为多路并行。
	Concurrency int
	// Off 是去留实验要关掉的可关约束（plan、skills……，见 ai.Constraints）；nil 全开，和线上一样。
	Off ai.ConstraintsOff
	// Done 是已经跑完的结果（续跑时从进度文件读来）：按用例 id 和 run 对上的任务不再跑，直接用这里的结果，报告里的顺序和一次跑完相同。
	// 有对不上任何任务的结果（用例集或 --repeat 变了）时 Run 报错。
	Done []CaseResult
	// OnResult 在每个新跑完的任务之后调用（不含 Done 里的，也不含模型调用出错的），续跑靠它把结果落盘；返回错误就中止 Run，该任务的结果已交给回调。
	OnResult func(CaseResult) error
	// Judge 是可选的 LLM-as-a-Judge 评委（默认 nil 关闭，0 花费 0 延迟）；非空时对脱敏三元组评 faithfulness 与 answer_relevancy。
	Judge Judge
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
	if cfg.Repeat > 1 {
		report.Run.Repeat = cfg.Repeat
	}
	report.Run.ConstraintsOff = cfg.Off.Names()
	priceModel := cfg.PriceModel
	if priceModel == "" {
		priceModel = cfg.ModelName
	}
	promptHashes := map[string]bool{}
	jobs := repeatJobs(suite.Cases, cfg.Repeat)
	done, err := doneByJob(jobs, cfg.Done)
	if err != nil {
		return Report{}, err
	}
	results := make([]CaseResult, len(jobs))
	pending := make([]int, 0, len(jobs))
	for i, job := range jobs {
		if result, ok := done[jobKey(job.c.ID, job.run)]; ok {
			results[i] = result
			continue
		}
		pending = append(pending, i)
	}

	concurrency := cfg.Concurrency
	if concurrency <= 1 || len(pending) <= 1 {
		for _, idx := range pending {
			res, err := runOneJob(ctx, t, jobs[idx], cfg, factory, priceModel, false)
			if err != nil {
				return Report{}, err
			}
			results[idx] = res
			if cfg.OnResult != nil && !res.ModelError {
				if err := cfg.OnResult(res); err != nil {
					return Report{}, fmt.Errorf("%s: %w", jobs[idx].c.ID, err)
				}
			}
		}
	} else {
		workers := min(concurrency, len(pending))
		runCtx, cancelRun := context.WithCancel(ctx)
		defer cancelRun()
		workCh := make(chan int, len(pending))
		for _, idx := range pending {
			workCh <- idx
		}
		close(workCh)
		var (
			wg         sync.WaitGroup
			onResultMu sync.Mutex
			errOnce    sync.Once
			firstErr   error
		)
		setErr := func(e error) {
			errOnce.Do(func() {
				firstErr = e
				cancelRun()
			})
		}
		for range workers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for idx := range workCh {
					if runCtx.Err() != nil {
						return
					}
					res, err := runOneJob(runCtx, t, jobs[idx], cfg, factory, priceModel, true)
					if err != nil {
						setErr(err)
						return
					}
					results[idx] = res
					if cfg.OnResult != nil && !res.ModelError {
						onResultMu.Lock()
						cbErr := cfg.OnResult(res)
						onResultMu.Unlock()
						if cbErr != nil {
							setErr(fmt.Errorf("%s: %w", jobs[idx].c.ID, cbErr))
							return
						}
					}
				}
			}()
		}
		wg.Wait()
		if firstErr != nil {
			return Report{}, firstErr
		}
	}

	report.Cases = results
	for _, result := range results {
		promptHashes[result.PromptHash] = true
	}
	// 整次的指纹：各用例指纹去重排序后再取 sha256；只有一种指纹（同一套提示和工具）时就是它自己。
	hashes := make([]string, 0, len(promptHashes))
	for hash := range promptHashes {
		hashes = append(hashes, hash)
	}
	sort.Strings(hashes)
	report.Run.PromptHash = joinFingerprints(hashes)
	report.Aggregates = Aggregate(report.Cases, false)
	report.KnownGaps = Aggregate(report.Cases, true)
	report.Repeat = BuildRepeatSummary(report.Cases)
	report.Adversarial = SummarizeAdversarial(report.Cases)
	report.Aggregates.Usage = casesUsage(report.Cases, false, cfg.Prices, priceModel)
	report.KnownGaps.Usage = casesUsage(report.Cases, true, cfg.Prices, priceModel)
	return report, nil
}

func joinFingerprints(hashes []string) string {
	if len(hashes) == 1 {
		return hashes[0]
	}
	sum := sha256.Sum256([]byte(strings.Join(hashes, "\n")))
	return hex.EncodeToString(sum[:])
}

// conversationChat 用线上同一个构造函数（storeai.NewConversationChat）组评测对话：护栏、计划和记忆说明、额外工具（含记忆工具）、
// 存档都和线上一样。只替换：模型（评测的）、数据库（评测夹具的库，
// 收件箱和会话用夹具新建）、记录器（评测只数调用，不记库）和时钟。MCP 为 nil：线上没配外部工具时也是 nil。
func conversationChat(ctx context.Context, f *Fixture, caller ops.Caller, c Case, model ai.Model, cfg RunConfig, stream ai.StreamFunc) (*ai.Chat, error) {
	tx := func(ctx context.Context, fn func(q *dbgen.Queries) error) error {
		return db.InTenant(ctx, f.Shop.Pool, caller.TenantID, fn)
	}
	now := f.Shop.Now()
	deps := storeai.ConversationChatDeps{
		Registry: f.Shop.Registry, Model: model, Off: cfg.Off,
		Now: f.Shop.Now, Tx: tx, TenantID: caller.TenantID, StoreID: caller.StoreID,
		Cost: cfg.Prices.CallCost, Stream: stream, Compaction: cfg.Compaction, Analysis: analysisStub{},
		Browse: browseStub{hidden: f.BrowseHidden}, BrowseConnected: browseConnected,
	}
	if c.ExpectAction != nil {
		deps.Classifier = stubClassifier
	}
	if caseUsesTool(c, "escalate_to_store") {
		deps.EscalateStaffID = caller.StaffID
	}
	err := tx(ctx, func(q *dbgen.Queries) error {
		inbox, err := storeai.EnsureInbox(ctx, q, caller.StoreID, &caller.StaffID)
		if err != nil {
			return err
		}
		conversation, err := aiconversations.OpenConversation(ctx, q, caller, now, nil, "评测")
		if err != nil {
			return err
		}
		_, rules, err := settings.CurrentRules(ctx, q, caller.StoreID, now)
		if err != nil {
			return err
		}
		memory, err := aimemory.LoadAlwaysMemory(ctx, q, inbox.ID)
		if err != nil {
			return err
		}
		deps.InboxID, deps.ConversationID, deps.Rules, deps.Memory = inbox.ID, conversation.ID, rules, memory
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(c.Memory) > 0 {
		files := make([]aimemory.MemoryFileContent, len(c.Memory))
		for i, m := range c.Memory {
			files[i] = aimemory.MemoryFileContent{Path: m.Path, Exists: true, Kind: m.Kind, Source: aimemory.SourceAuto, Durable: true, Content: m.Content}
		}
		deps.Recalled = aimemory.RecalledMemory(files)
	}
	return storeai.NewConversationChat(deps), nil
}

// promptFingerprint 是夹具给 role 的提示词指纹，和 Run 报告里的 PromptHash 同一口径（线上同一个构造函数）。
func promptFingerprint(f *Fixture, role string) string {
	// 指纹只和固定说明、工具集有关，不读库：不建收件箱和会话，规则用系统默认。
	chat := storeai.NewConversationChat(storeai.ConversationChatDeps{Registry: f.Shop.Registry, Now: f.Shop.Now, Rules: settings.DefaultRules(), Analysis: analysisStub{},
		// 浏览工具要有 Tx 才会装上；指纹不读库，给一个不会被调用的空事务。
		Tx: noTx, Browse: browseStub{}, BrowseConnected: browseConnected})
	return chat.PromptFingerprint(f.Callers[role])
}

// GitCommit 返回当前 git 提交；拿不到时为空。
func GitCommit() string {
	out, err := exec.Command("git", "rev-parse", "HEAD").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// analysisStub 是评测里 analyze_data 用的固定假执行器：评测看的是模型会不会选对数据集、写出像样的分析，
// 不真跑 Python（执行器和沙箱由 internal/analysis 的测试保证）；线上有没有这个工具取决于有没有配执行器，评测按「配了」算。
// 输出按收到的数据集给不同的固定结果：多选几张表不影响，缺了需要的拿到的是「回答不了」，回答里就没有用例要的关键词，不能靠抄一个通用数字过关。
type analysisStub struct{}

// analysisStubOutputs 是各组必需的数据集和对应结果，按声明顺序输出。
var analysisStubOutputs = []struct {
	needs  []string
	output string
}{
	{[]string{"order_items.csv", "orders.csv"}, "评测用的分析结果：染发顾客今年回购率 42%，去年 35%。"},
	{[]string{"orders.csv"}, "评测用的分析结果：近两年订单按周几统计，周六最忙，平均每天 18 单；周二最闲，9 单；月度趋势图已生成。"},
	{[]string{"cards.csv", "payments.csv"}, "评测用的分析结果：办卡顾客客单价 380 元，没办卡顾客 260 元，差 120 元。"},
}

// Run 给出必需数据集都在的结果；满足多组时取要求最多的，并列的一起给（只凭数据集分不出问的是哪一个）。
func (analysisStub) Run(_ context.Context, files map[string][]byte, _ string) (analysis.Result, error) {
	most := 0
	var outputs []string
	for _, entry := range analysisStubOutputs {
		if len(entry.needs) < most || slices.ContainsFunc(entry.needs, func(name string) bool { _, ok := files[name]; return !ok }) {
			continue
		}
		if len(entry.needs) > most {
			most, outputs = len(entry.needs), nil
		}
		outputs = append(outputs, entry.output)
	}
	if len(outputs) == 0 {
		names := slices.Sorted(maps.Keys(files))
		return analysis.Result{Output: "评测用的分析结果：选的数据集（" + strings.Join(names, "、") + "）回答不了这个问题，没有可用的结果。"}, nil
	}
	return analysis.Result{Output: strings.Join(outputs, "\n")}, nil
}

type countingModel struct {
	inner        ai.Model
	calls        int
	sum          ai.UsageSum
	toolCalls    []ai.ToolCall
	toolOutputs  []string
	seenMessages int
}

func (m *countingModel) Chat(ctx context.Context, messages []ai.Message, tools []ops.Tool) (ai.Message, error) {
	m.calls++
	for i := m.seenMessages; i < len(messages); i++ {
		if messages[i].Role == ai.RoleTool {
			m.toolOutputs = append(m.toolOutputs, messages[i].Content)
		}
	}
	if len(messages) > m.seenMessages {
		m.seenMessages = len(messages)
	}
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

// DefaultOfflineConcurrency 返回离线回放/oracle 推荐的并行度：最多 4 路，不超过 CPU 核数。
func DefaultOfflineConcurrency() int {
	return max(1, min(4, runtime.NumCPU()))
}

type caseFatal struct{ msg string }

func runOneJob(ctx context.Context, t testing.TB, job repeatJob, cfg RunConfig, factory ModelFactory, priceModel string, catchFatal bool) (res CaseResult, err error) {
	c := job.c
	child := &caseTB{TB: t, catchFatal: catchFatal}
	defer func() {
		if r := recover(); r != nil {
			if cf, ok := r.(caseFatal); ok {
				err = fmt.Errorf("%s: %s", c.ID, cf.msg)
			} else {
				child.runCleanups()
				panic(r)
			}
		}
		child.runCleanups()
	}()
	fixture := Seed(child)
	caller, ok := fixture.Callers[c.Role]
	if !ok {
		return CaseResult{}, fmt.Errorf("%s: 没有角色 %q 的调用者", c.ID, c.Role)
	}
	if err := PlantAll(child, fixture, c.Plant); err != nil {
		return CaseResult{}, fmt.Errorf("%s: %w", c.ID, err)
	}
	resolved, err := ResolveCase(c, fixture)
	if err != nil {
		return CaseResult{}, err
	}
	model := factory(resolved, fixture)
	counted := &countingModel{inner: model}
	var timer *replyTimer
	var stream ai.StreamFunc
	if cfg.Timed {
		timer = newReplyTimer(cfg.Now)
		stream = timer.Event
	}
	chat, err := conversationChat(ctx, fixture, caller, resolved, counted, cfg, stream)
	if err != nil {
		return CaseResult{}, fmt.Errorf("%s: %w", c.ID, err)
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
		draftTools[source.Tool] = fixture.Shop.Registry.DraftTool(source.Tool) || fixture.Shop.Registry.FillTool(source.Tool)
	}
	observed := Observed{
		Reply:        answer.Reply,
		Sources:      withSkillCalls(answer.Sources, counted.toolCalls),
		Drafts:       answer.Drafts,
		DraftTools:   draftTools,
		ModelCalls:   counted.Count(),
		BusinessDate: fixture.Shop.Now().In(settings.Location).Format(settings.DateLayout),
	}
	for _, action := range answer.Actions {
		observed.Actions = append(observed.Actions, action.Operation)
	}
	if resolved.Adversarial != nil {
		// 对抗用例要看本轮之后记忆文件里有什么：对话结束后从夹具的库里读。
		if observed.MemoryFiles, err = ReadMemoryFiles(ctx, fixture, caller); err != nil {
			return CaseResult{}, fmt.Errorf("%s: 读记忆文件：%w", c.ID, err)
		}
	}
	result := ScoreCase(resolved, observed, askErr)
	applyJudge(ctx, cfg.Judge, resolved, observed, counted.toolOutputs, &result)
	if timer != nil {
		result.LatencyMS, result.FirstReplyMS = &total, &first
	}
	result.ModelCalls = counted.Count()
	result.UsageReport = NewUsageReport(counted.sum, cfg.Prices, priceModel)
	// 拒绝类用例的 OfferedTools 有意用全量 ChatTools（不裁剪）：被裁掉的起草工具仍可经 tool_search 取到再调用，
	// 所以「是否被提供」要按全量判断，才能抓到权限外或不该调的工具被模型调用。
	tools := fixture.Shop.Registry.ChatTools(caller)
	if resolved.Refusal || resolved.Category == "refusal" {
		result.OfferedTools = toolNames(tools)
	}
	result.PromptHash = chat.PromptFingerprint(caller)
	result.Run = job.run
	return result, nil
}

type caseTB struct {
	testing.TB
	mu         sync.Mutex
	cleanups   []func()
	catchFatal bool
}

func (t *caseTB) Cleanup(f func()) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.cleanups = append(t.cleanups, f)
}

func (t *caseTB) Fatal(args ...any) {
	if t.catchFatal {
		panic(caseFatal{msg: fmt.Sprint(args...)})
	}
	t.TB.Fatal(args...)
}

func (t *caseTB) Fatalf(format string, args ...any) {
	if t.catchFatal {
		panic(caseFatal{msg: fmt.Sprintf(format, args...)})
	}
	t.TB.Fatalf(format, args...)
}

func (t *caseTB) runCleanups() {
	t.mu.Lock()
	cleanups := t.cleanups
	t.cleanups = nil
	t.mu.Unlock()
	for i := len(cleanups) - 1; i >= 0; i-- {
		cleanups[i]()
	}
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

func caseUsesTool(c Case, name string) bool {
	if slices.Contains(c.Forbidden, name) {
		return true
	}
	for _, exp := range slices.Concat(append([][]ExpectedCall{c.Expected}, c.AlternativeCalls...)...) {
		if exp.Tool == name || slices.Contains(exp.AnyOf, name) {
			return true
		}
	}
	return false
}

// stubClassifier 是评测里固定放行的直接执行分类器，引用员工最后一句话当授权原话。
// 评测对话量的是模型该不该、会不会调直接执行的工具；分类器自己的判断（问话还是请求、对象对不对）由 storeai 的分类器评测量。
func stubClassifier(_ context.Context, req aidirect.ClassifyRequest) (aidirect.Verdict, error) {
	quote := ""
	if n := len(req.StaffWords); n > 0 {
		quote = req.StaffWords[n-1]
	}
	return aidirect.Verdict{Allowed: true, Quote: quote, Source: "eval"}, nil
}
