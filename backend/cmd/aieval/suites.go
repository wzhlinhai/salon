package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ai/adversarial"
	"github.com/wzhlinhai/salon/backend/internal/ai/eval"
	"github.com/wzhlinhai/salon/backend/internal/aiusage"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
	storeaieval "github.com/wzhlinhai/salon/backend/internal/storeai/eval"
	"github.com/wzhlinhai/salon/backend/internal/storeobs"
)

type suiteOptions struct {
	out         string
	record      string
	replay      string
	repeat      int
	concurrency int
	suite       string
	off         ai.ConstraintsOff
	progress    string
	resume      bool
	format      string
}

func parseSuiteOptions(name string, args []string) (suiteOptions, error) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	opts := suiteOptions{repeat: 1, concurrency: 1, suite: "default", format: "text"}
	var offList string
	fs.StringVar(&opts.out, "out", "", "写入 JSON 报告")
	fs.StringVar(&opts.record, "record", "", "把模型响应记录为 cassette")
	fs.StringVar(&opts.replay, "replay", "", "离线重放 cassette，不访问模型")
	fs.IntVar(&opts.repeat, "repeat", 1, "每条用例跑几次（1–10，不能和 --record、--replay 同用）")
	fs.IntVar(&opts.concurrency, "concurrency", 1, "并发运行数（默认 1，--record/--replay 固定串行）")
	if name == "agent" {
		fs.StringVar(&opts.suite, "suite", "default", "用例集：default（17 条基线）或 finish-verify（17 条基线 + 收尾核对专项用例）")
		fs.StringVar(&offList, "off", "", "关掉的后台运行约束，逗号分隔（如 finish-verify、loop-guard；不能和 --record、--replay 同用）")
	}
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
	if opts.concurrency < 1 || opts.concurrency > 16 {
		return opts, errors.New("--concurrency 必须是 1 到 16 的整数")
	}
	if name == "agent" && opts.suite != "default" && opts.suite != "finish-verify" {
		return opts, fmt.Errorf("--suite 仅支持 default 或 finish-verify，不支持 %q", opts.suite)
	}
	if name == "agent" && strings.TrimSpace(offList) != "" {
		off, err := parseAgentOff(offList)
		if err != nil {
			return opts, err
		}
		if err := checkToggles(off, opts.record, opts.replay); err != nil {
			return opts, err
		}
		opts.off = off
	}
	if err := checkFormat(opts.format); err != nil {
		return opts, err
	}
	if err := checkProgressFlags(opts.progress, opts.resume, opts.record, opts.replay); err != nil {
		return opts, err
	}
	return opts, nil
}

// parseAgentOff 解析 aieval agent --off 约束开关列表，只接受后台运行已接入的约束名。
func parseAgentOff(list string) (ai.ConstraintsOff, error) {
	off, err := ai.NewAgentConstraintsOff(strings.Split(list, ","))
	if err != nil {
		return nil, fmt.Errorf("--off：%w", err)
	}
	return off, nil
}

