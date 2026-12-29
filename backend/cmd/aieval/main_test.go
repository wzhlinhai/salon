package main

import (
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ai/eval"
)

func TestRunRequiresAPIKey(t *testing.T) {
	t.Setenv("AI_API_KEY", "")
	err := run([]string{"run"})
	if err == nil || !strings.Contains(err.Error(), "AI_API_KEY 未设置") {
		t.Fatalf("err = %v", err)
	}
}

func TestHostOnly(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"https://api.deepseek.com/v1", "api.deepseek.com"},
		{"api.deepseek.com", "api.deepseek.com"},
		{"api.example.com/v1", "api.example.com"},
		{"http://127.0.0.1:8080/chat", "127.0.0.1:8080"},
		{"https://example.com:8443/v1/chat?key=value", "example.com:8443"},
	} {
		if got := hostOnly(tc.in); got != tc.want {
			t.Fatalf("hostOnly(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestReplayAndCompareArgs(t *testing.T) {
	cassette, out, err := replayArgs([]string{"case.json", "--out", "report.json"})
	if err != nil || cassette != "case.json" || out != "report.json" {
		t.Fatalf("replayArgs = %q %q %v", cassette, out, err)
	}
	files, opts, err := compareArgs([]string{"old.json", "new.json", "--allow-different-cases", "--noise", "n.json"})
	if err != nil || !opts.allowDifferent || opts.noisePath != "n.json" || len(files) != 2 || files[0] != "old.json" || files[1] != "new.json" {
		t.Fatalf("compareArgs = %v %v %v", files, opts, err)
	}
	if _, _, err := replayArgs(nil); err == nil {
		t.Fatal("replayArgs should require a cassette")
	}
	if _, _, err := compareArgs([]string{"one.json"}); err == nil {
		t.Fatal("compareArgs should require two reports")
	}
}

func TestCleanupErrorsNonZero(t *testing.T) {
	tb := eval.NewCLITB()
	tb.Error("cleanup boom")
	err := checkCleanup(tb)
	if err == nil || !strings.Contains(err.Error(), "cleanup boom") || !strings.Contains(err.Error(), "清理失败") {
		t.Fatalf("err = %v", err)
	}
}

func TestClassifierAndAgentRequireAPIKey(t *testing.T) {
	t.Setenv("AI_API_KEY", "")
	for _, suite := range []string{"classifier", "agent"} {
		err := run([]string{suite})
		if err == nil || !strings.Contains(err.Error(), "AI_API_KEY 未设置") {
			t.Fatalf("%s err = %v", suite, err)
		}
	}
}

func TestSuiteOptionsRejectRecordAndReplay(t *testing.T) {
	if _, err := parseSuiteOptions("classifier", []string{"--record", "a.json", "--replay", "b.json"}); err == nil {
		t.Fatal("record and replay should be mutually exclusive")
	}
	opts, err := parseSuiteOptions("agent", []string{"--out", "report.json", "--record", "cassette.json"})
	if err != nil || opts.out != "report.json" || opts.record != "cassette.json" {
		t.Fatalf("opts = %+v err=%v", opts, err)
	}
}

func TestLatencyLine(t *testing.T) {
	if got := latencyLine(nil); got != "延迟：—" {
		t.Fatalf("nil = %q", got)
	}
	full := &eval.LatencyReport{
		FirstReplyMS: &eval.Percentiles{P50: 1500, P90: 4200, Cases: 3},
		TotalMS:      &eval.Percentiles{P50: 8000, P90: 21000, Cases: 3},
		ModelCalls:   &eval.Percentiles{P50: 2, P90: 5, Cases: 3},
	}
	if got, want := latencyLine(full), "延迟：首个回复 p50 1.5s p90 4.2s  总时长 p50 8.0s p90 21.0s  模型调用 p50 2 p90 5"; got != want {
		t.Fatalf("full = %q, want %q", got, want)
	}
	replay := &eval.LatencyReport{ModelCalls: &eval.Percentiles{P50: 2, P90: 5, Cases: 3}}
	if got, want := latencyLine(replay), "延迟：首个回复 —  总时长 —  模型调用 p50 2 p90 5"; got != want {
		t.Fatalf("replay = %q, want %q", got, want)
	}
}

func TestTimedOnlyForLiveRuns(t *testing.T) {
	if !timed("") {
		t.Fatal("a live run must measure latency")
	}
	if timed("cassette.json") {
		t.Fatal("a replay has no real latency and must not be timed")
	}
}

func TestRescoreArgs(t *testing.T) {
	in, out, suite, err := rescoreArgs([]string{"report.json", "--out", "new.json"})
	if err != nil || in != "report.json" || out != "new.json" || suite != "default" {
		t.Fatalf("rescoreArgs = %q %q %q %v", in, out, suite, err)
	}
	if _, _, _, err := rescoreArgs(nil); err == nil {
		t.Fatal("rescoreArgs should require a report")
	}
	if _, _, _, err := rescoreArgs([]string{"a.json", "b.json"}); err == nil {
		t.Fatal("rescoreArgs should take one report")
	}
	if _, _, _, err := rescoreArgs([]string{"a.json", "--bogus"}); err == nil {
		t.Fatal("rescoreArgs should reject unknown flags")
	}
}

func TestRescoreNeverOverwritesTheOriginal(t *testing.T) {
	err := rescoreReport("report.json", "./report.json", "default")
	if err == nil || !strings.Contains(err.Error(), "不能覆盖原报告") {
		t.Fatalf("err = %v", err)
	}
}

func TestCheckRepeat(t *testing.T) {
	for _, tc := range []struct {
		name           string
		repeat         int
		record, replay string
		want           string
	}{
		{"default", 1, "", "", ""},
		{"several", 3, "", "", ""},
		{"largest", maxRepeat, "", "", ""},
		{"one with replay", 1, "", "c.json", ""},
		{"one with record", 1, "c.json", "", ""},
		{"zero", 0, "", "", "--repeat 必须是 1 到"},
		{"negative", -2, "", "", "--repeat 必须是 1 到"},
		{"too many", maxRepeat + 1, "", "", "--repeat 必须是 1 到"},
		{"replay is deterministic", 2, "", "c.json", "--replay 是确定性的"},
		{"record records once", 2, "c.json", "", "--record 只录一次"},
	} {
		err := checkRepeat(tc.repeat, tc.record, tc.replay)
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Fatalf("%s: err = %v, want %q", tc.name, err, tc.want)
		}
	}
}

func TestRunRejectsBadRepeatBeforeTouchingTheModel(t *testing.T) {
	t.Setenv("AI_API_KEY", "")
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"run", "--repeat", "0"}, "--repeat 必须是 1 到"},
		{[]string{"run", "--repeat", "-1"}, "--repeat 必须是 1 到"},
		{[]string{"run", "--repeat", "abc"}, "invalid value"},
		{[]string{"run", "--repeat", "2", "--replay", "c.json"}, "--replay 是确定性的"},
		{[]string{"run", "--repeat", "2", "--record", "c.json"}, "--record 只录一次"},
	} {
		err := run(tc.args)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%v: err = %v, want %q", tc.args, err, tc.want)
		}
	}
	// 默认（不写 --repeat）仍走原来的路径：没有 API 密钥时报密钥缺失。
	if err := run([]string{"run"}); err == nil || !strings.Contains(err.Error(), "AI_API_KEY 未设置") {
		t.Fatalf("default err = %v", err)
	}
}

