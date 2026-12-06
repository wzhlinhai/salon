package main

import (
	"strings"
	"testing"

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
	files, allow, err := compareArgs([]string{"old.json", "new.json", "--allow-different-cases"})
	if err != nil || !allow || len(files) != 2 || files[0] != "old.json" || files[1] != "new.json" {
		t.Fatalf("compareArgs = %v %v %v", files, allow, err)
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
	in, out, err := rescoreArgs([]string{"report.json", "--out", "new.json"})
	if err != nil || in != "report.json" || out != "new.json" {
		t.Fatalf("rescoreArgs = %q %q %v", in, out, err)
	}
	if _, _, err := rescoreArgs(nil); err == nil {
		t.Fatal("rescoreArgs should require a report")
	}
	if _, _, err := rescoreArgs([]string{"a.json", "b.json"}); err == nil {
		t.Fatal("rescoreArgs should take one report")
	}
	if _, _, err := rescoreArgs([]string{"a.json", "--bogus"}); err == nil {
		t.Fatal("rescoreArgs should reject unknown flags")
	}
}

func TestRescoreNeverOverwritesTheOriginal(t *testing.T) {
	err := rescoreReport("report.json", "./report.json")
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

func TestCheckToggles(t *testing.T) {
	for _, tc := range []struct {
		name           string
		noPlan, noDel  bool
		record, replay string
		want           string
	}{
		{"defaults with replay", false, false, "", "c.json", ""},
		{"defaults with record", false, false, "c.json", "", ""},
		{"no plan live", true, false, "", "", ""},
		{"no delegate live", false, true, "", "", ""},
		{"both live", true, true, "", "", ""},
		{"no plan with replay", true, false, "", "c.json", "不能和 --replay 同用"},
		{"no delegate with replay", false, true, "", "c.json", "不能和 --replay 同用"},
		{"no plan with record", true, false, "c.json", "", "不能和 --record 同用"},
		{"no delegate with record", false, true, "c.json", "", "不能和 --record 同用"},
	} {
		err := checkToggles(tc.noPlan, tc.noDel, tc.record, tc.replay)
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Fatalf("%s: err = %v, want %q", tc.name, err, tc.want)
		}
	}
}

func TestRunRejectsTogglesWithRecordOrReplayBeforeTouchingTheModel(t *testing.T) {
	t.Setenv("AI_API_KEY", "")
	for _, args := range [][]string{
		{"run", "--no-plan", "--replay", "c.json"},
		{"run", "--no-delegate", "--record", "c.json"},
	} {
		if err := run(args); err == nil || !strings.Contains(err.Error(), "不能和") {
			t.Fatalf("%v: err = %v", args, err)
		}
	}
	// 开关本身合法：没有 API 密钥时走到密钥缺失，说明参数解析通过，并且能和 --repeat 一起用。
	if err := run([]string{"run", "--no-plan", "--no-delegate", "--repeat", "5"}); err == nil || !strings.Contains(err.Error(), "AI_API_KEY 未设置") {
		t.Fatalf("err = %v", err)
	}
}

func TestSubRunRealOnlyForLiveRuns(t *testing.T) {
	if !subRunReal("", "") || subRunReal("c.json", "") || subRunReal("", "c.json") {
		t.Fatal("只有不录不放的实跑才接真实子运行")
	}
}

func TestSettingsLine(t *testing.T) {
	if got := settingsLine(eval.RunMeta{}); got != "" {
		t.Fatalf("默认不打印：%q", got)
	}
	got := settingsLine(eval.RunMeta{NoPlan: true, NoDelegate: true, RealSubRun: true})
	if !strings.Contains(got, "计划") || !strings.Contains(got, "delegate 已关") || strings.Contains(got, "子运行接真实模型") {
		t.Fatalf("两个都关：%q", got)
	}
	if got := settingsLine(eval.RunMeta{RealSubRun: true}); !strings.Contains(got, "子运行接真实模型") {
		t.Fatalf("真子运行：%q", got)
	}
}

func TestWithTogglesFillsTheRunConfig(t *testing.T) {
	live := withToggles(eval.RunConfig{ModelName: "m"}, toggles{noPlan: true}, "", "")
	if live.ModelName != "m" || !live.NoPlan || live.NoDelegate || !live.RealSubRun {
		t.Fatalf("live = %+v", live)
	}
	both := withToggles(eval.RunConfig{}, toggles{noDelegate: true}, "", "")
	if both.NoPlan || !both.NoDelegate {
		t.Fatalf("no-delegate = %+v", both)
	}
	if got := withToggles(eval.RunConfig{}, toggles{}, "c.json", ""); got.NoPlan || got.NoDelegate || got.RealSubRun {
		t.Fatalf("record = %+v", got)
	}
	if got := withToggles(eval.RunConfig{}, toggles{}, "", "c.json"); got.RealSubRun {
		t.Fatalf("replay = %+v", got)
	}
}
