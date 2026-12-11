package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/ai/eval"
)

// writeReport 写一份手写小报告：total 条单次用例，前 pass 条通过，前 errors 条之后的末尾几条是模型不可用。
func writeReport(t *testing.T, dir, name, hash string, total, pass, errored int, latency int64) string {
	t.Helper()
	var cases []eval.CaseResult
	for i := 0; i < total; i++ {
		ok := i < pass
		lat := latency
		first := latency / 2
		cases = append(cases, eval.CaseResult{ID: fmt.Sprintf("case-%03d", i), FailureKinds: []string{}, Story: "s", Category: "read", ToolSelection: ok, Arguments: ok, ArgumentCallTotal: 1,
			ArgumentCallPass: map[bool]int{true: 1}[ok], Answer: ok, ToolsOK: ok, Overall: ok, LatencyMS: &lat, FirstReplyMS: &first})
	}
	for i := 0; i < errored; i++ {
		c := &cases[total-1-i]
		c.ModelError, c.Overall, c.ToolSelection, c.Answer = true, false, false, false
	}
	report := eval.Report{Run: eval.RunMeta{CaseFileHash: hash, GitCommit: "abc", Timestamp: time.Unix(1, 0).UTC(), Repeat: 1}, Cases: cases,
		Aggregates: eval.Aggregate(cases, false), KnownGaps: eval.Aggregate(cases, true)}
	path := filepath.Join(dir, name)
	if err := writeJSON(path, report); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestNoiseArgs(t *testing.T) {
	files, out, err := noiseArgs([]string{"a.json", "b.json", "c.json", "--out", "n.json"})
	if err != nil || len(files) != 3 || out != "n.json" {
		t.Fatalf("noiseArgs = %v %q %v", files, out, err)
	}
	for _, bad := range [][]string{{"a.json", "--out", "n.json"}, {"a.json", "b.json"}, {"a.json", "b.json", "--bogus"}, {"a.json", "b.json", "--out"}} {
		if _, _, err := noiseArgs(bad); err == nil {
			t.Fatalf("noiseArgs(%v) should fail", bad)
		}
	}
}

func TestNoiseCommandWritesBaselineAndPrintsTable(t *testing.T) {
	dir := t.TempDir()
	files := []string{writeReport(t, dir, "1.json", "h", 10, 8, 0, 1000), writeReport(t, dir, "2.json", "h", 10, 7, 0, 1400)}
	out := filepath.Join(dir, "noise.json")
	printed := captureStdout(t, func() {
		if err := run(append([]string{"noise"}, append(files, "--out", out)...)); err != nil {
			t.Fatal(err)
		}
	})
	for _, want := range []string{"总体通过率", "耗时中位数(ms)", "跨度", "80.0%", "70.0%", "10.0%"} {
		if !strings.Contains(printed, want) {
			t.Fatalf("missing %q in\n%s", want, printed)
		}
	}
	var noise eval.Noise
	raw, err := os.ReadFile(out)
	if err != nil || json.Unmarshal(raw, &noise) != nil || noise.Metrics[eval.MetricOverall].Span != 0.1 || len(noise.Sources) != 2 || noise.Sources[0].Path != files[0] {
		t.Fatalf("noise file = %s (%v)", raw, err)
	}
	other := writeReport(t, dir, "3.json", "different", 10, 8, 0, 1000)
	if err := run([]string{"noise", files[0], other, "--out", filepath.Join(dir, "x.json")}); err == nil || !strings.Contains(err.Error(), "用例文件哈希") {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "x.json")); err == nil {
		t.Fatal("哈希不同不该写出波动文件")
	}
}

