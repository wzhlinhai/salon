package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/ai/eval"
)

// kindRun 是一次手写运行：kinds 为 nil 表示没有 failure_kinds 字段（旧报告）。
func kindRun(id string, run int, kinds []string, modelError bool) eval.CaseResult {
	return eval.CaseResult{ID: id, Story: "s", Category: "read", Run: run, FailureKinds: kinds, ModelError: modelError,
		Overall: kinds != nil && len(kinds) == 0, ToolSelection: true, Arguments: true, Answer: true, ToolsOK: true}
}

func writeKindReport(t *testing.T, dir, name string, repeat int, cases ...eval.CaseResult) string {
	t.Helper()
	report := eval.Report{Run: eval.RunMeta{CaseFileHash: "h", GitCommit: "abc", Timestamp: time.Unix(1, 0).UTC(), Repeat: repeat}, Cases: cases,
		Aggregates: eval.Aggregate(cases, false), KnownGaps: eval.Aggregate(cases, true)}
	path := filepath.Join(dir, name)
	if err := writeJSON(path, report); err != nil {
		t.Fatal(err)
	}
	return path
}

// failureKindSection 取输出里「失败类型」到下一个空行之前的部分。
func failureKindSection(t *testing.T, out string) string {
	t.Helper()
	start := strings.Index(out, "失败类型")
	if start < 0 {
		t.Fatalf("no failure kind section in\n%s", out)
	}
	rest := out[start:]
	if end := strings.Index(rest, "\n\n"); end >= 0 {
		rest = rest[:end]
	}
	return rest
}

func TestCompareShowsFailureKindTableWithCasesAndUpstreamApart(t *testing.T) {
	dir := t.TempDir()
	oldPath := writeKindReport(t, dir, "old.json", 2,
		kindRun("alpha", 1, []string{eval.KindAnswer}, false), kindRun("alpha", 2, []string{}, false),
		kindRun("beta", 1, []string{eval.KindAnswer, eval.KindModelError}, true), kindRun("beta", 2, []string{}, false))
	newPath := writeKindReport(t, dir, "new.json", 2,
		kindRun("alpha", 1, []string{eval.KindAnswer, eval.KindToolMissing}, false), kindRun("alpha", 2, []string{eval.KindAnswer}, false),
		kindRun("beta", 1, []string{eval.KindTimeout}, true), kindRun("beta", 2, []string{eval.KindArguments}, false))
	out := captureStdout(t, func() {
		if err := compareReports(oldPath, newPath, compareOptions{}); err != nil {
			t.Fatal(err)
		}
	})
	section := failureKindSection(t, out)
	for _, want := range []string{"回答不符", "1 →    2", "新：alpha×2", "旧：alpha", "缺工具调用", "0 →    1", "参数不匹配", "新：beta"} {
		if !strings.Contains(section, want) {
			t.Fatalf("missing %q in\n%s", want, section)
		}
	}
	// model_error 那次运行的行为类标签不算：旧报告里 beta 的 answer 不进回答不符的旧次数和用例。
	if strings.Contains(section, "旧：alpha, beta") {
		t.Fatalf("model_error run counted as a behavior failure:\n%s", section)
	}
	// 上游类单列在表下方，不在行为类的行里。
	split := strings.Index(section, "上游状态")
	if split < 0 {
		t.Fatalf("no upstream block:\n%s", section)
	}
	behavior, upstream := section[:split], section[split:]
	if strings.Contains(behavior, "模型超时") || strings.Contains(behavior, "模型错误") || !strings.Contains(upstream, "模型超时") || !strings.Contains(upstream, "模型错误") {
		t.Fatalf("upstream kinds must be listed below the table:\n%s", section)
	}
	if !strings.Contains(upstream, "1 →    0") || !strings.Contains(upstream, "0 →    1") {
		t.Fatalf("upstream counts missing:\n%s", upstream)
	}
	if strings.Contains(section, "波动内") || strings.Contains(section, "跨度") {
		t.Fatalf("no --noise, no verdict column:\n%s", section)
	}
}

