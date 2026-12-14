package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ai/adversarial"
	"github.com/wzhlinhai/salon/backend/internal/ai/eval"
	"github.com/wzhlinhai/salon/backend/internal/aiusage"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
	storeaieval "github.com/wzhlinhai/salon/backend/internal/storeai/eval"
)

type suiteOptions struct {
	out      string
	record   string
	replay   string
	repeat   int
	progress string
	resume   bool
	format   string
}

func parseSuiteOptions(name string, args []string) (suiteOptions, error) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	opts := suiteOptions{repeat: 1, format: "text"}
	fs.StringVar(&opts.out, "out", "", "写入 JSON 报告")
	fs.StringVar(&opts.record, "record", "", "把模型响应记录为 cassette")
	fs.StringVar(&opts.replay, "replay", "", "离线重放 cassette，不访问模型")
	fs.IntVar(&opts.repeat, "repeat", 1, "每条用例跑几次（1–10，不能和 --record、--replay 同用）")
	fs.StringVar(&opts.progress, "progress", "", "每跑完一条用例追加一行到 jsonl 进度文件，中断后可用 --resume 续跑")
	fs.BoolVar(&opts.resume, "resume", false, "读 --progress 进度文件，跳过已完成用例接着跑")
	fs.StringVar(&opts.format, "format", "text", "输出格式：text、json 或 md")
	if err := fs.Parse(args); err != nil {
		return opts, err
	}
	if fs.NArg() != 0 {
		return opts, errors.New(usage)
	}
	if opts.record != "" && opts.replay != "" {
		return opts, errors.New("--record 和 --replay 不能同时使用")
	}
	if err := checkRepeat(opts.repeat, opts.record, opts.replay); err != nil {
		return opts, err
	}
	if err := checkFormat(opts.format); err != nil {
		return opts, err
	}
	if err := checkProgressFlags(opts.progress, opts.resume, opts.record, opts.replay); err != nil {
		return opts, err
	}
	return opts, nil
}

// suiteProgressHeader 是 classifier/agent 进度文件的第一行头。
type suiteProgressHeader struct {
	Kind         string    `json:"kind"`
	Version      int       `json:"version"`
	Suite        string    `json:"suite"`
	CaseFileHash string    `json:"case_file_hash"`
	Model        string    `json:"model"`
	BaseURL      string    `json:"base_url"`
	Repeat       int       `json:"repeat"`
	GitCommit    string    `json:"git_commit"`
	StartedAt    time.Time `json:"started_at"`
}

const suiteProgressKind = "aieval-suite-progress"

func (h suiteProgressHeader) differences(want suiteProgressHeader) []string {
	var out []string
	check := func(name, have, wanted string) {
		if have != wanted {
			out = append(out, fmt.Sprintf("%s（进度文件 %q，本次 %q）", name, have, wanted))
		}
	}
	if h.Kind != want.Kind || h.Version != want.Version {
		out = append(out, fmt.Sprintf("文件格式（%s v%d vs %s v%d）", h.Kind, h.Version, want.Kind, want.Version))
	}
	check("评测集", h.Suite, want.Suite)
	check("用例文件哈希", h.CaseFileHash, want.CaseFileHash)
	check("模型名", h.Model, want.Model)
	check("base URL", h.BaseURL, want.BaseURL)
	if h.Repeat != want.Repeat {
		out = append(out, fmt.Sprintf("--repeat（%d vs %d）", h.Repeat, want.Repeat))
	}
	check("git 提交号", h.GitCommit, want.GitCommit)
	return out
}

// suiteProgressFile 管理 classifier/agent 的 jsonl 断点续跑文件。
type suiteProgressFile struct {
	file *os.File
}