func TestCompareWithNoisePrintsVerdictsAndConclusion(t *testing.T) {
	dir := t.TempDir()
	base := []string{writeReport(t, dir, "1.json", "h", 10, 8, 0, 1000), writeReport(t, dir, "2.json", "h", 10, 7, 0, 1400)}
	noisePath := filepath.Join(dir, "noise.json")
	captureStdout(t, func() {
		if err := noiseReports(base, noisePath); err != nil {
			t.Fatal(err)
		}
	})
	before := writeReport(t, dir, "before.json", "h", 10, 8, 0, 1000)
	same := writeReport(t, dir, "same.json", "h", 10, 7, 0, 1300)
	worse := writeReport(t, dir, "worse.json", "h", 10, 5, 0, 1500)
	out := captureStdout(t, func() {
		if err := compareReports(before, same, compareOptions{noisePath: noisePath}); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(out, "波动内") || !strings.Contains(out, "结论：没有超出波动的下降") || strings.Contains(out, "有效次数不足") {
		t.Fatalf("same:\n%s", out)
	}
	out = captureStdout(t, func() {
		if err := compareReports(before, worse, compareOptions{noisePath: noisePath}); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(out, "下降") || !strings.Contains(out, "结论：超出波动的下降：") || !strings.Contains(out[strings.Index(out, "结论"):], "总体通过率") || !strings.Contains(out, "耗时中位数(ms)") {
		t.Fatalf("worse:\n%s", out)
	}
	// 不给 --noise：没有波动判定。
	out = captureStdout(t, func() {
		if err := compareReports(before, worse, compareOptions{}); err != nil {
			t.Fatal(err)
		}
	})
	if strings.Contains(out, "结论") || !strings.Contains(out, "有效 10/10 次（模型不可用 0 次）") {
		t.Fatalf("no noise:\n%s", out)
	}
	// 波动文件的用例哈希不同：报错，加 --allow-different-cases 只提示。
	otherCases := writeReport(t, dir, "other.json", "other", 10, 8, 0, 1000)
	if err := compareReports(otherCases, otherCases, compareOptions{noisePath: noisePath}); err == nil {
		t.Fatal("波动文件哈希不同应报错")
	}
	out = captureStdout(t, func() {
		if err := compareReports(otherCases, otherCases, compareOptions{noisePath: noisePath, allowDifferent: true}); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(out, "注意：波动文件的用例文件哈希") {
		t.Fatalf("allow:\n%s", out)
	}
}

func TestCompareListsModelErrorsAndFlagsInsufficientSide(t *testing.T) {
	dir := t.TempDir()
	good := writeReport(t, dir, "good.json", "h", 100, 80, 0, 1000)
	flaky := writeReport(t, dir, "flaky.json", "h", 100, 80, 2, 1000)
	out := captureStdout(t, func() {
		if err := compareReports(good, flaky, compareOptions{}); err != nil {
			t.Fatal(err)
		}
	})
	for _, want := range []string{"新报告：有效 98/100 次（模型不可用 2 次）", "case-"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in\n%s", want, out)
		}
	}
	if strings.Contains(out, "有效次数不足，重跑这一边") {
		t.Fatalf("2/100 不该提示不足:\n%s", out)
	}
	flakier := writeReport(t, dir, "flakier.json", "h", 100, 80, 3, 1000)
	out = captureStdout(t, func() {
		if err := compareReports(flakier, good, compareOptions{}); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(out, "旧报告有效次数不足，重跑这一边") || strings.Contains(out, "新报告有效次数不足") {
		t.Fatalf("flakier:\n%s", out)
	}
}

func TestPrintReportShowsModelErrorCount(t *testing.T) {
	dir := t.TempDir()
	var report eval.Report
	if err := readJSON(writeReport(t, dir, "r.json", "h", 10, 8, 2, 1000), &report); err != nil {
		t.Fatal(err)
	}
	out := captureStdout(t, func() { printReport(report) })
	if !strings.Contains(out, "有效 8/10 次（模型不可用 2 次）") {
		t.Fatalf("missing validity line:\n%s", out)
	}
}

func TestEvalLockPathDefaultsAndEnv(t *testing.T) {
	t.Setenv(lockEnv, "")
	if got := evalLockPath(); filepath.Base(got) != "salon-aieval.lock" || filepath.Dir(got) != os.TempDir() {
		t.Fatalf("default lock path = %q", got)
	}
	t.Setenv(lockEnv, "/x/y.lock")
	if got := evalLockPath(); got != "/x/y.lock" {
		t.Fatalf("env lock path = %q", got)
	}
}

func TestAcquireEvalLockSecondRunQueuesUntilReleased(t *testing.T) {
	path := filepath.Join(t.TempDir(), "eval.lock")
	var firstOut bytes.Buffer
	release, err := acquireEvalLock(path, &firstOut)
	if err != nil || firstOut.Len() != 0 {
		t.Fatalf("first acquire: %v %q", err, firstOut.String())
	}
	var secondOut syncBuffer
	var got atomic.Bool
	done := make(chan func(), 1)
	go func() {
		rel, err := acquireEvalLock(path, &secondOut)
		if err != nil {
			t.Error(err)
		}
		got.Store(true)
		done <- rel
	}()
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(secondOut.String(), "排队等待") {
		if time.Now().After(deadline) {
			t.Fatal("第二路没有打印排队提示")
		}
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	if got.Load() {
		t.Fatal("第一路还占着锁，第二路不该拿到")
	}
	if !strings.Contains(secondOut.String(), path) {
		t.Fatalf("提示里要有锁文件路径：%q", secondOut.String())
	}
	release()
	select {
	case rel := <-done:
		rel()
	case <-time.After(5 * time.Second):
		t.Fatal("释放后第二路没有拿到锁")
	}
	if !strings.Contains(secondOut.String(), "拿到评测锁") {
		t.Fatalf("second out = %q", secondOut.String())
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal("锁文件不该被删")
	}
}

// syncBuffer 是可以并发读写的缓冲区：排队的那一路在 goroutine 里写，测试在主线程读。
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