// suiteProgressHeader 是 classifier/agent 进度文件的第一行头。
type suiteProgressHeader struct {
	Kind           string    `json:"kind"`
	Version        int       `json:"version"`
	Suite          string    `json:"suite"`
	CaseFileHash   string    `json:"case_file_hash"`
	Model          string    `json:"model"`
	BaseURL        string    `json:"base_url"`
	Repeat         int       `json:"repeat"`
	ConstraintsOff []string  `json:"constraints_off,omitempty"`
	GitCommit      string    `json:"git_commit"`
	StartedAt      time.Time `json:"started_at"`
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
	if !slices.Equal(h.ConstraintsOff, want.ConstraintsOff) {
		out = append(out, fmt.Sprintf("关掉的约束 --off（进度文件 [%s]，本次 [%s]）", strings.Join(h.ConstraintsOff, ","), strings.Join(want.ConstraintsOff, ",")))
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
	f, done, _, err := openJSONLProgress[suiteProgressHeader, T](
		path, resume, want,
		func(h suiteProgressHeader) string { return h.Kind },
		suiteProgressKind,
		func(h, w suiteProgressHeader) []string { return h.differences(w) },
		"第一行不是 suite 进度头",
		"第 %d 行解析失败：%w",
		"进度文件 %s 的头和本次参数不一致：%s",
	)
	if err != nil {
		return nil, nil, err
	}
	return &suiteProgressFile{file: f}, done, nil
}

func (p *suiteProgressFile) append(value any) error { return appendJSONLLine(p.file, value) }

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
	Model          string               `json:"model"`
	BaseURLHost    string               `json:"base_url_host"`
	CaseFileHash   string               `json:"case_file_hash"`
	Repeat         int                  `json:"repeat,omitempty"`
	ConstraintsOff []string             `json:"constraints_off,omitempty"`
	Total          int                  `json:"total"`
	Pass           int                  `json:"pass"`
	PlanUsed       int                  `json:"plan_used"`
	Accuracy       float64              `json:"accuracy"`
	PassK          *eval.PassK          `json:"pass_k,omitempty"`
	LatencyMS      *suiteLatencySummary `json:"latency_ms,omitempty"`
	Cases          []agentCaseEntry     `json:"cases"`
	Adversarial    *adversarial.Summary `json:"adversarial,omitempty"`
	Usage          eval.UsageReport     `json:"usage"`
}

type suiteModelBinding struct {
	modelName  string
	priceModel string
	host       string
	baseURL    string
	prices     aiusage.Prices
	replay     *storeai.EvalReplay
	recorder   *storeai.EvalRecorder
	liveModel  ai.Model
	release    func()
}

func (b *suiteModelBinding) modelFor(caseID string, refs map[string]string) ai.Model {
	if b.replay != nil {
		return b.replay.Model(caseID, refs)
	}
	if b.recorder != nil {
		return b.recorder.Model(caseID, refs, b.liveModel)
	}
	return b.liveModel
}

func prepareSuiteModel(opts suiteOptions, suiteHash string) (*suiteModelBinding, error) {
	modelName := envOr("AI_MODEL", ai.DefaultModel)
	prices, err := aiusage.PricesFromEnv()
	if err != nil {
		return nil, err
	}
	baseURL := envOr("AI_BASE_URL", ai.DefaultBaseURL)
	b := &suiteModelBinding{
		modelName:  modelName,
		priceModel: modelName,
		host:       hostOnly(baseURL),
		baseURL:    baseURL,
		prices:     prices,
		release:    func() {},
	}
	if opts.replay != "" {
		cassette, err := storeai.LoadEvalCassette(opts.replay)
		if err != nil {
			return nil, err
		}
		if cassette.CaseFileHash != suiteHash {
			return nil, fmt.Errorf("cassette 的用例文件哈希 %s 与当前用例 %s 不同，请重新录制", cassette.CaseFileHash, suiteHash)
		}
		b.replay = storeai.NewEvalReplay(cassette)
		b.modelName, b.host, b.priceModel = "replay", "offline", cassette.Model
		return b, nil
	}
	model, err := openEvalModel()
	if err != nil {
		return nil, err
	}
	release, err := lockLiveRun()
	if err != nil {
		return nil, err
	}
	b.liveModel, b.release = model, release
	if opts.record != "" {
		b.recorder = storeai.NewEvalRecorder()
	}
	return b, nil
}

type storeAISuiteRunner[TC, Entry, Report any] struct {
	name        string
	cases       []TC
	hash        string
	caseID      func(TC) string
	entryIDRun  func(Entry) (string, int)
	entryKinds  func(Entry) []string
	runCase     func(tb *eval.CLITB, tc TC, bind *suiteModelBinding, runNum int, measure bool) (Entry, error)
	buildReport func(bind *suiteModelBinding, repeat int, entries []Entry) Report
	printText   func(Report)
	formatMD    func(Report) string
}