func TestRepeatEstimateAndRunsText(t *testing.T) {
	got := repeatEstimate(55, 3)
	for _, want := range []string{"165 次", "55 条用例 × 3 次", "每次最长 120 秒", "330 分钟", "3 倍"} {
		if !strings.Contains(got, want) {
			t.Fatalf("estimate %q lacks %q", got, want)
		}
	}
	if got := runsText(1, 1, 1, 0, false); got != "" {
		t.Fatalf("single vs single = %q", got)
	}
	if got := runsText(3, 1, 3, 3, false); got != "  通过 1/3 → 3/3" {
		t.Fatalf("multi = %q", got)
	}
	if got := runsText(1, 1, 3, 0, true); !strings.Contains(got, "单次结果，分不清波动") || !strings.Contains(got, "1/1 → 0/3") {
		t.Fatalf("single vs multi = %q", got)
	}
}

func offNames(t *testing.T, names ...string) ai.ConstraintsOff {
	t.Helper()
	off, err := ai.NewConstraintsOff(names)
	if err != nil {
		t.Fatal(err)
	}
	return off
}

func TestParseOffMergesTheListAndTheCompatFlags(t *testing.T) {
	for _, tc := range []struct {
		name, list     string
		noPlan         bool
		want           []string
		wantErrContain string
	}{
		{"default", "", false, nil, ""},
		{"list", "skills,loop-guard", false, []string{"loop-guard", "skills"}, ""},
		{"compat flag", "", true, []string{"plan"}, ""},
		{"list and compat overlap", "plan, number-bounce", true, []string{"number-bounce", "plan"}, ""},
		{"unknown name", "plan,nope", false, nil, "未知的约束名"},
		{"business rule has no switch", "budget", false, nil, "未知的约束名"},
		{"delegate is no longer a switch (#567)", "delegate", false, nil, "未知的约束名"},
		{"agent-only constraint rejected for chat", "finish-verify", false, nil, "aieval agent --off"},
	} {
		off, err := parseOff(tc.list, tc.noPlan)
		if tc.wantErrContain != "" {
			if err == nil || !strings.Contains(err.Error(), tc.wantErrContain) || !strings.Contains(err.Error(), "--off") {
				t.Fatalf("%s: err = %v", tc.name, err)
			}
			continue
		}
		if err != nil || !slices.Equal(off.Names(), tc.want) {
			t.Fatalf("%s: names = %v, err = %v, want %v", tc.name, off.Names(), err, tc.want)
		}
	}
}