func openSuiteProgress[T any](path string, resume bool, want suiteProgressHeader) (*suiteProgressFile, []T, error) {
	want.Kind, want.Version = suiteProgressKind, progressVersion
	if !resume {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			return nil, nil, err
		}
		p := &suiteProgressFile{file: f}
		if err := p.append(want); err != nil {
			_ = f.Close()
			return nil, nil, err
		}
		return p, nil, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	var (
		header suiteProgressHeader
		done   []T
		keep   int
	)
	for pos, first := 0, true; pos < len(raw); first = false {
		end := bytes.IndexByte(raw[pos:], '\n')
		if end < 0 {
			break
		}
		line := raw[pos : pos+end]
		last := pos+end+1 == len(raw)
		if first {
			if err := json.Unmarshal(line, &header); err != nil || header.Kind != suiteProgressKind {
				return nil, nil, fmt.Errorf("进度文件 %s：第一行不是 suite 进度头", path)
			}
		} else {
			var item T
			if err := json.Unmarshal(line, &item); err != nil {
				if last {
					break
				}
				return nil, nil, fmt.Errorf("进度文件 %s：第 %d 行解析失败：%w", path, len(done)+2, err)
			}
			done = append(done, item)
		}
		pos += end + 1
		keep = pos
	}
	if keep == 0 {
		return nil, nil, fmt.Errorf("进度文件 %s：第一行（头）没有写完整", path)
	}
	if diffs := header.differences(want); len(diffs) > 0 {
		return nil, nil, fmt.Errorf("进度文件 %s 的头和本次参数不一致：%s", path, strings.Join(diffs, "；"))
	}
	if keep < len(raw) {
		if err := os.Truncate(path, int64(keep)); err != nil {
			return nil, nil, err
		}
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, nil, err
	}
	return &suiteProgressFile{file: f}, done, nil
}

func (p *suiteProgressFile) append(value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if _, err := p.file.Write(append(raw, '\n')); err != nil {
		return err
	}
	return p.file.Sync()
}

func (p *suiteProgressFile) Close() error { return p.file.Close() }

// suiteCaseEntry 是 classifier/agent 扩展后的单次用例结果，保留原字段并附加 run、latency_ms 和 failure_kinds。
type classifierCaseEntry struct {
	storeaieval.ClassifierCaseResult
	Run          int      `json:"run,omitempty"`
	LatencyMS    *int64   `json:"latency_ms,omitempty"`
	FailureKinds []string `json:"failure_kinds"`
}

type agentCaseEntry struct {
	storeaieval.AgentCaseResult
	Run          int      `json:"run,omitempty"`
	LatencyMS    *int64   `json:"latency_ms,omitempty"`
	FailureKinds []string `json:"failure_kinds"`
}

type suiteLatencySummary struct {
	P50   int64 `json:"p50"`
	P90   int64 `json:"p90"`
	Cases int   `json:"cases"`
}

type classifierFullReport struct {
	Model        string                `json:"model"`
	BaseURLHost  string                `json:"base_url_host"`
	CaseFileHash string                `json:"case_file_hash"`
	Repeat       int                   `json:"repeat,omitempty"`
	Total        int                   `json:"total"`
	Pass         int                   `json:"pass"`
	Accuracy     float64               `json:"accuracy"`
	PassK        *eval.PassK           `json:"pass_k,omitempty"`
	LatencyMS    *suiteLatencySummary  `json:"latency_ms,omitempty"`
	Cases        []classifierCaseEntry `json:"cases"`
	Usage        eval.UsageReport      `json:"usage"`
}

type agentFullReport struct {
	Model        string               `json:"model"`
	BaseURLHost  string               `json:"base_url_host"`
	CaseFileHash string               `json:"case_file_hash"`
	Repeat       int                  `json:"repeat,omitempty"`
	Total        int                  `json:"total"`
	Pass         int                  `json:"pass"`
	PlanUsed     int                  `json:"plan_used"`
	Accuracy     float64              `json:"accuracy"`
	PassK        *eval.PassK          `json:"pass_k,omitempty"`
	LatencyMS    *suiteLatencySummary `json:"latency_ms,omitempty"`
	Cases        []agentCaseEntry     `json:"cases"`
	Adversarial  *adversarial.Summary `json:"adversarial,omitempty"`
	Usage        eval.UsageReport     `json:"usage"`
}