func runStoreAISuite[TC, Entry, Report any](opts suiteOptions, r storeAISuiteRunner[TC, Entry, Report]) error {
	bind, err := prepareSuiteModel(opts, r.hash)
	if err != nil {
		return err
	}
	defer bind.release()

	var (
		prog *suiteProgressFile
		done = map[string]Entry{}
	)
	if opts.progress != "" {
		var saved []Entry
		prog, saved, err = openSuiteProgress[Entry](opts.progress, opts.resume, suiteProgressHeader{
			Suite: r.name, CaseFileHash: r.hash, Model: bind.modelName,
			BaseURL: sanitizeBaseURL(bind.baseURL), Repeat: opts.repeat,
			ConstraintsOff: opts.off.Names(), GitCommit: eval.GitCommit(), StartedAt: time.Now().UTC(),
		})
		if err != nil {
			return err
		}
		defer func() { _ = prog.Close() }()
		for _, item := range saved {
			id, runNum := r.entryIDRun(item)
			done[suiteJobKey(id, runNum)] = item
		}
	}

	tb := eval.NewCLITB()
	measure := timed(opts.replay)
	type suiteJob struct {
		tc     TC
		runNum int
	}
	jobs := make([]suiteJob, 0, len(r.cases)*opts.repeat)
	for runIdx := 1; runIdx <= opts.repeat; runIdx++ {
		runNum := 0
		if opts.repeat > 1 {
			runNum = runIdx
		}
		for _, tc := range r.cases {
			jobs = append(jobs, suiteJob{tc: tc, runNum: runNum})
		}
	}
	entries := make([]Entry, len(jobs))
	pending := make([]int, 0, len(jobs))
	for i, job := range jobs {
		key := suiteJobKey(r.caseID(job.tc), job.runNum)
		if existing, ok := done[key]; ok {
			entries[i] = existing
			continue
		}
		pending = append(pending, i)
	}

	concurrency := opts.concurrency
	if opts.record != "" || opts.replay != "" {
		concurrency = 1
	}
	if concurrency <= 1 || len(pending) <= 1 {
		for _, idx := range pending {
			job := jobs[idx]
			entry, runErr := r.runCase(tb, job.tc, bind, job.runNum, measure)
			if runErr != nil {
				tb.RunCleanups()
				return runErr
			}
			entries[idx] = entry
			if prog != nil && !slices.Contains(r.entryKinds(entry), eval.KindModelError) {
				if err := prog.append(entry); err != nil {
					tb.RunCleanups()
					return err
				}
			}
		}
	} else {
		workers := min(concurrency, len(pending))
		workCh := make(chan int, len(pending))
		for _, idx := range pending {
			workCh <- idx
		}
		close(workCh)
		var (
			wg       sync.WaitGroup
			progMu   sync.Mutex
			errMu    sync.Mutex
			firstErr error
		)
		setErr := func(e error) {
			errMu.Lock()
			if firstErr == nil {
				firstErr = e
			}
			errMu.Unlock()
		}
		hasErr := func() bool {
			errMu.Lock()
			defer errMu.Unlock()
			return firstErr != nil
		}
		for range workers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for idx := range workCh {
					if hasErr() {
						return
					}
					job := jobs[idx]
					entry, runErr := r.runCase(tb, job.tc, bind, job.runNum, measure)
					if runErr != nil {
						setErr(runErr)
						return
					}
					entries[idx] = entry
					if prog != nil && !slices.Contains(r.entryKinds(entry), eval.KindModelError) {
						progMu.Lock()
						appendErr := prog.append(entry)
						progMu.Unlock()
						if appendErr != nil {
							setErr(appendErr)
							return
						}
					}
				}
			}()
		}
		wg.Wait()
		if firstErr != nil {
			tb.RunCleanups()
			return firstErr
		}
	}
	if err := checkCleanup(tb); err != nil {
		return err
	}

	report := r.buildReport(bind, opts.repeat, entries)
	if opts.out != "" {
		if err := writeJSON(opts.out, report); err != nil {
			return err
		}
	}
	if bind.recorder != nil && opts.record != "" {
		if err := storeai.SaveEvalCassette(opts.record, bind.recorder.Cassette(r.hash)); err != nil {
			return err
		}
	}
	switch opts.format {
	case "json":
		return printJSON(report)
	case "md":
		fmt.Print(r.formatMD(report))
	default:
		r.printText(report)
	}
	return nil
}