func TestCheckToggles(t *testing.T) {
	for _, tc := range []struct {
		name           string
		off            ai.ConstraintsOff
		record, replay string
		want           string
	}{
		{"defaults with replay", nil, "", "c.json", ""},
		{"defaults with record", nil, "c.json", "", ""},
		{"plan live", offNames(t, "plan"), "", "", ""},
		{"several live", offNames(t, "plan", "howto", "skills"), "", "", ""},
		{"loop-guard with replay", offNames(t, "loop-guard"), "", "c.json", "不能和 --replay 同用"},
		{"number-bounce with record", offNames(t, "number-bounce"), "c.json", "", "不能和 --record 同用"},
		{"plan with replay", offNames(t, "plan"), "", "c.json", "不能和 --replay 同用"},
		{"tool-trim with record", offNames(t, "tool-trim"), "c.json", "", "不能和 --record 同用"},
	} {
		err := checkToggles(tc.off, tc.record, tc.replay)
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Fatalf("%s: err = %v, want %q", tc.name, err, tc.want)
		}
	}
}

func TestRunRejectsTogglesWithRecordOrReplayBeforeTouchingTheModel(t *testing.T) {
	t.Setenv("AI_API_KEY", "")
	for _, args := range [][]string{
		{"run", "--no-plan", "--replay", "c.json"},
		{"run", "--off", "tool-trim", "--record", "c.json"},
		{"run", "--off", "skills", "--replay", "c.json"},
		{"run", "--off", "loop-guard,number-bounce", "--record", "c.json"},
	} {
		if err := run(args); err == nil || !strings.Contains(err.Error(), "不能和") {
			t.Fatalf("%v: err = %v", args, err)
		}
	}
	// 名字写错在碰模型之前就报错。
	if err := run([]string{"run", "--off", "plann"}); err == nil || !strings.Contains(err.Error(), "未知的约束名") {
		t.Fatalf("unknown name: err = %v", err)
	}
	// --no-delegate 和 --off delegate 在 #567 删掉了：不认识的开关，不是静默忽略。
	if err := run([]string{"run", "--no-delegate"}); err == nil || !strings.Contains(err.Error(), "no-delegate") {
		t.Fatalf("--no-delegate: err = %v", err)
	}
	if err := run([]string{"run", "--off", "delegate"}); err == nil || !strings.Contains(err.Error(), "未知的约束名") {
		t.Fatalf("--off delegate: err = %v", err)
	}
	// 仅后台运行的约束不能传给员工对话评测，在碰模型之前报错并提示改用 aieval agent --off。
	if err := run([]string{"run", "--off", "finish-verify"}); err == nil || !strings.Contains(err.Error(), "aieval agent --off") {
		t.Fatalf("--off finish-verify: err = %v", err)
	}
	// 开关本身合法：没有 API 密钥时走到密钥缺失，说明参数解析通过，并且能和 --repeat 一起用。
	for _, args := range [][]string{
		{"run", "--no-plan", "--repeat", "5"},
		{"run", "--off", "plan,howto,skills,number-bounce,loop-guard", "--repeat", "5"},
	} {
		if err := run(args); err == nil || !strings.Contains(err.Error(), "AI_API_KEY 未设置") {
			t.Fatalf("%v: err = %v", args, err)
		}
	}
}