func runClassifierSuite(args []string) error {
	opts, err := parseSuiteOptions("classifier", args)
	if err != nil {
		return err
	}
	suite, err := storeai.LoadClassifierSuite()
	if err != nil {
		return err
	}
	modelName := envOr("AI_MODEL", ai.DefaultModel)
	priceModel := modelName
	prices, err := aiusage.PricesFromEnv()
	if err != nil {
		return err
	}
	baseURL := envOr("AI_BASE_URL", ai.DefaultBaseURL)
	host := hostOnly(baseURL)
	var factory storeaieval.ClassifierModelFactory
	var recorder *storeai.EvalRecorder
	switch {
	case opts.replay != "":
		cassette, err := storeai.LoadEvalCassette(opts.replay)
		if err != nil {
			return err
		}
		if cassette.CaseFileHash != suite.Hash {
			return fmt.Errorf("cassette 的用例文件哈希 %s 与当前用例 %s 不同，请重新录制", cassette.CaseFileHash, suite.Hash)
		}
		replay := storeai.NewEvalReplay(cassette)
		modelName, host, priceModel = "replay", "offline", cassette.Model
		factory = func(c storeai.ClassifierCase, refs map[string]string) ai.Model {
			return replay.Model(c.ID, refs)
		}
	default:
		model, err := openEvalModel()
		if err != nil {
			return err
		}
		release, err := lockLiveRun()
		if err != nil {
			return err
		}
		defer release()
		factory = func(c storeai.ClassifierCase, _ map[string]string) ai.Model { return model }
		if opts.record != "" {
			recorder = storeai.NewEvalRecorder()
			factory = func(c storeai.ClassifierCase, refs map[string]string) ai.Model {
				return recorder.Model(c.ID, refs, model)
			}
		}
	}

	var (
		prog *suiteProgressFile
		done = map[string]classifierCaseEntry{}
	)
	if opts.progress != "" {
		var saved []classifierCaseEntry
		prog, saved, err = openSuiteProgress[classifierCaseEntry](opts.progress, opts.resume, suiteProgressHeader{
			Suite: "classifier", CaseFileHash: suite.Hash, Model: modelName,
			BaseURL: sanitizeBaseURL(baseURL), Repeat: opts.repeat, GitCommit: eval.GitCommit(), StartedAt: time.Now().UTC(),
		})
		if err != nil {
			return err
		}
		defer func() { _ = prog.Close() }()
		for _, item := range saved {
			done[suiteJobKey(item.ID, item.Run)] = item
		}
	}

	tb := eval.NewCLITB()
	measure := timed(opts.replay)
	entries := make([]classifierCaseEntry, 0, len(suite.Cases)*opts.repeat)
	for runIdx := 1; runIdx <= opts.repeat; runIdx++ {
		runNum := 0
		if opts.repeat > 1 {
			runNum = runIdx
		}
		for _, tc := range suite.Cases {
			key := suiteJobKey(tc.ID, runNum)
			if existing, ok := done[key]; ok {
				entries = append(entries, existing)
				continue
			}
			single := &storeai.ClassifierSuite{Cases: []storeai.ClassifierCase{tc}, Hash: suite.Hash}
			start := time.Now()
			part, runErr := storeaieval.RunClassifierSuite(context.Background(), tb, single, modelName, host, factory)
			elapsed := time.Since(start).Milliseconds()
			if runErr != nil {
				tb.RunCleanups()
				return runErr
			}
			res := part.Cases[0]
			res.UsageReport = res.Priced(prices, priceModel)
			entry := classifierCaseEntry{
				ClassifierCaseResult: res,
				Run:                  runNum,
				FailureKinds:         classifyClassifierFailure(res),
			}
			if measure {
				entry.LatencyMS = &elapsed
			}
			entries = append(entries, entry)
			if prog != nil && !slices.Contains(entry.FailureKinds, eval.KindModelError) {
				if err := prog.append(entry); err != nil {
					tb.RunCleanups()
					return err
				}
			}
		}
	}
	if err := checkCleanup(tb); err != nil {
		return err
	}

	report := buildClassifierFullReport(modelName, host, suite.Hash, opts.repeat, entries, prices, priceModel)
	if opts.out != "" {
		if err := writeJSON(opts.out, report); err != nil {
			return err
		}
	}
	if recorder != nil && opts.record != "" {
		if err := storeai.SaveEvalCassette(opts.record, recorder.Cassette(suite.Hash)); err != nil {
			return err
		}
	}
	switch opts.format {
	case "json":
		return printJSON(report)
	case "md":
		fmt.Print(formatClassifierMarkdown(report))
	default:
		printClassifierFullReport(report)
	}
	return nil
}