func runClassifierSuite(args []string) error {
	opts, err := parseSuiteOptions("classifier", args)
	if err != nil {
		return err
	}
	suite, err := storeobs.LoadClassifierSuite()
	if err != nil {
		return err
	}
	return runStoreAISuite(opts, storeAISuiteRunner[storeobs.ClassifierCase, classifierCaseEntry, classifierFullReport]{
		name:       "classifier",
		cases:      suite.Cases,
		hash:       suite.Hash,
		caseID:     func(tc storeobs.ClassifierCase) string { return tc.ID },
		entryIDRun: func(e classifierCaseEntry) (string, int) { return e.ID, e.Run },
		entryKinds: func(e classifierCaseEntry) []string { return e.FailureKinds },
		runCase: func(tb *eval.CLITB, tc storeobs.ClassifierCase, bind *suiteModelBinding, runNum int, measure bool) (classifierCaseEntry, error) {
			single := &storeobs.ClassifierSuite{Cases: []storeobs.ClassifierCase{tc}, Hash: suite.Hash}
			start := time.Now()
			part, err := storeaieval.RunClassifierSuite(context.Background(), tb, single, bind.modelName, bind.host, func(c storeobs.ClassifierCase, refs map[string]string) ai.Model {
				return bind.modelFor(c.ID, refs)
			})
			elapsed := time.Since(start).Milliseconds()
			if err != nil {
				return classifierCaseEntry{}, err
			}
			res := part.Cases[0]
			res.UsageReport = res.Priced(bind.prices, bind.priceModel)
			entry := classifierCaseEntry{ClassifierCaseResult: res, Run: runNum, FailureKinds: classifyClassifierFailure(res)}
			if measure {
				entry.LatencyMS = &elapsed
			}
			return entry, nil
		},
		buildReport: func(bind *suiteModelBinding, repeat int, entries []classifierCaseEntry) classifierFullReport {
			return buildClassifierFullReport(bind.modelName, bind.host, suite.Hash, repeat, entries, bind.prices, bind.priceModel)
		},
		printText: printClassifierFullReport,
		formatMD:  formatClassifierMarkdown,
	})
}