func TestSettingsLine(t *testing.T) {
	if got := settingsLine(eval.RunMeta{}); got != "" {
		t.Fatalf("默认不打印：%q", got)
	}
	if got := settingsLine(eval.RunMeta{ConstraintsOff: []string{"plan", "skills"}}); !strings.Contains(got, "plan、skills") {
		t.Fatalf("两个都关：%q", got)
	}
}

func TestWithTogglesFillsTheRunConfig(t *testing.T) {
	got := withToggles(eval.RunConfig{ModelName: "m"}, toggles{off: offNames(t, "plan", "skills")})
	if got.ModelName != "m" || !got.Off.Has("plan") || !got.Off.Has("skills") || got.Off.Has("howto") {
		t.Fatalf("got = %+v", got)
	}
	if got := withToggles(eval.RunConfig{}, toggles{}); len(got.Off.Names()) != 0 {
		t.Fatalf("defaults = %+v", got)
	}
}

// captureStdout 返回 fn 打印到标准输出的内容。
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	saved := os.Stdout
	os.Stdout = write
	fn()
	os.Stdout = saved
	_ = write.Close()
	out, err := io.ReadAll(read)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func TestPrintPassK(t *testing.T) {
	summary := &eval.RepeatSummary{Repeat: 5, PassK: &eval.PassK{Cases: 3, AllPass: 1, AllPassRate: 1.0 / 3, AllFail: 1},
		PassKByCategory: map[string]eval.PassK{"read": {Cases: 2, AllPass: 1, AllPassRate: 0.5}, "draft": {Cases: 1, AllFail: 1}}}
	out := captureStdout(t, func() { printRepeat(summary) })
	for _, want := range []string{"pass^5（5 次全对）：1/3（33.3%）", "5 次全错 1 条", "draft", "0/1（0.0%）；全错 1 条", "read"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in\n%s", want, out)
		}
	}
	// 旧报告没有 pass^N：不打印这一块。
	if out := captureStdout(t, func() { printRepeat(&eval.RepeatSummary{Repeat: 5}) }); strings.Contains(out, "pass^") {
		t.Fatalf("old summary printed pass^N:\n%s", out)
	}
}

