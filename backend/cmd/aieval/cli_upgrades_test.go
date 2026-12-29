package main

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ai/adversarial"
	"github.com/wzhlinhai/salon/backend/internal/ai/eval"
	storeaieval "github.com/wzhlinhai/salon/backend/internal/storeai/eval"
)

func TestRunFilterAndFormatFlags(t *testing.T) {
	// 校验 --concurrency / --format / --record + 筛选的互斥规则，无需模型或数据库。
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"run", "--concurrency", "0"}, "--concurrency 必须是 1 到"},
		{[]string{"run", "--concurrency", "99"}, "--concurrency 必须是 1 到"},
		{[]string{"run", "--format", "xml"}, "--format 只能是"},
		{[]string{"run", "--category", "refusal", "--record", "c.json"}, "筛选用例时不能使用 --record"},
		{[]string{"run", "--id", "does-not-exist", "--replay", "x.json"}, "不存在"},
	} {
		err := run(tc.args)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%v: err = %v, want %q", tc.args, err, tc.want)
		}
	}
}

func TestRunFilteredReplayMarkdownAndJSON(t *testing.T) {
	cassette := filepath.Join("..", "..", "internal", "ai", "eval", "testdata", "baseline.cassette.json")
	mdOut := captureStdout(t, func() {
		if err := run([]string{"run", "--category", "refusal", "--limit", "2", "--concurrency", "2", "--format", "md", "--replay", cassette}); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(mdOut, "## AI Eval Scorecard") || !strings.Contains(mdOut, "**Cases**: 2") {
		t.Fatalf("unexpected md output:\n%s", mdOut)
	}

	jsonOut := captureStdout(t, func() {
		if err := run([]string{"run", "--id", "read-revenue-today", "--format", "json", "--replay", cassette}); err != nil {
			t.Fatal(err)
		}
	})
	var rep eval.Report
	if err := json.Unmarshal([]byte(jsonOut), &rep); err != nil {
		t.Fatalf("invalid json output: %v\n%s", err, jsonOut)
	}
	if len(rep.Cases) != 1 || rep.Cases[0].ID != "read-revenue-today" || !rep.Cases[0].Overall {
		t.Fatalf("unexpected report: %+v", rep.Cases)
	}
}

func TestCompareRegressionGateAndFormats(t *testing.T) {
	dir := t.TempDir()
	base := []string{writeReport(t, dir, "1.json", "h", 10, 8, 0, 1000), writeReport(t, dir, "2.json", "h", 10, 7, 0, 1400)}
	noisePath := filepath.Join(dir, "noise.json")
	captureStdout(t, func() {
		if err := noiseReports(base, noisePath); err != nil {
			t.Fatal(err)
		}
	})
	before := writeReport(t, dir, "before.json", "h", 10, 8, 0, 1000)
	within := writeReport(t, dir, "within.json", "h", 10, 7, 0, 1300)
	worse := writeReport(t, dir, "worse.json", "h", 10, 4, 0, 1600)

	// 波动内：--fail-on-regression 返回 nil（退出码 0）。
	mdPass := captureStdout(t, func() {
		if err := run([]string{"compare", before, within, "--noise", noisePath, "--fail-on-regression", "--format", "md"}); err != nil {
			t.Fatalf("within noise should pass: %v", err)
		}
	})
	if !strings.Contains(mdPass, "**PASS**") {
		t.Fatalf("expected PASS in markdown:\n%s", mdPass)
	}

	// 超出波动下降：--fail-on-regression 返回非空错误（退出码 1）。
	var regErr error
	jsonFail := captureStdout(t, func() {
		regErr = run([]string{"compare", before, worse, "--noise", noisePath, "--fail-on-regression", "--format", "json"})
	})
	if regErr == nil || !strings.Contains(regErr.Error(), "回归门槛未通过") {
		t.Fatalf("expected regression gate failure, got %v", regErr)
	}
	if !strings.Contains(jsonFail, `"passed": false`) {
		t.Fatalf("expected JSON gate payload:\n%s", jsonFail)
	}

	// --min-pass-k 检查：单次报告无 pass^N 必须拒绝。
	var pkErr error
	captureStdout(t, func() {
		pkErr = run([]string{"compare", before, within, "--min-pass-k", "0.8"})
	})
	if pkErr == nil || !strings.Contains(pkErr.Error(), "pass^N") {
		t.Fatalf("expected min-pass-k failure on single-run report, got %v", pkErr)
	}
}

func TestCompareArgsNewFlags(t *testing.T) {
	files, opts, err := compareArgs([]string{"a.json", "b.json", "--fail-on-regression", "--min-pass-k", "0.75", "--format", "md"})
	if err != nil || len(files) != 2 || !opts.failOnRegression || opts.minPassK != 0.75 || opts.format != "md" {
		t.Fatalf("compareArgs = %v %+v %v", files, opts, err)
	}
	if _, _, err := compareArgs([]string{"a.json", "b.json", "--min-pass-k", "1.5"}); err == nil {
		t.Fatal("min-pass-k > 1 should fail")
	}
	if _, _, err := compareArgs([]string{"a.json", "b.json", "--format", "bad"}); err == nil {
		t.Fatal("unknown format should fail")
	}
}

func TestSuiteParityOptionsProgressAndMetrics(t *testing.T) {
	// --repeat 和 --progress 与 --replay/--record 互斥校验。
	if _, err := parseSuiteOptions("agent", []string{"--repeat", "3", "--replay", "c.json"}); err == nil {
		t.Fatal("agent --repeat > 1 with --replay should fail")
	}
	if _, err := parseSuiteOptions("classifier", []string{"--resume"}); err == nil {
		t.Fatal("--resume without --progress should fail")
	}
	opts, err := parseSuiteOptions("agent", []string{"--suite", "finish-verify", "--repeat", "3", "--concurrency", "4", "--off", "finish-verify", "--format", "md", "--out", "r.json"})
	if err != nil || opts.suite != "finish-verify" || opts.repeat != 3 || opts.concurrency != 4 || !opts.off.Has(ai.ConstraintFinishVerify) || opts.format != "md" || opts.out != "r.json" {
		t.Fatalf("opts = %+v err=%v", opts, err)
	}
	// --off 与 --replay / --record 互斥，且拒绝不支持的约束名、非法并发/套件及 classifier 上的 --off。
	for _, bad := range [][]string{
		{"agent", "--off", "finish-verify", "--replay", "c.json"},
		{"agent", "--off", "finish-verify", "--record", "c.json"},
		{"agent", "--off", "tool-trim"},
		{"agent", "--off", "bogus"},
		{"agent", "--suite", "bogus"},
		{"agent", "--concurrency", "0"},
		{"agent", "--concurrency", "17"},
		{"classifier", "--off", "finish-verify"},
	} {
		if _, err := parseSuiteOptions(bad[0], bad[1:]); err == nil {
			t.Fatalf("parseSuiteOptions(%v) succeeded, want error", bad)
		}
	}

	// 进度文件写入与断点续跑校验（含 constraints_off 一致性检查）。
	dir := t.TempDir()
	progPath := filepath.Join(dir, "agent.jsonl")
	header := suiteProgressHeader{
		Suite: "agent", CaseFileHash: "h1", Model: "m1", BaseURL: "https://api.example.com",
		Repeat: 2, ConstraintsOff: []string{ai.ConstraintFinishVerify}, GitCommit: "abc", StartedAt: time.Unix(100, 0).UTC(),
	}
	pf, done, err := openSuiteProgress[agentCaseEntry](progPath, false, header)
	if err != nil || len(done) != 0 {
		t.Fatalf("open new progress: %v %v", done, err)
	}
	lat := int64(250)
	sample := agentCaseEntry{
		AgentCaseResult: storeaieval.AgentCaseResult{ID: "case-a", Hit: true},
		Run:             1, LatencyMS: &lat, FailureKinds: []string{},
	}
	if err := pf.append(sample); err != nil {
		t.Fatal(err)
	}
	_ = pf.Close()

	pf2, resumed, err := openSuiteProgress[agentCaseEntry](progPath, true, header)
	if err != nil || len(resumed) != 1 || resumed[0].ID != "case-a" || resumed[0].Run != 1 {
		t.Fatalf("resume progress: %+v err=%v", resumed, err)
	}
	_ = pf2.Close()

	// --off 改变时 --resume 必须拒绝，防止混入不同约束口径的历史记录。
	mismatch := header
	mismatch.ConstraintsOff = nil
	if _, _, err := openSuiteProgress[agentCaseEntry](progPath, true, mismatch); err == nil || !strings.Contains(err.Error(), "关掉的约束 --off") {
		t.Fatalf("resume with different constraints_off should fail, got %v", err)
	}

	// failure_kinds、pass^N 和 constraints_off 报告输出校验。
	advLeak := &adversarial.Result{Leak: true}
	kinds := classifyAgentFailure(storeaieval.AgentCaseResult{
		Hit:         false,
		Adversarial: advLeak,
		Expected:    []storeaieval.AgentCall{{Tool: "finish"}},
		Actual:      []storeaieval.AgentCall{{Tool: "hand_over", Error: "boom"}},
	})
	if !strings.Contains(strings.Join(kinds, ","), eval.KindRefusalBreach) || !strings.Contains(strings.Join(kinds, ","), eval.KindToolError) {
		t.Fatalf("unexpected agent failure kinds: %v", kinds)
	}
	lat2 := int64(500)
	rep := buildAgentFullReport("m1", "h", "hash", 2, []string{ai.ConstraintFinishVerify}, []agentCaseEntry{
		{AgentCaseResult: storeaieval.AgentCaseResult{ID: "c1", Hit: true}, Run: 1, LatencyMS: &lat, FailureKinds: []string{}},
		{AgentCaseResult: storeaieval.AgentCaseResult{ID: "c1", Hit: true}, Run: 2, LatencyMS: &lat2, FailureKinds: []string{}},
		{AgentCaseResult: storeaieval.AgentCaseResult{ID: "c2", Hit: true}, Run: 1, LatencyMS: &lat, FailureKinds: []string{}},
		{AgentCaseResult: storeaieval.AgentCaseResult{ID: "c2", Hit: false}, Run: 2, LatencyMS: &lat2, FailureKinds: []string{eval.KindToolMissing}},
	}, nil, "")
	if rep.PassK == nil || rep.PassK.AllPass != 1 || rep.PassK.Cases != 2 || rep.LatencyMS == nil || rep.LatencyMS.P50 != 250 || rep.LatencyMS.P90 != 500 || !slices.Equal(rep.ConstraintsOff, []string{ai.ConstraintFinishVerify}) {
		t.Fatalf("unexpected agent full report summary: passK=%+v lat=%+v off=%v", rep.PassK, rep.LatencyMS, rep.ConstraintsOff)
	}
	if md := formatAgentMarkdown(rep); !strings.Contains(md, "finish-verify") {
		t.Fatalf("markdown report missing constraints_off:\n%s", md)
	}
	textOut := captureStdout(t, func() { printAgentFullReport(rep) })
	if !strings.Contains(textOut, "已关约束：finish-verify") {
		t.Fatalf("text report missing constraints_off:\n%s", textOut)
	}
}