func TestCompareOldReportWithoutFailureKindsAsksForRescore(t *testing.T) {
	dir := t.TempDir()
	oldPath := writeKindReport(t, dir, "old.json", 1, kindRun("alpha", 0, nil, false))
	newPath := writeKindReport(t, dir, "new.json", 1, kindRun("alpha", 0, []string{eval.KindAnswer}, false))
	out := captureStdout(t, func() {
		if err := compareReports(oldPath, newPath, compareOptions{}); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(out, "旧报告没有 failure_kinds 字段") || !strings.Contains(out, "aieval rescore") {
		t.Fatalf("expected the rescore hint:\n%s", out)
	}
	if strings.Contains(out, "回答不符") || strings.Contains(out, "上游状态") {
		t.Fatalf("no table when a side lacks the field (it must not be read as 0):\n%s", out)
	}
	// 新报告缺字段同样提示；两边都有（含空数组）才出表。
	out = captureStdout(t, func() {
		if err := compareReports(newPath, oldPath, compareOptions{}); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(out, "新报告没有 failure_kinds 字段") {
		t.Fatalf("new side:\n%s", out)
	}
	emptyPath := writeKindReport(t, dir, "empty.json", 1, kindRun("alpha", 0, []string{}, false))
	out = captureStdout(t, func() {
		if err := compareReports(emptyPath, newPath, compareOptions{}); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(out, "回答不符") || strings.Contains(out, "没有 failure_kinds 字段") {
		t.Fatalf("an empty array is a field with no failures:\n%s", out)
	}
	// 经文件读回：null 和缺失都算没有字段，[] 算有。
	var back eval.Report
	if err := readJSON(emptyPath, &back); err != nil || back.Cases[0].FailureKinds == nil {
		t.Fatalf("[] must survive a write and read: %v %v", back.Cases, err)
	}
}

func TestNoiseCommandRecordsFailureKindSpansAndCompareJudgesThem(t *testing.T) {
	dir := t.TempDir()
	mk := func(name string, answerFails int) string {
		var cases []eval.CaseResult
		for i := 0; i < 6; i++ {
			kinds := []string{}
			if i < answerFails {
				kinds = []string{eval.KindAnswer}
			}
			cases = append(cases, kindRun("c"+string(rune('a'+i)), 0, kinds, false))
		}
		return writeKindReport(t, dir, name, 1, cases...)
	}
	baseline := []string{mk("1.json", 1), mk("2.json", 2), mk("3.json", 1)}
	noisePath := filepath.Join(dir, "noise.json")
	printed := captureStdout(t, func() {
		if err := noiseReports(baseline, noisePath); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(printed, "失败次数（按类型）") || !strings.Contains(printed, "回答不符") {
		t.Fatalf("noise table missing:\n%s", printed)
	}
	var noise eval.Noise
	raw, err := os.ReadFile(noisePath)
	if err != nil || json.Unmarshal(raw, &noise) != nil {
		t.Fatal(err)
	}
	if got := noise.FailureKinds[eval.KindAnswer]; got.Min != 1 || got.Max != 2 || got.Span != 1 {
		t.Fatalf("answer span = %+v", got)
	}

	before, within, worse := mk("before.json", 1), mk("within.json", 2), mk("worse.json", 5)
	out := captureStdout(t, func() {
		if err := compareReports(before, within, compareOptions{noisePath: noisePath}); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(failureKindSection(t, out), "波动内") || strings.Contains(failureKindSection(t, out), "增多") {
		t.Fatalf("within:\n%s", out)
	}
	out = captureStdout(t, func() {
		if err := compareReports(before, worse, compareOptions{noisePath: noisePath}); err != nil {
			t.Fatal(err)
		}
	})
	section := failureKindSection(t, out)
	if !strings.Contains(section, "1 →    5  跨度   1  增多") {
		t.Fatalf("worse:\n%s", section)
	}
}

func TestCompareWithAnOldNoiseFileShowsFailureKindsAsNoBaseline(t *testing.T) {
	dir := t.TempDir()
	base := []string{writeKindReport(t, dir, "1.json", 1, kindRun("a", 0, nil, false)), writeKindReport(t, dir, "2.json", 1, kindRun("a", 0, nil, false))}
	noisePath := filepath.Join(dir, "noise.json")
	captureStdout(t, func() {
		if err := noiseReports(base, noisePath); err != nil {
			t.Fatal(err)
		}
	})
	before := writeKindReport(t, dir, "before.json", 1, kindRun("a", 0, []string{}, false))
	after := writeKindReport(t, dir, "after.json", 1, kindRun("a", 0, []string{eval.KindAnswer}, false))
	out := captureStdout(t, func() {
		if err := compareReports(before, after, compareOptions{noisePath: noisePath}); err != nil {
			t.Fatal(err)
		}
	})
	section := failureKindSection(t, out)
	if !strings.Contains(section, "无基线") || strings.Contains(section, "增多") || !strings.Contains(section, "波动文件没有按类型的跨度") {
		t.Fatalf("section:\n%s", section)
	}
}