func TestPrintPassKComparisonShowsDashForOldReports(t *testing.T) {
	now := &eval.PassK{Cases: 3, AllPass: 2, AllPassRate: 2.0 / 3}
	out := captureStdout(t, func() {
		printPassKComparison(&eval.PassKComparison{OldRepeat: 5, NewRepeat: 5, New: now,
			ByCategory: []eval.PassKCategory{{Category: "read", New: now}}})
	})
	if !strings.Contains(out, "总体") || !strings.Contains(out, "— → 2/3（66.7%）") || strings.Contains(out, "由全对变为不全对") {
		t.Fatalf("output:\n%s", out)
	}
	both := captureStdout(t, func() {
		printPassKComparison(&eval.PassKComparison{OldRepeat: 5, NewRepeat: 3, Old: now, New: now, Broke: []string{"case-x"}})
	})
	for _, want := range []string{"重复次数不同", "由全对变为不全对（1）：case-x", "由不全对变为全对（0）：无"} {
		if !strings.Contains(both, want) {
			t.Fatalf("missing %q in\n%s", want, both)
		}
	}
	if captureStdout(t, func() { printPassKComparison(nil) }) != "" {
		t.Fatal("no comparison, no output")
	}
}

func TestRescoreArgsAndGoldenSuite(t *testing.T) {
	in, out, suite, err := rescoreArgs([]string{"report.json"})
	if err != nil || in != "report.json" || out != "" || suite != "default" {
		t.Fatalf("default args: in=%q out=%q suite=%q err=%v", in, out, suite, err)
	}
	in, out, suite, err = rescoreArgs([]string{"report.json", "--suite", "golden", "--out", "new.json"})
	if err != nil || in != "report.json" || out != "new.json" || suite != "golden" {
		t.Fatalf("golden args: in=%q out=%q suite=%q err=%v", in, out, suite, err)
	}
	in, out, suite, err = rescoreArgs([]string{"--suite=golden", "report.json", "--out=new.json"})
	if err != nil || in != "report.json" || out != "new.json" || suite != "golden" {
		t.Fatalf("equals args: in=%q out=%q suite=%q err=%v", in, out, suite, err)
	}
	if _, _, _, err := rescoreArgs([]string{"report.json", "--suite"}); err == nil {
		t.Fatal("missing --suite value must fail")
	}
	if _, _, _, err := rescoreArgs([]string{"report.json", "--unknown"}); err == nil {
		t.Fatal("unknown flag must fail")
	}

	// 端到端验证 golden 报告重打分：新评分器必须拦截带 UnverifiedMarker 的旧报告回答并输出新报告。
	goldenSuite, err := eval.LoadGoldenSuite()
	if err != nil {
		t.Fatal(err)
	}
	first := goldenSuite.Cases[0]
	dir := t.TempDir()
	inPath := filepath.Join(dir, "in.json")
	outPath := filepath.Join(dir, "out.json")
	old := eval.Report{
		Run: eval.RunMeta{CaseFileHash: goldenSuite.Hash, CaseCount: 1},
		Cases: []eval.CaseResult{{
			ID: first.ID, Category: first.Category, Role: first.Role,
			Reply:         "今天实收 88 元。\n\n" + ai.UnverifiedMarker + "88",
			ToolSelection: true, Arguments: true, Answer: true, ToolsOK: true, Overall: true,
		}},
	}
	if err := writeJSON(inPath, old); err != nil {
		t.Fatal(err)
	}
	if err := rescoreReport(inPath, outPath, "golden"); err != nil {
		t.Fatalf("rescoreReport golden failed: %v", err)
	}
	var rescored eval.Report
	if err := readJSON(outPath, &rescored); err != nil {
		t.Fatal(err)
	}
	if len(rescored.Cases) != 1 || rescored.Cases[0].Answer || rescored.Cases[0].Overall {
		t.Fatalf("expected golden rescore to fail unverified marker, got %+v", rescored.Cases)
	}
}
