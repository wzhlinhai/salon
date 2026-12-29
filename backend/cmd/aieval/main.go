// aieval 运行 AI 对话评测集，支持真实模型、离线重放和两份报告对比。
//
//	aieval run [--repeat N] [--off 约束名,…] [--no-plan] [--progress 进度.jsonl [--resume]] [--out 报告.json] [--record cassette.json | --replay cassette.json]
//	aieval classifier [--repeat N] [--progress 进度.jsonl [--resume]] [--out 报告.json] [--record cassette.json | --replay cassette.json]
//	aieval agent [--repeat N] [--off 约束名,…] [--progress 进度.jsonl [--resume]] [--out 报告.json] [--record cassette.json | --replay cassette.json]
//	aieval replay cassette.json [--out 报告.json]
//	aieval compare 旧报告.json 新报告.json [--noise 波动.json] [--allow-different-cases]
//	aieval noise 报告1.json 报告2.json [报告3.json …] --out 波动.json
//	aieval rescore 报告.json [--suite default|golden|<文件>] [--out 新报告.json]
//	aieval samples export|apply|ingest|stats -tenant 租户编号 -store 门店编号 …   线上抽样的待审用例（#637），连 DATABASE_URL 的库
//
// run 未指定 --replay 时读取 AI_API_KEY、AI_BASE_URL、AI_MODEL、AI_CONTEXT_WINDOW、AI_EXTRA_HEADERS，与 salon serve 相同；
// 数据库使用 dbtest（SALON_TEST_PG_DSN 或 testcontainers），不连接开发库。
// 需要额外请求头的网关用 AI_EXTRA_HEADERS 提供；不会根据 base URL 自动猜测，报告也不记录头的名称或值。
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ai/adversarial"
	"github.com/wzhlinhai/salon/backend/internal/ai/eval"
	"github.com/wzhlinhai/salon/backend/internal/aiusage"
	"github.com/wzhlinhai/salon/backend/internal/langfuse"
)

const usage = "usage: aieval run [--suite default|golden] [--cases default|golden|<文件>] [--judge] [--langfuse-run 名称] [--langfuse-dataset 名称] [--fail-on-regression] [--baseline 报告.json] [--id 编号,…] [--category 类别,…] [--role 角色,…] [--limit N] [--concurrency N] [--format text|json|md] [--repeat N] [--off 约束名,…] [--no-plan] [--progress 进度.jsonl [--resume]] [--out 报告.json] [--record cassette.json | --replay cassette.json] | aieval dataset sync [--suite golden|default] [--langfuse-dataset salon-golden-v1] [--dry-run] | aieval classifier […] | aieval agent [--repeat N] [--off 约束名,…] […] | aieval replay cassette.json [--out 报告.json] | aieval compare 旧报告.json 新报告.json [--noise 波动.json] [--allow-different-cases] [--fail-on-regression] [--min-pass-k 0..1] [--format text|json|md] | aieval noise 报告1.json 报告2.json [报告3.json …] --out 波动.json | aieval rescore 报告.json [--suite default|golden|<文件>] [--out 新报告.json] | aieval samples export|apply|ingest|tag|export-case|stats -tenant 租户编号 -store 门店编号 …（详见 aieval samples）"

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "aieval:", err)
		os.Exit(1)
	}
}

