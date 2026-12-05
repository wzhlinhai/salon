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