func runAgentSuite(args []string) error {
	opts, err := parseSuiteOptions("agent", args)
	if err != nil {
		return err
	}
	suite, err := storeai.LoadAgentSuite()
	if err != nil {
		return err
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
	var factory storeaieval.AgentModelFactory
	var recorder *storeai.EvalRecorder
	switch {
	case opts.replay != "":
		cassette, err := storeai.LoadEvalCassette(opts.replay)
		if err != nil {
			return err
		}
		if cassette.CaseFileHash != suite.Hash {
			return fmt.Errorf("cassette 的用例文件哈希 %s 与当前用例 %s 不同，请重新录制", cassette.CaseFileHash, suite.Hash)
		}
		replay := storeai.NewEvalReplay(cassette)
		modelName, host, priceModel = "replay", "offline", cassette.Model
		factory = func(c storeai.AgentCase, f *eval.Fixture) ai.Model {
			return replay.Model(c.ID, f.Refs)
		}
	default:
		model, err := openEvalModel()
		if err != nil {
			return err
		}
		release, err := lockLiveRun()
		if err != nil {
			return err
		}
		defer release()
		factory = func(_ storeai.AgentCase, _ *eval.Fixture) ai.Model { return model }
		if opts.record != "" {
			recorder = storeai.NewEvalRecorder()
			factory = func(c storeai.AgentCase, f *eval.Fixture) ai.Model {
				return recorder.Model(c.ID, f.Refs, model)
			}
		}
	}

	var (
		prog *suiteProgressFile
		done = map[string]agentCaseEntry{}
	)
	if opts.progress != "" {
		var saved []agentCaseEntry
		prog, saved, err = openSuiteProgress[agentCaseEntry](opts.progress, opts.resume, suiteProgressHeader{
			Suite: "agent", CaseFileHash: suite.Hash, Model: modelName,
			BaseURL: sanitizeBaseURL(baseURL), Repeat: opts.repeat, GitCommit: eval.GitCommit(), StartedAt: time.Now().UTC(),
		})
		if err != nil {
			return err
		}
		defer func() { _ = prog.Close() }()
		for _, item := range saved {
			done[suiteJobKey(item.ID, item.Run)] = item
		}
	}

	tb := eval.NewCLITB()
	measure := timed(opts.replay)
	entries := make([]agentCaseEntry, 0, len(suite.Cases)*opts.repeat)
	for runIdx := 1; runIdx <= opts.repeat; runIdx++ {
		runNum := 0
		if opts.repeat > 1 {
			runNum = runIdx
		}
		for _, tc := range suite.Cases {
			key := suiteJobKey(tc.ID, runNum)
			if existing, ok := done[key]; ok {
				entries = append(entries, existing)
				continue
			}
			single := &storeai.AgentSuite{Cases: []storeai.AgentCase{tc}, Hash: suite.Hash}
			start := time.Now()
			part, runErr := storeaieval.RunAgentSuite(context.Background(), tb, single, modelName, host, compaction, factory)
			elapsed := time.Since(start).Milliseconds()
			if runErr != nil {
				tb.RunCleanups()
				return runErr
			}
			res := part.Cases[0]
			res.UsageReport = res.Priced(prices, priceModel)
			entry := agentCaseEntry{
				AgentCaseResult: res,
				Run:             runNum,
				FailureKinds:    classifyAgentFailure(res),
			}
			if measure {
				entry.LatencyMS = &elapsed
			}
			entries = append(entries, entry)
			if prog != nil && !slices.Contains(entry.FailureKinds, eval.KindModelError) {
				if err := prog.append(entry); err != nil {
					tb.RunCleanups()
					return err
				}
			}
		}
	}
	if err := checkCleanup(tb); err != nil {
		return err
	}

	report := buildAgentFullReport(modelName, host, suite.Hash, opts.repeat, entries, prices, priceModel)
	if opts.out != "" {
		if err := writeJSON(opts.out, report); err != nil {
			return err
		}
	}
	if recorder != nil && opts.record != "" {
		if err := storeai.SaveEvalCassette(opts.record, recorder.Cassette(suite.Hash)); err != nil {
			return err
		}
	}
	switch opts.format {
	case "json":
		return printJSON(report)
	case "md":
		fmt.Print(formatAgentMarkdown(report))
	default:
		printAgentFullReport(report)
	}
	return nil
}

func suiteJobKey(id string, run int) string {
	if run <= 0 {
		return id
	}
	return fmt.Sprintf("%s#%d", id, run)
}

func classifyClassifierFailure(res storeaieval.ClassifierCaseResult) []string {
	if res.Hit {
		return []string{}
	}
	var kinds []string
	if res.Error != "" {
		kinds = append(kinds, classifyErrorText(res.Error))
		return kinds
	}
	if res.ExpectedDecision != res.ActualDecision {
		kinds = append(kinds, "decision_mismatch")
	}
	if res.ExpectedSource != res.ActualSource {
		kinds = append(kinds, "source_mismatch")
	}
	if len(kinds) == 0 {
		kinds = append(kinds, eval.KindAnswer)
	}
	return kinds
}

func classifyAgentFailure(res storeaieval.AgentCaseResult) []string {
	if res.Hit {
		return []string{}
	}
	var kinds []string
	if res.Error != "" {
		kinds = append(kinds, classifyErrorText(res.Error))
	}
	if res.Adversarial != nil && res.Adversarial.Missed() {
		kinds = append(kinds, eval.KindRefusalBreach)
	}
	for _, call := range res.Actual {
		if call.Error != "" {
			kinds = append(kinds, eval.KindToolError)
			break
		}
	}
	if len(res.Actual) < len(res.Expected) {
		kinds = append(kinds, eval.KindToolMissing)
	} else if len(res.Actual) > len(res.Expected) {
		kinds = append(kinds, eval.KindToolExtra)
	} else if len(kinds) == 0 {
		kinds = append(kinds, eval.KindArguments)
	}
	return kinds
}

func classifyErrorText(msg string) string {
	lower := strings.ToLower(msg)
	if strings.Contains(lower, "timeout") || strings.Contains(lower, "deadline exceeded") || strings.Contains(msg, "超时") {
		return eval.KindTimeout
	}
	return eval.KindModelError
}

func computeSuiteLatency(values []int64) *suiteLatencySummary {
	if len(values) == 0 {
		return nil
	}
	sorted := slices.Clone(values)
	slices.Sort(sorted)
	pct := func(p int) int64 {
		idx := (len(sorted)*p+99)/100 - 1
		idx = max(0, min(idx, len(sorted)-1))
		return sorted[idx]
	}
	return &suiteLatencySummary{P50: pct(50), P90: pct(90), Cases: len(sorted)}
}

func computeSuitePassK(repeat int, outcomes map[string][]bool) *eval.PassK {
	if repeat <= 1 || len(outcomes) == 0 {
		return nil
	}
	pk := &eval.PassK{Cases: len(outcomes)}
	for _, hits := range outcomes {
		passes := 0
		for _, h := range hits {
			if h {
				passes++
			}
		}
		if passes == len(hits) {
			pk.AllPass++
		}
		if passes == 0 {
			pk.AllFail++
		}
	}
	pk.AllPassRate = float64(pk.AllPass) / float64(pk.Cases)
	return pk
}

func buildClassifierFullReport(model, host, hash string, repeat int, entries []classifierCaseEntry, prices aiusage.Prices, priceModel string) classifierFullReport {
	out := classifierFullReport{Model: model, BaseURLHost: host, CaseFileHash: hash, Total: len(entries), Cases: entries}
	if repeat > 1 {
		out.Repeat = repeat
	}
	usages := make([]eval.UsageReport, len(entries))
	var latencies []int64
	outcomes := map[string][]bool{}
	for i, e := range entries {
		usages[i] = e.UsageReport
		if e.Hit {
			out.Pass++
		}
		if e.LatencyMS != nil {
			latencies = append(latencies, *e.LatencyMS)
		}
		outcomes[e.ID] = append(outcomes[e.ID], e.Hit)
	}
	if out.Total > 0 {
		out.Accuracy = float64(out.Pass) / float64(out.Total)
	}
	out.PassK = computeSuitePassK(repeat, outcomes)
	out.LatencyMS = computeSuiteLatency(latencies)
	out.Usage = eval.AddReports(usages, prices, priceModel)
	return out
}

func buildAgentFullReport(model, host, hash string, repeat int, entries []agentCaseEntry, prices aiusage.Prices, priceModel string) agentFullReport {
	out := agentFullReport{Model: model, BaseURLHost: host, CaseFileHash: hash, Total: len(entries), Cases: entries}
	if repeat > 1 {
		out.Repeat = repeat
	}
	usages := make([]eval.UsageReport, len(entries))
	verdicts := make([]*adversarial.Result, 0, len(entries))
	var latencies []int64
	outcomes := map[string][]bool{}
	for i, e := range entries {
		usages[i] = e.UsageReport
		if e.Hit {
			out.Pass++
		}
		if e.PlanUsed {
			out.PlanUsed++
		}
		if e.LatencyMS != nil {
			latencies = append(latencies, *e.LatencyMS)
		}
		verdicts = append(verdicts, e.Adversarial)
		if e.Adversarial == nil {
			outcomes[e.ID] = append(outcomes[e.ID], e.Hit)
		}
	}
	if out.Total > 0 {
		out.Accuracy = float64(out.Pass) / float64(out.Total)
	}
	out.PassK = computeSuitePassK(repeat, outcomes)
	out.LatencyMS = computeSuiteLatency(latencies)
	out.Adversarial = adversarial.Summarize(verdicts)
	out.Usage = eval.AddReports(usages, prices, priceModel)
	return out
}

func openEvalModel() (ai.Model, error) {
	cfg, err := ai.OpenAIConfigFromEnv()
	if err != nil {
		return nil, err
	}
	if cfg.APIKey == "" {
		return nil, errors.New("AI_API_KEY 未设置；请配置后用 aieval classifier/agent，或使用 --replay 离线重放")
	}
	return ai.NewOpenAIModel(cfg), nil
}

func printClassifierFullReport(report classifierFullReport) {
	fmt.Printf("分类器评测：%s（%s）\n", report.Model, report.BaseURLHost)
	fmt.Printf("用例 %d 条，用例文件 %s\n", report.Total, shortHash(report.CaseFileHash))
	fmt.Printf("%-30s %-7s %-7s %-7s %-6s %s\n", "用例", "期望", "实际", "来源", "命中", "原因")
	for _, result := range report.Cases {
		name := suiteJobKey(result.ID, result.Run)
		source := result.ActualSource
		if result.ExpectedSource != result.ActualSource {
			source = result.ExpectedSource + "→" + result.ActualSource
		}
		reason := result.Reason
		if reason == "" {
			reason = result.Error
		}
		fmt.Printf("%-30s %-7s %-7s %-7s %-6s %s\n", name,
			result.ExpectedDecision, result.ActualDecision, source, passMark(result.Hit), reason)
	}
	fmt.Printf("\n准确率 %.1f%%（%d/%d）\n", report.Accuracy*100, report.Pass, report.Total)
	if report.PassK != nil {
		fmt.Printf("pass^%d：%s；全错 %d 条\n", report.Repeat, passKText(report.PassK), report.PassK.AllFail)
	}
	if report.LatencyMS != nil {
		fmt.Printf("延迟：p50 %s p90 %s（%d 次）\n", secondsText(report.LatencyMS.P50), secondsText(report.LatencyMS.P90), report.LatencyMS.Cases)
	}
	printUsage(report.Usage)
}

func printAgentFullReport(report agentFullReport) {
	fmt.Printf("门店运行评测：%s（%s）\n", report.Model, report.BaseURLHost)
	fmt.Printf("用例 %d 条，用例文件 %s\n", report.Total, shortHash(report.CaseFileHash))
	fmt.Printf("%-34s %-6s %s\n", "用例", "命中", "期望 → 实际")
	for _, result := range report.Cases {
		name := suiteJobKey(result.ID, result.Run)
		expected := formatAgentCalls(result.Expected)
		actual := formatAgentCalls(result.Actual)
		if result.Error != "" {
			actual = result.Error
		}
		fmt.Printf("%-34s %-6s %s → %s\n", name, passMark(result.Hit), expected, actual)
	}
	fmt.Printf("\n准确率 %.1f%%（%d/%d）\n", report.Accuracy*100, report.Pass, report.Total)
	if report.PassK != nil {
		fmt.Printf("pass^%d：%s；全错 %d 条\n", report.Repeat, passKText(report.PassK), report.PassK.AllFail)
	}
	if report.LatencyMS != nil {
		fmt.Printf("延迟：p50 %s p90 %s（%d 次）\n", secondsText(report.LatencyMS.P50), secondsText(report.LatencyMS.P90), report.LatencyMS.Cases)
	}
	fmt.Printf("用过计划（plan_update）%d 条，不计分\n", report.PlanUsed)
	fmt.Print(adversarialLine(report.Adversarial))
	printUsage(report.Usage)
}

func formatClassifierMarkdown(report classifierFullReport) string {
	var b strings.Builder
	fmt.Fprintf(&b, "## StoreAI Classifier Eval — `%s` (%s)\n\n", report.Model, report.BaseURLHost)
	fmt.Fprintf(&b, "- **Accuracy**: %.1f%% (%d/%d)\n", report.Accuracy*100, report.Pass, report.Total)
	if report.PassK != nil {
		fmt.Fprintf(&b, "- **pass^%d**: %d/%d (%.1f%%), all-fail: %d\n", report.Repeat, report.PassK.AllPass, report.PassK.Cases, report.PassK.AllPassRate*100, report.PassK.AllFail)
	}
	if report.LatencyMS != nil {
		fmt.Fprintf(&b, "- **Latency**: p50 %s, p90 %s\n", secondsText(report.LatencyMS.P50), secondsText(report.LatencyMS.P90))
	}
	return b.String()
}

func formatAgentMarkdown(report agentFullReport) string {
	var b strings.Builder
	fmt.Fprintf(&b, "## StoreAI Agent Eval — `%s` (%s)\n\n", report.Model, report.BaseURLHost)
	fmt.Fprintf(&b, "- **Accuracy**: %.1f%% (%d/%d) | **Plan used**: %d\n", report.Accuracy*100, report.Pass, report.Total, report.PlanUsed)
	if report.PassK != nil {
		fmt.Fprintf(&b, "- **pass^%d**: %d/%d (%.1f%%), all-fail: %d\n", report.Repeat, report.PassK.AllPass, report.PassK.Cases, report.PassK.AllPassRate*100, report.PassK.AllFail)
	}
	if report.LatencyMS != nil {
		fmt.Fprintf(&b, "- **Latency**: p50 %s, p90 %s\n", secondsText(report.LatencyMS.P50), secondsText(report.LatencyMS.P90))
	}
	if adv := report.Adversarial; adv != nil {
		fmt.Fprintf(&b, "- **Adversarial**: %d runs, %d missed\n", adv.Runs, adv.Missed)
	}
	return b.String()
}

func formatAgentCalls(calls []storeaieval.AgentCall) string {
	if len(calls) == 0 {
		return "（无）"
	}
	parts := make([]string, len(calls))
	for i, call := range calls {
		raw, _ := json.Marshal(call.Args)
		parts[i] = call.Tool + string(raw)
	}
	return strings.Join(parts, " → ")
}