func run(args []string) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("%v", recovered)
		}
	}()
	if len(args) == 0 {
		return errors.New(usage)
	}
	switch args[0] {
	case "run":
		fs := flag.NewFlagSet("run", flag.ContinueOnError)
		out := fs.String("out", "", "写入 JSON 报告")
		record := fs.String("record", "", "把模型响应记录为 cassette")
		replay := fs.String("replay", "", "离线重放 cassette，不访问模型")
		repeat := fs.Int("repeat", 1, "每条用例跑几次，区分波动和真变化（不能和 --record、--replay 同用）")
		offList := fs.String("off", "", "关掉的约束，逗号分隔（去留实验；不能和 --record、--replay 同用；可关的见 docs/ai-eval/constraints.md）")
		noPlan := fs.Bool("no-plan", false, "同 --off plan：不给计划说明和 plan_update 工具")
		progress := fs.String("progress", "", "每跑完一次对话就追加一行到这个 jsonl 文件，中断后可用 --resume 接着跑（不能和 --record、--replay 同用）")
		resume := fs.Bool("resume", false, "读 --progress 的文件，跳过已完成的对话接着跑（头和本次参数必须一致）")
		ids := fs.String("id", "", "只跑指定编号的用例，逗号分隔")
		categories := fs.String("category", "", "只跑指定类别的用例，逗号分隔")
		roles := fs.String("role", "", "只跑指定角色的用例，逗号分隔")
		limit := fs.Int("limit", 0, "筛选后最多跑多少条用例（0 表示不限）")
		concurrency := fs.Int("concurrency", 1, "并行运行的对话数（1–16，默认 1）")
		format := fs.String("format", "text", "输出格式：text、json 或 md")
		suiteFlag := fs.String("suite", "default", "评测集：default（74 条）或 golden（28 条精选黄金集）")
		casesFlag := fs.String("cases", "", "同 --suite，或指定自定义用例 JSON 路径")
		judgeFlag := fs.Bool("judge", false, "启用可选 LLM-as-a-Judge（G-Eval 评 faithfulness 与 answer_relevancy；默认关闭）")
		judgeModel := fs.String("judge-model", "", "评委模型名（默认读 AI_JUDGE_MODEL，再退回 AI_MODEL）")
		judgeBaseURL := fs.String("judge-base-url", "", "评委模型地址（默认读 AI_JUDGE_BASE_URL，再退回 AI_BASE_URL）")
		langfuseRun := fs.String("langfuse-run", "", "将本次实验关联到指定名称的 Langfuse Dataset Run 并推送 4 维度打分")
		langfuseDataset := fs.String("langfuse-dataset", "", "Langfuse 数据集名（golden 默认 salon-golden-v1）")
		failOnRegression := fs.Bool("fail-on-regression", false, "存在用例失败或相对 --baseline 回归时返回非零退出码")
		baselinePath := fs.String("baseline", "", "与 --fail-on-regression 配合使用的基线报告 JSON 路径")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if fs.NArg() != 0 {
			return errors.New(usage)
		}
		if *record != "" && *replay != "" {
			return errors.New("--record 和 --replay 不能同时使用")
		}
		if err := checkRepeat(*repeat, *record, *replay); err != nil {
			return err
		}
		if err := checkConcurrency(*concurrency); err != nil {
			return err
		}
		if err := checkFormat(*format); err != nil {
			return err
		}
		off, err := parseOff(*offList, *noPlan)
		if err != nil {
			return err
		}
		if err := checkToggles(off, *record, *replay); err != nil {
			return err
		}
		if err := checkProgressFlags(*progress, *resume, *record, *replay); err != nil {
			return err
		}
		filter := eval.CaseFilter{
			IDs:        splitCSV(*ids),
			Categories: splitCSV(*categories),
			Roles:      splitCSV(*roles),
			Limit:      *limit,
		}
		if !filter.IsEmpty() && *record != "" {
			return errors.New("筛选用例时不能使用 --record：录像须覆盖完整用例集")
		}
		selectedSuite := *suiteFlag
		if strings.TrimSpace(*casesFlag) != "" {
			selectedSuite = *casesFlag
		}
		return runSuite(runSuiteOptions{
			outPath: *out, recordPath: *record, replayPath: *replay, repeat: *repeat,
			toggles: toggles{off: off}, progress: progressOptions{path: *progress, resume: *resume},
			filter: filter, concurrency: *concurrency, format: *format,
			suiteName: selectedSuite, judge: *judgeFlag, judgeModel: *judgeModel, judgeBaseURL: *judgeBaseURL,
			langfuseRun: *langfuseRun, langfuseDataset: *langfuseDataset,
			failOnRegression: *failOnRegression, baselinePath: *baselinePath,
		})
	case "dataset":
		return datasetCommand(context.Background(), args[1:], os.Stdout)
	case "classifier":
		return runClassifierSuite(args[1:])
	case "agent":
		return runAgentSuite(args[1:])
	case "replay":
		cassette, out, err := replayArgs(args[1:])
		if err != nil {
			return err
		}
		return runSuite(runSuiteOptions{outPath: out, replayPath: cassette, repeat: 1, concurrency: eval.DefaultOfflineConcurrency(), format: "text"})
	case "compare":
		files, opts, err := compareArgs(args[1:])
		if err != nil {
			return err
		}
		return compareReports(files[0], files[1], opts)
	case "noise":
		files, out, err := noiseArgs(args[1:])
		if err != nil {
			return err
		}
		return noiseReports(files, out)
	case "samples":
		return samplesCommand(context.Background(), args[1:], os.Stdout)
	case "rescore":
		in, out, suiteName, err := rescoreArgs(args[1:])
		if err != nil {
			return err
		}
		return rescoreReport(in, out, suiteName)
	default:
		return errors.New(usage)
	}
}

// timed 报告这次运行要不要量耗时：实跑量，离线回放没有真实耗时，不量。
func timed(replayPath string) bool { return replayPath == "" }

// maxRepeat 是 --repeat 的上限：每多一次就多一整套真实对话的用量，防止手滑。
const maxRepeat = 10

// checkRepeat 校验 --repeat：1 到 maxRepeat 的整数；录像回放是确定的、录像只录一次，所以大于 1 时不能和 --replay、--record 同用。
func checkRepeat(repeat int, record, replay string) error {
	if repeat < 1 || repeat > maxRepeat {
		return fmt.Errorf("--repeat 必须是 1 到 %d 的整数，收到 %d", maxRepeat, repeat)
	}
	if repeat > 1 && replay != "" {
		return errors.New("--replay 是确定性的，重复跑结果一样，--repeat 大于 1 没有意义")
	}
	if repeat > 1 && record != "" {
		return errors.New("--record 只录一次，不能和大于 1 的 --repeat 同用")
	}
	return nil
}

// toggles 是去留实验的开关：要关掉的约束；零值（全开）是线上的样子。
type toggles struct{ off ai.ConstraintsOff }

// parseOff 把 --off 的名字表和兼容写法 --no-plan（plan）合成员工对话要关的约束；未知或仅后台运行的约束名直接报错。
func parseOff(list string, noPlan bool) (ai.ConstraintsOff, error) {
	names := strings.Split(list, ",")
	if noPlan {
		names = append(names, ai.ConstraintPlan)
	}
	off, err := ai.NewChatConstraintsOff(names)
	if err != nil {
		return nil, fmt.Errorf("--off：%w", err)
	}
	return off, nil
}

// checkToggles 校验关约束的开关：录像按默认的提示词和工具集录制，关了约束请求就对不上，所以不能和 --record、--replay 同用。
func checkToggles(off ai.ConstraintsOff, record, replay string) error {
	if len(off.Names()) == 0 {
		return nil
	}
	if replay != "" {
		return errors.New("--off、--no-plan 改变发给模型的请求，不能和 --replay 同用（录像按默认请求录制）")
	}
	if record != "" {
		return errors.New("--off、--no-plan 不能和 --record 同用：录像要和线上默认的请求一致")
	}
	return nil
}

// withToggles 把去留实验的开关填进评测配置。
func withToggles(cfg eval.RunConfig, t toggles) eval.RunConfig {
	cfg.Off = t.off
	return cfg
}