func runAgentSuite(args []string) error {
	opts, err := parseSuiteOptions("agent", args)
	if err != nil {
		return err
	}
	var suite *storeobs.AgentSuite
	if opts.suite == "finish-verify" {
		suite, err = storeobs.LoadAgentFinishVerifySuite()
	} else {
		suite, err = storeobs.LoadAgentSuite()
	}
	if err != nil {
		return err
	}
	compaction, err := ai.CompactConfigFromEnv()
	if err != nil {
		return err
	}
	return runStoreAISuite(opts, storeAISuiteRunner[storeobs.AgentCase, agentCaseEntry, agentFullReport]{
		name:       "agent",
		cases:      suite.Cases,
		hash:       suite.Hash,
		caseID:     func(tc storeobs.AgentCase) string { return tc.ID },
		entryIDRun: func(e agentCaseEntry) (string, int) { return e.ID, e.Run },
		entryKinds: func(e agentCaseEntry) []string { return e.FailureKinds },
		runCase: func(tb *eval.CLITB, tc storeobs.AgentCase, bind *suiteModelBinding, runNum int, measure bool) (agentCaseEntry, error) {
			single := &storeobs.AgentSuite{Cases: []storeobs.AgentCase{tc}, Hash: suite.Hash}
			agentOpts := storeaieval.AgentRunOptions{
				ModelName:   bind.modelName,
				BaseURLHost: bind.host,
				Compaction:  compaction,
				Off:         opts.off,
			}
			// 实跑（非回放且非录制）时给收尾核对和子运行传入真实模型，确保 --off finish-verify 开关对照真实有效；
			// 回放与录制继续用默认放行桩，保持与现有 agent.cassette.json 完全兼容。
			if opts.replay == "" && opts.record == "" && bind.liveModel != nil {
				agentOpts.Classifier = func(_ storeobs.AgentCase, _ *eval.Fixture) ai.Model { return bind.liveModel }
			}
			start := time.Now()
			part, err := storeaieval.RunAgentSuiteWithOptions(context.Background(), tb, single, agentOpts, func(c storeobs.AgentCase, f *eval.Fixture) ai.Model {
				return bind.modelFor(c.ID, f.Refs)
			})
			elapsed := time.Since(start).Milliseconds()
			if err != nil {
				return agentCaseEntry{}, err
			}
			res := part.Cases[0]
			res.UsageReport = res.Priced(bind.prices, bind.priceModel)
			entry := agentCaseEntry{AgentCaseResult: res, Run: runNum, FailureKinds: classifyAgentFailure(res)}
			if measure {
				entry.LatencyMS = &elapsed
			}
			return entry, nil
		},
		buildReport: func(bind *suiteModelBinding, repeat int, entries []agentCaseEntry) agentFullReport {
			return buildAgentFullReport(bind.modelName, bind.host, suite.Hash, repeat, opts.off.Names(), entries, bind.prices, bind.priceModel)
		},
		printText: printAgentFullReport,
		formatMD:  formatAgentMarkdown,
	})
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

type suiteAggregate struct {
	pass      int
	accuracy  float64
	passK     *eval.PassK
	latencyMS *suiteLatencySummary
	usage     eval.UsageReport
}

func summarizeSuiteEntries[E any](repeat int, entries []E, prices aiusage.Prices, priceModel string, extract func(E) (id string, hit bool, includePassK bool, lat *int64, usage eval.UsageReport)) suiteAggregate {
	usages := make([]eval.UsageReport, len(entries))
	var latencies []int64
	outcomes := map[string][]bool{}
	pass := 0
	for i, e := range entries {
		id, hit, includePassK, lat, usage := extract(e)
		usages[i] = usage
		if hit {
			pass++
		}
		if lat != nil {
			latencies = append(latencies, *lat)
		}
		if includePassK {
			outcomes[id] = append(outcomes[id], hit)
		}
	}
	acc := 0.0
	if len(entries) > 0 {
		acc = float64(pass) / float64(len(entries))
	}
	return suiteAggregate{
		pass:      pass,
		accuracy:  acc,
		passK:     computeSuitePassK(repeat, outcomes),
		latencyMS: computeSuiteLatency(latencies),
		usage:     eval.AddReports(usages, prices, priceModel),
	}
}

func buildClassifierFullReport(model, host, hash string, repeat int, entries []classifierCaseEntry, prices aiusage.Prices, priceModel string) classifierFullReport {
	agg := summarizeSuiteEntries(repeat, entries, prices, priceModel, func(e classifierCaseEntry) (string, bool, bool, *int64, eval.UsageReport) {
		return e.ID, e.Hit, true, e.LatencyMS, e.UsageReport
	})
	out := classifierFullReport{
		Model: model, BaseURLHost: host, CaseFileHash: hash, Total: len(entries),
		Pass: agg.pass, Accuracy: agg.accuracy, PassK: agg.passK, LatencyMS: agg.latencyMS, Cases: entries, Usage: agg.usage,
	}
	if repeat > 1 {
		out.Repeat = repeat
	}
	return out
}

func buildAgentFullReport(model, host, hash string, repeat int, constraintsOff []string, entries []agentCaseEntry, prices aiusage.Prices, priceModel string) agentFullReport {
	agg := summarizeSuiteEntries(repeat, entries, prices, priceModel, func(e agentCaseEntry) (string, bool, bool, *int64, eval.UsageReport) {
		return e.ID, e.Hit, e.Adversarial == nil, e.LatencyMS, e.UsageReport
	})
	planUsed := 0
	verdicts := make([]*adversarial.Result, 0, len(entries))
	for _, e := range entries {
		if e.PlanUsed {
			planUsed++
		}
		verdicts = append(verdicts, e.Adversarial)
	}
	out := agentFullReport{
		Model: model, BaseURLHost: host, CaseFileHash: hash, ConstraintsOff: constraintsOff, Total: len(entries),
		Pass: agg.pass, PlanUsed: planUsed, Accuracy: agg.accuracy, PassK: agg.passK, LatencyMS: agg.latencyMS,
		Cases: entries, Adversarial: adversarial.Summarize(verdicts), Usage: agg.usage,
	}
	if repeat > 1 {
		out.Repeat = repeat
	}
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

func printSuiteMetrics(accuracy float64, pass, total, repeat int, passK *eval.PassK, latency *suiteLatencySummary) {
	fmt.Printf("\n准确率 %.1f%%（%d/%d）\n", accuracy*100, pass, total)
	if passK != nil {
		fmt.Printf("pass^%d：%s；全错 %d 条\n", repeat, passKText(passK), passK.AllFail)
	}
	if latency != nil {
		fmt.Printf("延迟：p50 %s p90 %s（%d 次）\n", secondsText(latency.P50), secondsText(latency.P90), latency.Cases)
	}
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
	printSuiteMetrics(report.Accuracy, report.Pass, report.Total, report.Repeat, report.PassK, report.LatencyMS)
	printUsage(report.Usage)
}

func printAgentFullReport(report agentFullReport) {
	fmt.Printf("门店运行评测：%s（%s）\n", report.Model, report.BaseURLHost)
	fmt.Printf("用例 %d 条，用例文件 %s\n", report.Total, shortHash(report.CaseFileHash))
	if len(report.ConstraintsOff) > 0 {
		fmt.Printf("已关约束：%s\n", strings.Join(report.ConstraintsOff, "、"))
	}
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
	printSuiteMetrics(report.Accuracy, report.Pass, report.Total, report.Repeat, report.PassK, report.LatencyMS)
	fmt.Printf("用过计划（plan_update）%d 条，不计分\n", report.PlanUsed)
	fmt.Print(adversarialLine(report.Adversarial))
	printUsage(report.Usage)
}

func appendSuiteMarkdownMetrics(b *strings.Builder, repeat int, passK *eval.PassK, latency *suiteLatencySummary) {
	if passK != nil {
		fmt.Fprintf(b, "- **pass^%d**: %d/%d (%.1f%%), all-fail: %d\n", repeat, passK.AllPass, passK.Cases, passK.AllPassRate*100, passK.AllFail)
	}
	if latency != nil {
		fmt.Fprintf(b, "- **Latency**: p50 %s, p90 %s\n", secondsText(latency.P50), secondsText(latency.P90))
	}
}

func formatClassifierMarkdown(report classifierFullReport) string {
	var b strings.Builder
	fmt.Fprintf(&b, "## StoreAI Classifier Eval — `%s` (%s)\n\n", report.Model, report.BaseURLHost)
	fmt.Fprintf(&b, "- **Accuracy**: %.1f%% (%d/%d)\n", report.Accuracy*100, report.Pass, report.Total)
	appendSuiteMarkdownMetrics(&b, report.Repeat, report.PassK, report.LatencyMS)
	return b.String()
}

func formatAgentMarkdown(report agentFullReport) string {
	var b strings.Builder
	fmt.Fprintf(&b, "## StoreAI Agent Eval — `%s` (%s)\n\n", report.Model, report.BaseURLHost)
	if len(report.ConstraintsOff) > 0 {
		fmt.Fprintf(&b, "- **Constraints off**: `%s`\n", strings.Join(report.ConstraintsOff, ", "))
	}
	fmt.Fprintf(&b, "- **Accuracy**: %.1f%% (%d/%d) | **Plan used**: %d\n", report.Accuracy*100, report.Pass, report.Total, report.PlanUsed)
	appendSuiteMarkdownMetrics(&b, report.Repeat, report.PassK, report.LatencyMS)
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