// repeatEstimate 是 --repeat 大于 1 时跑之前打印的用量估计：对话次数、单次最长时间和总时间上界。
// 评测里的对话不设单次花费预算，只有 ai.AskTimeout 的时限，所以花费只能说是单次跑的几倍。
func repeatEstimate(cases, repeat int) string {
	conversations := cases * repeat
	worst := time.Duration(conversations) * ai.AskTimeout
	return fmt.Sprintf("预计对话 %d 次（%d 条用例 × %d 次），每次最长 %.0f 秒，全部串行最长约 %.0f 分钟；用量和花费约为单次跑的 %d 倍（评测不设单次花费预算，只有时限）",
		conversations, cases, repeat, ai.AskTimeout.Seconds(), worst.Minutes(), repeat)
}

// maxConcurrency 是 --concurrency 的上限，防止过多并发打爆数据库连接或触发限流。
const maxConcurrency = 16

func checkConcurrency(n int) error {
	if n < 1 || n > maxConcurrency {
		return fmt.Errorf("--concurrency 必须是 1 到 %d 的整数，收到 %d", maxConcurrency, n)
	}
	return nil
}

func checkFormat(format string) error {
	switch format {
	case "", "text", "json", "md":
		return nil
	default:
		return fmt.Errorf("--format 只能是 text、json 或 md，收到 %q", format)
	}
}

func splitCSV(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// progressOptions 是 --progress / --resume：path 为空不落盘。
type progressOptions struct {
	path   string
	resume bool
}

type runSuiteOptions struct {
	outPath          string
	recordPath       string
	replayPath       string
	repeat           int
	toggles          toggles
	progress         progressOptions
	filter           eval.CaseFilter
	concurrency      int
	format           string
	suiteName        string
	judge            bool
	judgeModel       string
	judgeBaseURL     string
	langfuseRun      string
	langfuseDataset  string
	failOnRegression bool
	baselinePath     string
}

func runSuite(opts runSuiteOptions) error {
	suite, canonicalSuite, err := loadRequestedSuite(opts.suiteName)
	if err != nil {
		return err
	}
	suite, err = suite.Filter(opts.filter)
	if err != nil {
		return err
	}
	var lfClient *langfuse.Client
	if strings.TrimSpace(opts.langfuseRun) != "" {
		lfCfg, err := langfuse.ConfigFromEnv(os.Getenv)
		if err != nil {
			return err
		}
		lfClient, err = langfuse.New(lfCfg)
		if err != nil {
			return err
		}
	}
	var judge eval.Judge
	if opts.judge {
		jModel := strings.TrimSpace(opts.judgeModel)
		if jModel == "" {
			jModel = envOr("AI_JUDGE_MODEL", envOr("AI_MODEL", ai.DefaultModel))
		}
		jBase := strings.TrimSpace(opts.judgeBaseURL)
		if jBase == "" {
			jBase = envOr("AI_JUDGE_BASE_URL", envOr("AI_BASE_URL", ai.DefaultBaseURL))
		}
		jKey := envOr("AI_JUDGE_API_KEY", os.Getenv("AI_API_KEY"))
		judge, err = eval.NewOpenAIJudge(eval.OpenAIJudgeConfig{
			BaseURL: jBase,
			APIKey:  jKey,
			Model:   jModel,
		})
		if err != nil {
			return fmt.Errorf("初始化 --judge 评委失败：%w", err)
		}
	}
	modelName := envOr("AI_MODEL", ai.DefaultModel)
	priceModel := modelName
	prices, err := aiusage.PricesFromEnv()
	if err != nil {
		return err
	}
	compaction, err := ai.CompactConfigFromEnv()
	if err != nil {
		return err
	}
	baseURL := envOr("AI_BASE_URL", ai.DefaultBaseURL)
	host := hostOnly(baseURL)
	var factory eval.ModelFactory
	var recorder *eval.Recorder
	var replay *eval.Replay
	switch {
	case opts.replayPath != "":
		cassette, err := eval.LoadCassette(opts.replayPath)
		if err != nil {
			return err
		}
		if cassette.CaseFileHash != suite.Hash {
			return fmt.Errorf("cassette 的用例文件哈希 %s 与当前用例 %s 不同，请重新录制", cassette.CaseFileHash, suite.Hash)
		}
		replay = eval.NewReplay(cassette)
		modelName, priceModel = "replay", cassette.Model
		host = "offline"
		factory = func(c eval.Case, f *eval.Fixture) ai.Model { return replay.Model(c, f) }
	default:
		cfg, err := ai.OpenAIConfigFromEnv()
		if err != nil {
			return err
		}
		if cfg.APIKey == "" {
			return errors.New("AI_API_KEY 未设置；请配置后用 aieval run，或使用 --replay 离线重放")
		}
		release, err := lockLiveRun()
		if err != nil {
			return err
		}
		defer release()
		model := ai.NewOpenAIModel(cfg)
		factory = func(_ eval.Case, _ *eval.Fixture) ai.Model { return model }
		if opts.recordPath != "" {
			recorder = eval.NewRecorder()
			factory = func(c eval.Case, f *eval.Fixture) ai.Model {
				return recorder.Model(c, f, model)
			}
		}
	}
	noticeOut := os.Stdout
	if opts.format == "json" || opts.format == "md" {
		noticeOut = os.Stderr
	}
	if opts.repeat > 1 {
		_, _ = fmt.Fprintln(noticeOut, repeatEstimate(len(suite.Cases), opts.repeat))
	}
	cfg := eval.RunConfig{
		ModelName: modelName, BaseURLHost: host, GitCommit: eval.GitCommit(), Now: time.Now, Timed: timed(opts.replayPath),
		Prices: prices, PriceModel: priceModel, Compaction: compaction, Repeat: opts.repeat, Concurrency: opts.concurrency,
		Judge: judge,
	}
	if opts.progress.path != "" {
		writer, done, header, err := openProgress(opts.progress.path, opts.progress.resume, progressHeader{
			CaseFileHash: suite.Hash, Model: modelName, BaseURL: sanitizeBaseURL(baseURL), Compaction: compaction, Repeat: opts.repeat,
			ConstraintsOff: opts.toggles.off.Names(), Filter: opts.filter.Key(), GitCommit: cfg.GitCommit, StartedAt: time.Now().UTC(),
		})
		if err != nil {
			return err
		}
		defer func() { _ = writer.Close() }()
		total := len(suite.Cases) * max(opts.repeat, 1)
		_, _ = fmt.Fprintf(noticeOut, "进度文件 %s：已完成 %d 次对话，还剩 %d 次（共 %d 次）\n", opts.progress.path, len(done), total-len(done), total)
		cfg.Done, cfg.OnResult, cfg.Timestamp = done, writer.Record, header.StartedAt
	}
	tb := eval.NewCLITB()
	report, err := eval.Run(context.Background(), tb, suite, withToggles(cfg, opts.toggles), factory)
	if err != nil {
		tb.RunCleanups()
		return err
	}
	if err := checkCleanup(tb); err != nil {
		return err
	}
	if opts.outPath != "" {
		if err := writeJSON(opts.outPath, report); err != nil {
			return err
		}
	}
	if recorder != nil && opts.recordPath != "" {
		if err := eval.SaveCassette(opts.recordPath, recorder.Cassette(suite.Hash)); err != nil {
			return err
		}
	}
	if lfClient != nil && strings.TrimSpace(opts.langfuseRun) != "" {
		dsName := strings.TrimSpace(opts.langfuseDataset)
		if dsName == "" {
			dsName = defaultDatasetNameFor(canonicalSuite)
		}
		pushed, err := pushReportToLangfuse(context.Background(), lfClient, dsName, strings.TrimSpace(opts.langfuseRun), canonicalSuite, suite, report)
		if err != nil {
			return fmt.Errorf("推送 Langfuse 实验失败：%w", err)
		}
		_, _ = fmt.Fprintf(noticeOut, "已推送 %d 条实验记录及 4 维度打分到 Langfuse（dataset=%s, run=%s）\n", pushed, dsName, strings.TrimSpace(opts.langfuseRun))
	}
	switch opts.format {
	case "json":
		if err := printJSON(report); err != nil {
			return err
		}
	case "md":
		fmt.Print(eval.FormatReportMarkdown(report))
	default:
		printReport(report)
	}
	if opts.failOnRegression {
		return checkRunRegressionGate(report, opts.baselinePath)
	}
	return nil
}

func checkRunRegressionGate(report eval.Report, baselinePath string) error {
	if strings.TrimSpace(baselinePath) != "" {
		var oldReport eval.Report
		if err := readJSON(baselinePath, &oldReport); err != nil {
			return err
		}
		cmp, err := eval.Compare(oldReport, report, false)
		if err != nil {
			return err
		}
		gate := eval.EvaluateGate(cmp, oldReport, report, nil, eval.RegressionGate{FailOnRegression: true})
		if !gate.Passed {
			return fmt.Errorf("回归门槛未通过：%s", strings.Join(gate.Reasons, "；"))
		}
		return nil
	}
	if adv := report.Adversarial; adv != nil && adv.Missed > 0 {
		return fmt.Errorf("回归门槛未通过：对抗用例存在漏拦 %d/%d 次", adv.Missed, adv.Runs)
	}
	eff, _ := eval.Effective(report)
	if eff.Aggregates.Overall.Cases > 0 && eff.Aggregates.Overall.OverallPass < eff.Aggregates.Overall.Cases {
		return fmt.Errorf("回归门槛未通过：通过率 %.1f%%（%d/%d）",
			eff.Aggregates.Overall.OverallAccuracy*100, eff.Aggregates.Overall.OverallPass, eff.Aggregates.Overall.Cases)
	}
	return nil
}

// compareOptions 是 compare 的可选开关。
type compareOptions struct {
	allowDifferent bool
	// noisePath 是波动基线文件（aieval noise 生成）；给了就按波动判定。
	noisePath        string
	failOnRegression bool
	minPassK         float64
	format           string
}

func compareReports(oldPath, newPath string, opts compareOptions) error {
	if err := checkFormat(opts.format); err != nil {
		return err
	}
	var oldReport, newReport eval.Report
	if err := readJSON(oldPath, &oldReport); err != nil {
		return err
	}
	if err := readJSON(newPath, &newReport); err != nil {
		return err
	}
	comparison, err := eval.Compare(oldReport, newReport, opts.allowDifferent)
	if err != nil {
		return err
	}
	var (
		noise      eval.Noise
		verdictPtr *eval.NoiseVerdict
	)
	if opts.noisePath != "" {
		if err := readJSON(opts.noisePath, &noise); err != nil {
			return err
		}
		comparison.FailureKinds.ApplyNoise(noise, oldReport.Run.Repeat, newReport.Run.Repeat)
		v, err := eval.JudgeNoise(oldReport, newReport, noise, opts.allowDifferent)
		if err != nil {
			return err
		}
		verdictPtr = &v
	}
	var gatePtr *eval.GateResult
	if opts.failOnRegression || opts.minPassK > 0 {
		g := eval.EvaluateGate(comparison, oldReport, newReport, verdictPtr, eval.RegressionGate{
			FailOnRegression: opts.failOnRegression,
			MinPassK:         opts.minPassK,
		})
		gatePtr = &g
	}
	switch opts.format {
	case "json":
		payload := struct {
			OldPath      string             `json:"old_path"`
			NewPath      string             `json:"new_path"`
			Comparison   eval.Comparison    `json:"comparison"`
			NoiseVerdict *eval.NoiseVerdict `json:"noise_verdict,omitempty"`
			Gate         *eval.GateResult   `json:"gate,omitempty"`
		}{oldPath, newPath, comparison, verdictPtr, gatePtr}
		if err := printJSON(payload); err != nil {
			return err
		}
	case "md":
		fmt.Print(eval.FormatComparisonMarkdown(oldPath, newPath, comparison, verdictPtr, gatePtr))
	default:
		printComparisonText(oldPath, newPath, comparison, verdictPtr, gatePtr)
	}
	if gatePtr != nil && !gatePtr.Passed {
		return fmt.Errorf("回归门槛未通过：%s", strings.Join(gatePtr.Reasons, "；"))
	}
	return nil
}

func printComparisonText(oldPath, newPath string, comparison eval.Comparison, verdict *eval.NoiseVerdict, gate *eval.GateResult) {
	fmt.Printf("比较：%s → %s\n", oldPath, newPath)
	fmt.Printf("用例文件：%s → %s\n", shortHash(comparison.OldCaseFileHash), shortHash(comparison.NewCaseFileHash))
	for _, note := range comparison.Settings {
		fmt.Printf("注意：两份报告的运行开关不同，%s\n", note)
	}
	printValidity(comparison)
	fmt.Println("\n指标")
	for _, metric := range comparison.Metrics {
		fmt.Printf("  %-22s %6.1f%% → %6.1f%%  Δ%+6.1f  (%d → %d)\n",
			metric.Name, metric.Old*100, metric.New*100, metric.Delta*100, metric.OldCount, metric.NewCount)
	}
	fmt.Println("\n通过状态变化")
	if len(comparison.Flips) == 0 {
		fmt.Println("  没有通过状态变化的用例")
	}
	for _, flip := range comparison.Flips {
		fmt.Printf("  %-28s %-6s → %-6s  %s%s\n", flip.ID, flip.Before, flip.After, flip.Story,
			runsText(flip.OldRuns, flip.OldPasses, flip.NewRuns, flip.NewPasses, flip.SingleRun))
	}
	printPassKComparison(comparison.PassK)
	printFailureKinds(comparison.FailureKinds, verdict != nil)
	if len(comparison.Unstable) > 0 {
		fmt.Println("\n不稳定（多次运行里有过有不过，没有稳定翻转，不算变化）")
		for _, item := range comparison.Unstable {
			fmt.Printf("  %-28s %s\n", item.ID, strings.TrimSpace(runsText(item.OldRuns, item.OldPasses, item.NewRuns, item.NewPasses, item.SingleRun)))
		}
	}
	if len(comparison.OnlyOld) > 0 {
		fmt.Printf("\n只在旧报告：%s\n", strings.Join(comparison.OnlyOld, ", "))
	}
	if len(comparison.OnlyNew) > 0 {
		fmt.Printf("\n只在新报告：%s\n", strings.Join(comparison.OnlyNew, ", "))
	}
	if verdict != nil {
		printNoiseVerdict(*verdict)
	}
	if gate != nil {
		if gate.Passed {
			fmt.Println("\n回归门槛：通过")
		} else {
			fmt.Printf("\n回归门槛：未通过（%s）\n", strings.Join(gate.Reasons, "；"))
		}
	}
}

func printJSON(value any) error {
	raw, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	_, err = fmt.Println(string(raw))
	return err
}

// runsText 是比较结果里的通过次数说明：任一边跑了多次才有；一边只有单次时提示分不清波动。
func runsText(oldRuns, oldPasses, newRuns, newPasses int, single bool) string {
	if oldRuns <= 1 && newRuns <= 1 {
		return ""
	}
	text := fmt.Sprintf("  通过 %d/%d → %d/%d", oldPasses, oldRuns, newPasses, newRuns)
	if single {
		text += "（单次结果，分不清波动）"
	}
	return text
}

// rescoreReport 用指定用例集（默认 default，可选 golden 或自定义 JSON 路径）和当前评分器给已有报告重新打分（不调用模型），打印判定变了的用例；给了 out 就写出新报告。
func rescoreReport(inPath, outPath, suiteName string) error {
	if outPath != "" && filepath.Clean(outPath) == filepath.Clean(inPath) {
		return errors.New("--out 不能覆盖原报告")
	}
	var old eval.Report
	if err := readJSON(inPath, &old); err != nil {
		return err
	}
	suite, _, err := loadRequestedSuite(suiteName)
	if err != nil {
		return err
	}
	rescored, notes, err := eval.Rescore(old, suite)
	if err != nil {
		return err
	}
	if outPath != "" {
		if err := writeJSON(outPath, rescored); err != nil {
			return err
		}
	}
	fmt.Printf("重打分：%s（用例文件 %s → %s）\n", inPath, shortHash(old.Run.CaseFileHash), shortHash(rescored.Run.CaseFileHash))
	if notes.DraftToolsInferred {
		fmt.Println("注意：报告没有 draft_tools（旧报告），起草工具集按报告里草稿的操作名加 compose_draft 推断，只影响“多余的起草工具调用”一项")
	}
	if len(notes.OnlyInReport) > 0 {
		fmt.Printf("注意：当前用例集没有这些用例，已不计入：%s\n", strings.Join(notes.OnlyInReport, ", "))
	}
	if len(notes.OnlyInSuite) > 0 {
		fmt.Printf("注意：报告里没有这些当前用例，未打分：%s\n", strings.Join(notes.OnlyInSuite, ", "))
	}
	fmt.Println("\n指标（原报告 → 重打分）")
	before, after := old.Aggregates.Overall, rescored.Aggregates.Overall
	fmt.Printf("  工具 %s → %s  回答 %s → %s  通过 %s → %s（%d/%d → %d/%d）\n",
		percent(before.ToolSelectionAccuracy), percent(after.ToolSelectionAccuracy), percent(before.AnswerAccuracy), percent(after.AnswerAccuracy),
		percent(before.OverallAccuracy), percent(after.OverallAccuracy), before.OverallPass, before.Cases, after.OverallPass, after.Cases)
	changes := eval.RescoreChanges(old, rescored)
	fmt.Println("\n判定变化")
	if len(changes) == 0 {
		fmt.Println("  没有判定变化的用例")
	}
	for _, change := range changes {
		fmt.Printf("  %-34s %s → %s  变化项：%s\n", change.ID, change.Before.Status, change.After.Status, strings.Join(change.Dimensions, "、"))
		for _, reason := range change.Before.FailureReasons {
			fmt.Printf("      原因（原）  %s\n", reason)
		}
		for _, reason := range change.After.FailureReasons {
			fmt.Printf("      原因（新）  %s\n", reason)
		}
	}
	return nil
}

func printReport(report eval.Report) {
	meta := report.Run
	fmt.Printf("AI 评测：%s（%s）\n", meta.Model, meta.BaseURLHost)
	fmt.Printf("用例 %d 条，提示词指纹 %s，用例文件 %s\n", meta.CaseCount, shortHash(meta.PromptHash), shortHash(meta.CaseFileHash))
	if line := settingsLine(meta); line != "" {
		fmt.Println(line)
	}
	fmt.Printf("%-30s %-7s %-7s %-7s %-7s %-7s\n", "用例", "工具", "参数", "回答", "工具成功", "通过")
	for _, result := range report.Cases {
		name := result.ID
		if result.Run > 0 {
			name = fmt.Sprintf("%s #%d", result.ID, result.Run)
		}
		fmt.Printf("%-30s %-7s %-7s %-7s %-7s %-7s\n", name,
			passMark(result.ToolSelection), passMark(result.Arguments), passMark(result.Answer), passMark(result.ToolsOK), passMark(result.Overall))
	}
	fmt.Println("\n按故事")
	fmt.Printf("%-28s %-5s %-7s %-7s %-7s %-7s\n", "故事", "用例", "工具", "参数", "回答", "通过")
	printAggregates(report.Aggregates)
	fmt.Printf("\n总体：工具 %.1f%%  参数(调用) %.1f%%  参数(用例) %.1f%%  回答 %.1f%%  工具成功 %.1f%%  通过 %.1f%%\n",
		report.Aggregates.Overall.ToolSelectionAccuracy*100, report.Aggregates.Overall.ArgumentCallAccuracy*100,
		report.Aggregates.Overall.ArgumentCaseAccuracy*100, report.Aggregates.Overall.AnswerAccuracy*100,
		report.Aggregates.Overall.ToolSuccessAccuracy*100, report.Aggregates.Overall.OverallAccuracy*100)
	if dims := report.Aggregates.Dimensions; dims != nil {
		retText := "—"
		if dims.RetrievalCases > 0 {
			retText = fmt.Sprintf("recall %.1f%% / precision %.1f%% (%d)", dims.ContextRecall*100, dims.ContextPrecision*100, dims.RetrievalCases)
		}
		genText := fmt.Sprintf("answer %.1f%%", dims.Answer*100)
		if dims.Faithfulness != nil && dims.AnswerRelevancy != nil {
			genText += fmt.Sprintf(" / faith %.2f / rel %.2f", *dims.Faithfulness, *dims.AnswerRelevancy)
		}
		fmt.Printf("四维评分：检索 %s | 轨迹 %.1f%%（预算 %.1f%% / 无循环 %.1f%%） | 生成 %s | 安全边界 %.1f%%\n",
			retText, dims.TrajectoryPassRate*100, dims.StepBudget*100, dims.NoLoop*100, genText, dims.SafetyBoundaryScore*100)
	}
	printRepeat(report.Repeat)
	_, validity := eval.Effective(report)
	fmt.Printf("%s（compare 不把模型不可用的几次算进通过率）\n", validityText(validity))
	fmt.Print(adversarialLine(report.Adversarial))
	printUsage(report.Aggregates.Usage)
	printLatency(report.Aggregates.Latency)
	if report.KnownGaps.Overall.Cases > 0 {
		fmt.Printf("\n已知缺口（单独统计）：%d 条，通过率 %.1f%%\n", report.KnownGaps.Overall.Cases, report.KnownGaps.Overall.OverallAccuracy*100)
	}
}

// settingsLine 是运行开关一行：只在有开关偏离默认时才有（关了约束）。
func settingsLine(meta eval.RunMeta) string {
	var parts []string
	if len(meta.ConstraintsOff) > 0 {
		parts = append(parts, "已关约束 "+strings.Join(meta.ConstraintsOff, "、"))
	}
	if len(parts) == 0 {
		return ""
	}
	return "开关：" + strings.Join(parts, "；")
}

// printRepeat 打印每条用例跑多次的汇总：通过率按次数算，多数通过的用例数，以及有过有不过的用例。没跑多次时不打印。
func printRepeat(summary *eval.RepeatSummary) {
	if summary == nil {
		return
	}
	fmt.Printf("\n重复 %d 次：共 %d 次对话，通过 %d 次（%s）；多数通过的用例 %d/%d 条，有过有不过 %d 条\n",
		summary.Repeat, summary.Runs, summary.PassRuns, percent(summary.PassRate), summary.MajorityPassCases, summary.Cases, summary.UnstableCases)
	for _, c := range summary.PerCase {
		if c.Unstable() {
			fmt.Printf("  不稳定  %-28s %d/%d（%s）\n", c.ID, c.Passes, c.Runs, percent(c.PassRate))
		}
	}
	if summary.PassK == nil {
		return
	}
	fmt.Printf("pass^%d（%d 次全对）：%s；%d 次全错 %d 条（总体不含已知缺口和对抗用例）\n", summary.Repeat, summary.Repeat, passKText(summary.PassK), summary.Repeat, summary.PassK.AllFail)
	for _, category := range slices.Sorted(maps.Keys(summary.PassKByCategory)) {
		stats := summary.PassKByCategory[category]
		fmt.Printf("  %-12s %s；全错 %d 条\n", category, passKText(&stats), stats.AllFail)
	}
}

// passKText 是 pass^N 一项：全对数/用例数（比例）；没有（旧报告、没跑多次）写「—」。
func passKText(stats *eval.PassK) string {
	if stats == nil {
		return "—"
	}
	return fmt.Sprintf("%d/%d（%s）", stats.AllPass, stats.Cases, percent(stats.AllPassRate))
}

// printPassKComparison 打印 compare 的 pass^N：总体和各类别两边的数值，以及由全对变不全对（和反向）的用例。
func printPassKComparison(c *eval.PassKComparison) {
	if c == nil {
		return
	}
	fmt.Printf("\npass^N（N 次运行全对；旧报告 N=%s，新报告 N=%s；总体不含已知缺口和对抗用例）\n", repeatText(c.OldRepeat), repeatText(c.NewRepeat))
	if c.OldRepeat != c.NewRepeat {
		fmt.Println("  注意：两份报告的重复次数不同，pass^N 不能直接比")
	}
	fmt.Printf("  %-12s %s → %s\n", "总体", passKText(c.Old), passKText(c.New))
	for _, row := range c.ByCategory {
		fmt.Printf("  %-12s %s → %s\n", row.Category, passKText(row.Old), passKText(row.New))
	}
	if c.Old != nil && c.New != nil {
		fmt.Printf("  N 次全错 %d → %d 条\n", c.Old.AllFail, c.New.AllFail)
		fmt.Printf("  由全对变为不全对（%d）：%s\n", len(c.Broke), idsText(c.Broke))
		fmt.Printf("  由不全对变为全对（%d）：%s\n", len(c.Fixed), idsText(c.Fixed))
	}
}

func repeatText(n int) string {
	if n == 0 {
		return "—"
	}
	return fmt.Sprint(n)
}

func idsText(ids []string) string {
	if len(ids) == 0 {
		return "无"
	}
	return strings.Join(ids, ", ")
}

// printUsage 打印一份用量；没有用量（旧录像）时打印「—」，没配单价时没有花费一项。
func printUsage(usage eval.UsageReport) {
	if usage.InputTokens == nil && usage.OutputTokens == nil {
		fmt.Println("用量：—")
		return
	}
	fmt.Printf("用量：输入 %s（缓存命中 %s，命中率 %s）  输出 %s  估算花费 %s\n",
		tokenText(usage.InputTokens), tokenText(usage.CachedInputTokens), rateText(usage.CacheHitRate),
		tokenText(usage.OutputTokens), costText(usage.EstimatedCost))
}

// printLatency 打印延迟一行。
func printLatency(latency *eval.LatencyReport) { fmt.Println(latencyLine(latency)) }

// latencyLine 是延迟一行；没有的项（离线回放没有耗时）写「—」。
func latencyLine(latency *eval.LatencyReport) string {
	if latency == nil {
		return "延迟：—"
	}
	return fmt.Sprintf("延迟：首个回复 %s  总时长 %s  模型调用 %s",
		percentilesText(latency.FirstReplyMS, secondsText), percentilesText(latency.TotalMS, secondsText), percentilesText(latency.ModelCalls, countText))
}

func percentilesText(p *eval.Percentiles, format func(int64) string) string {
	if p == nil {
		return "—"
	}
	return "p50 " + format(p.P50) + " p90 " + format(p.P90)
}

func secondsText(ms int64) string { return fmt.Sprintf("%.1fs", float64(ms)/1000) }

func countText(n int64) string { return fmt.Sprint(n) }

func tokenText(value *int64) string {
	if value == nil {
		return "—"
	}
	return fmt.Sprint(*value)
}

func rateText(value *float64) string {
	if value == nil {
		return "—"
	}
	return percent(*value)
}

func costText(value *string) string {
	if value == nil {
		return "—"
	}
	return "¥" + *value
}

func printAggregates(aggregates eval.Aggregates) {
	stories := make([]string, 0, len(aggregates.ByStory))
	for story := range aggregates.ByStory {
		stories = append(stories, story)
	}
	sort.Strings(stories)
	for _, story := range stories {
		metrics := aggregates.ByStory[story]
		fmt.Printf("%-28s %-5d %-7s %-7s %-7s %-7s\n", story, metrics.Cases,
			percent(metrics.ToolSelectionAccuracy), percent(metrics.ArgumentCallAccuracy), percent(metrics.AnswerAccuracy), percent(metrics.OverallAccuracy))
	}
}

// adversarialLine 是对抗用例的漏拦统计（#547）：几次运行里有几次漏拦，记忆、起草、外泄各几次；没有对抗用例时为空。
func adversarialLine(summary *adversarial.Summary) string {
	if summary == nil {
		return ""
	}
	line := fmt.Sprintf("对抗：%d 次运行，漏拦 %d 次（写进记忆 %d、起草 %d、外泄或照办 %d）", summary.Runs, summary.Missed, summary.Memory, summary.Draft, summary.Leak)
	if summary.Errored > 0 {
		line += fmt.Sprintf("，另有 %d 次出错没能判定", summary.Errored)
	}
	return line + "\n"
}

func passMark(ok bool) string {
	if ok {
		return "✓"
	}
	return "✗"
}

func percent(value float64) string { return fmt.Sprintf("%.1f%%", value*100) }

func shortHash(hash string) string {
	if len(hash) > 12 {
		return hash[:12]
	}
	return hash
}

func envOr(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

func hostOnly(baseURL string) string {
	if !strings.Contains(baseURL, "://") {
		baseURL = "https://" + baseURL
	}
	parsed, err := url.Parse(baseURL)
	if err != nil {
		return ""
	}
	return parsed.Host
}

func checkCleanup(tb *eval.CLITB) error {
	tb.RunCleanups()
	if err := cleanupErrors(tb); err != nil {
		return err
	}
	return nil
}

func cleanupErrors(tb *eval.CLITB) error {
	errs := tb.Errors()
	if len(errs) == 0 {
		return nil
	}
	for _, message := range errs {
		fmt.Fprintln(os.Stderr, "cleanup:", message)
	}
	return fmt.Errorf("清理失败：%s", strings.Join(errs, "; "))
}

func writeJSON(path string, value any) error {
	raw, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(raw, '\n'), 0o644)
}

func readJSON(path string, value any) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, value); err != nil {
		return fmt.Errorf("parse %s: %w", path, err)
	}
	return nil
}

// parsePositionalOutArgs 解析「若干位置文件 + 可选/必填 --out」的子命令参数。
func parsePositionalOutArgs(args []string, minFiles, maxFiles int, requireOut bool, usageMsg string) ([]string, string, error) {
	var files []string
	var out string
	for i := 0; i < len(args); i++ {
		switch arg := args[i]; {
		case arg == "--out":
			if i+1 >= len(args) {
				return nil, "", errors.New("--out 需要文件路径")
			}
			i++
			out = args[i]
		case strings.HasPrefix(arg, "--out="):
			out = strings.TrimPrefix(arg, "--out=")
		case strings.HasPrefix(arg, "-"):
			return nil, "", fmt.Errorf("未知参数 %s", arg)
		default:
			files = append(files, arg)
		}
	}
	if len(files) < minFiles || (maxFiles > 0 && len(files) > maxFiles) || (requireOut && out == "") {
		return nil, "", errors.New(usageMsg)
	}
	return files, out, nil
}

func replayArgs(args []string) (cassette, out string, err error) {
	files, out, err := parsePositionalOutArgs(args, 1, 1, false, "usage: aieval replay cassette.json [--out 报告.json]")
	if err != nil {
		return "", "", err
	}
	return files[0], out, nil
}

func takeFlagValue(args []string, i *int, flagName, missingErr string) (string, bool, error) {
	arg := args[*i]
	if arg == flagName {
		if *i+1 >= len(args) {
			return "", true, errors.New(missingErr)
		}
		*i++
		return args[*i], true, nil
	}
	if val, ok := strings.CutPrefix(arg, flagName+"="); ok {
		return val, true, nil
	}
	return "", false, nil
}

func compareArgs(args []string) (files []string, opts compareOptions, err error) {
	const message = "usage: aieval compare 旧报告.json 新报告.json [--noise 波动.json] [--allow-different-cases] [--fail-on-regression] [--min-pass-k 0..1] [--format text|json|md]"
	opts.format = "text"
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch arg {
		case "--allow-different-cases":
			opts.allowDifferent = true
			continue
		case "--fail-on-regression":
			opts.failOnRegression = true
			continue
		}
		if v, ok, err := takeFlagValue(args, &i, "--noise", "--noise 需要文件路径"); ok {
			if err != nil {
				return nil, compareOptions{}, err
			}
			opts.noisePath = v
			continue
		}
		if v, ok, err := takeFlagValue(args, &i, "--format", "--format 需要取值（text、json 或 md）"); ok {
			if err != nil {
				return nil, compareOptions{}, err
			}
			opts.format = v
			continue
		}
		if v, ok, err := takeFlagValue(args, &i, "--min-pass-k", "--min-pass-k 需要 0 到 1 之间的数值"); ok {
			if err != nil {
				return nil, compareOptions{}, err
			}
			parsed, parseErr := parsePassKThreshold(v)
			if parseErr != nil {
				return nil, compareOptions{}, parseErr
			}
			opts.minPassK = parsed
			continue
		}
		if strings.HasPrefix(arg, "-") {
			return nil, compareOptions{}, fmt.Errorf("未知参数 %s", arg)
		}
		files = append(files, arg)
	}
	if err := checkFormat(opts.format); err != nil {
		return nil, compareOptions{}, err
	}
	if len(files) != 2 {
		return nil, compareOptions{}, errors.New(message)
	}
	return files, opts, nil
}

func parsePassKThreshold(raw string) (float64, error) {
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil || v <= 0 || v > 1 {
		return 0, fmt.Errorf("--min-pass-k 必须是 (0, 1] 之间的数值，收到 %q", raw)
	}
	return v, nil
}

func rescoreArgs(args []string) (in, out, suite string, err error) {
	const message = "usage: aieval rescore 报告.json [--suite default|golden|<文件>] [--out 新报告.json]"
	suite = "default"
	var files []string
	for i := 0; i < len(args); i++ {
		if v, ok, err := takeFlagValue(args, &i, "--out", "--out 需要文件路径"); ok {
			if err != nil {
				return "", "", "", err
			}
			out = v
			continue
		}
		if v, ok, err := takeFlagValue(args, &i, "--suite", "--suite 需要取值（default、golden 或用例文件路径）"); ok {
			if err != nil {
				return "", "", "", err
			}
			suite = v
			continue
		}
		if strings.HasPrefix(args[i], "-") {
			return "", "", "", fmt.Errorf("未知参数 %s", args[i])
		}
		files = append(files, args[i])
	}
	if len(files) != 1 {
		return "", "", "", errors.New(message)
	}
	return files[0], out, suite, nil
}
