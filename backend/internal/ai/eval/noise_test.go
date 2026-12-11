package eval

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// noiseCase 是一条手写结果：pass 决定工具、参数、回答和总体是否通过。
func noiseCase(id, category string, run int, pass bool, latencyMS int64) CaseResult {
	first := latencyMS / 2
	kinds := []string{}
	if !pass {
		kinds = []string{KindAnswer}
	}
	return CaseResult{ID: id, Story: "s", Category: category, Run: run, FailureKinds: kinds, ToolSelection: pass, Arguments: pass, ArgumentCallPass: b2i(pass), ArgumentCallTotal: 1,
		Answer: pass, ToolsOK: pass, Overall: pass, LatencyMS: &latencyMS, FirstReplyMS: &first}
}

func b2i(v bool) int {
	if v {
		return 1
	}
	return 0
}

// noiseReport 拼一份报告：汇总照 runner 的口径从 cases 算。
func noiseReport(hash, commit string, cases ...CaseResult) Report {
	return Report{Run: RunMeta{CaseFileHash: hash, GitCommit: commit}, Cases: cases,
		Aggregates: Aggregate(cases, false), KnownGaps: Aggregate(cases, true), Repeat: BuildRepeatSummary(cases)}
}

// passingCases 是单次运行的若干条：前 pass 条通过，其余未通过；类别 a。
func passingCases(total, pass int, latencyMS int64) []CaseResult {
	out := make([]CaseResult, total)
	for i := range out {
		out[i] = noiseCase(fmt.Sprintf("c%02d", i), "a", 0, i < pass, latencyMS)
	}
	return out
}

func TestEffectiveDropsModelErrorRunsFromEveryRate(t *testing.T) {
	cases := passingCases(8, 8, 1000)
	cases[6].ModelError, cases[6].Overall, cases[6].ToolSelection, cases[6].Answer = true, false, false, false
	cases[7].ModelError, cases[7].Overall, cases[7].ToolSelection, cases[7].Answer = true, false, false, false
	got, validity := Effective(noiseReport("h", "x", cases...))
	if validity.Total != 8 || validity.Valid != 6 || !slices.Equal(validity.Errored, []string{"c06", "c07"}) {
		t.Fatalf("validity = %+v", validity)
	}
	overall := got.Aggregates.Overall
	if overall.Cases != 6 || overall.OverallAccuracy != 1 || overall.ToolSelectionAccuracy != 1 || overall.AnswerAccuracy != 1 {
		t.Fatalf("overall = %+v, 模型不可用的两次不该算进分母", overall)
	}
}

func TestEffectiveNamesRepeatRunsAndDropsThemFromPassK(t *testing.T) {
	cases := []CaseResult{
		noiseCase("a", "x", 1, true, 10), noiseCase("a", "x", 2, true, 10),
		noiseCase("b", "x", 1, true, 10), noiseCase("b", "x", 2, false, 10),
	}
	cases[3].ModelError = true
	got, validity := Effective(noiseReport("h", "x", cases...))
	if !slices.Equal(validity.Errored, []string{"b#2"}) {
		t.Fatalf("errored = %v", validity.Errored)
	}
	if got.Repeat == nil || got.Repeat.PassK.AllPass != 2 || got.Repeat.PassRuns != 3 || got.Repeat.Runs != 3 {
		t.Fatalf("repeat = %+v, b 的唯一有效一次通过，应算全对", got.Repeat)
	}
}

func TestValidityInsufficientAboveTwoPercent(t *testing.T) {
	for _, tc := range []struct {
		errored, total int
		want           bool
	}{{3, 150, false}, {4, 150, true}, {0, 0, false}, {7, 355, false}, {8, 355, true}} {
		v := Validity{Total: tc.total, Errored: make([]string, tc.errored)}
		if v.Insufficient() != tc.want {
			t.Fatalf("%d/%d Insufficient = %v, want %v", tc.errored, tc.total, v.Insufficient(), tc.want)
		}
	}
}

func TestCompareExcludesModelErrorsFromRatesFlipsAndCounts(t *testing.T) {
	oldCases := passingCases(4, 4, 100)
	newCases := passingCases(4, 4, 100)
	// 新报告 c03 因模型不可用失败：不该当成「通过变未通过」，也不该拉低通过率。
	newCases[3].ModelError, newCases[3].Overall = true, false
	got, err := Compare(noiseReport("h", "a", oldCases...), noiseReport("h", "b", newCases...), false)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Flips) != 0 {
		t.Fatalf("flips = %+v", got.Flips)
	}
	last := got.Metrics[len(got.Metrics)-1]
	if last.Name != "总体通过率" || last.New != 1 || last.Delta != 0 || last.NewCount != 3 {
		t.Fatalf("overall metric = %+v", last)
	}
	if got.NewValidity.Valid != 3 || got.NewValidity.Total != 4 || !slices.Equal(got.NewValidity.Errored, []string{"c03"}) || got.OldValidity.Valid != 4 {
		t.Fatalf("validity = %+v / %+v", got.OldValidity, got.NewValidity)
	}
	if !got.NewValidity.Insufficient() || got.OldValidity.Insufficient() {
		t.Fatal("新报告 1/4 不可用应判有效次数不足，旧报告不该")
	}
}

func TestBuildNoiseMinMaxSpan(t *testing.T) {
	reports := []NoiseInput{
		{Path: "r1.json", Report: noiseReport("h", "c1", passingCases(10, 8, 1000)...)},
		{Path: "r2.json", Report: noiseReport("h", "c1", passingCases(10, 7, 1400)...)},
		{Path: "r3.json", Report: noiseReport("h", "c1", passingCases(10, 9, 1200)...)},
	}
	noise, notes, err := BuildNoise(reports)
	if err != nil || len(notes) != 0 {
		t.Fatalf("err = %v notes = %v", err, notes)
	}
	overall := noise.Metrics[MetricOverall]
	if overall.Min != 0.7 || overall.Max != 0.9 || overall.Span != 0.2 || !slices.Equal(overall.Values, []float64{0.8, 0.7, 0.9}) {
		t.Fatalf("overall = %+v", overall)
	}
	latency := noise.Metrics[MetricLatencyP50]
	if latency.Min != 1000 || latency.Max != 1400 || latency.Span != 400 {
		t.Fatalf("latency = %+v", latency)
	}
	if first := noise.Metrics[MetricFirstReplyP50]; first.Span != 200 {
		t.Fatalf("first reply = %+v", first)
	}
	if category := noise.Metrics[CategoryKeyPrefix+"a"]; category.Span != 0.2 {
		t.Fatalf("category = %+v", category)
	}
	if _, ok := noise.Metrics[MetricPassK]; ok {
		t.Fatal("单次运行的报告没有 pass^N，不该列")
	}
	if len(noise.Sources) != 3 || noise.Sources[1].Path != "r2.json" || noise.Sources[0].GitCommit != "c1" || noise.CaseFileHash != "h" {
		t.Fatalf("sources = %+v", noise.Sources)
	}
}

func TestBuildNoisePassKAndModelErrorsExcluded(t *testing.T) {
	repeat := func(allPassB bool, errorOnA bool) Report {
		cases := []CaseResult{noiseCase("a", "x", 1, true, 10), noiseCase("a", "x", 2, true, 10), noiseCase("b", "x", 1, true, 10), noiseCase("b", "x", 2, allPassB, 10)}
		if errorOnA {
			cases[1].ModelError, cases[1].Overall = true, false
		}
		return noiseReport("h", "c", cases...)
	}
	noise, _, err := BuildNoise([]NoiseInput{{Path: "1", Report: repeat(true, false)}, {Path: "2", Report: repeat(false, true)}})
	if err != nil {
		t.Fatal(err)
	}
	passK := noise.Metrics[MetricPassK]
	if passK.Min != 1 || passK.Max != 2 || passK.Span != 1 {
		t.Fatalf("pass^N = %+v", passK)
	}
	if noise.Sources[1].ModelErrorRuns != 1 || noise.Sources[1].ValidRuns != 3 {
		t.Fatalf("sources = %+v", noise.Sources)
	}
}

func TestBuildNoiseRejectsDifferentCaseFilesAndTooFewReports(t *testing.T) {
	a := NoiseInput{Path: "a.json", Report: noiseReport("h1", "c", passingCases(4, 4, 10)...)}
	b := NoiseInput{Path: "b.json", Report: noiseReport("h2", "c", passingCases(4, 4, 10)...)}
	if _, _, err := BuildNoise([]NoiseInput{a, b}); err == nil || !strings.Contains(err.Error(), "用例文件哈希") {
		t.Fatalf("err = %v", err)
	}
	if _, _, err := BuildNoise([]NoiseInput{a}); err == nil {
		t.Fatal("一份报告量不出波动")
	}
}

func TestBuildNoiseDifferentCommitIsOnlyANote(t *testing.T) {
	a := NoiseInput{Path: "a.json", Report: noiseReport("h", "c1", passingCases(4, 4, 10)...)}
	b := NoiseInput{Path: "b.json", Report: noiseReport("h", "c2", passingCases(4, 4, 10)...)}
	_, notes, err := BuildNoise([]NoiseInput{a, b})
	if err != nil || !slices.ContainsFunc(notes, func(n string) bool { return strings.Contains(n, "git_commit") }) {
		t.Fatalf("err = %v notes = %v", err, notes)
	}
}

func judgeNoiseBaseline() Noise {
	noise, _, err := BuildNoise([]NoiseInput{
		{Path: "1", Report: noiseReport("h", "c", passingCases(10, 8, 1000)...)},
		{Path: "2", Report: noiseReport("h", "c", passingCases(10, 7, 1400)...)},
	})
	if err != nil {
		panic(err)
	}
	return noise
}

func verdictOf(t *testing.T, v NoiseVerdict, key string) string {
	t.Helper()
	for _, row := range v.Rows {
		if row.Key == key {
			return row.Verdict
		}
	}
	t.Fatalf("没有 %s 一行：%+v", key, v.Rows)
	return ""
}

func TestJudgeNoiseWithinDeclineRiseAndLatencyDirection(t *testing.T) {
	noise := judgeNoiseBaseline() // 总体 span 0.1，耗时 span 400
	old := noiseReport("h", "c", passingCases(10, 8, 1000)...)
	within, err := JudgeNoise(old, noiseReport("h", "c", passingCases(10, 7, 1300)...), noise, false)
	if err != nil {
		t.Fatal(err)
	}
	if verdictOf(t, within, MetricOverall) != VerdictWithin || verdictOf(t, within, MetricLatencyP50) != VerdictWithin || len(within.Declines) != 0 {
		t.Fatalf("within = %+v", within)
	}
	worse, _ := JudgeNoise(old, noiseReport("h", "c", passingCases(10, 5, 1500)...), noise, false)
	if verdictOf(t, worse, MetricOverall) != VerdictDecline || verdictOf(t, worse, MetricLatencyP50) != VerdictDecline {
		t.Fatalf("worse = %+v", worse)
	}
	if !slices.Contains(worse.Declines, MetricOverall) || !slices.Contains(worse.Declines, MetricLatencyP50) {
		t.Fatalf("declines = %v", worse.Declines)
	}
	better, _ := JudgeNoise(old, noiseReport("h", "c", passingCases(10, 10, 500)...), noise, false)
	if verdictOf(t, better, MetricOverall) != VerdictRise || verdictOf(t, better, MetricLatencyP50) != VerdictRise || len(better.Declines) != 0 {
		t.Fatalf("better = %+v", better)
	}
}

func TestJudgeNoiseSpanBoundaryIsWithin(t *testing.T) {
	noise := judgeNoiseBaseline()
	old := noiseReport("h", "c", passingCases(10, 8, 1000)...)
	edge, _ := JudgeNoise(old, noiseReport("h", "c", passingCases(10, 7, 1400)...), noise, false)
	if verdictOf(t, edge, MetricOverall) != VerdictWithin || verdictOf(t, edge, MetricLatencyP50) != VerdictWithin {
		t.Fatalf("恰等于跨度算波动内：%+v", edge)
	}
}

func TestJudgeNoiseMetricMissingFromBaselineHasNoBaseline(t *testing.T) {
	noise := judgeNoiseBaseline()
	extra := func(pass bool) Report {
		cases := passingCases(10, 8, 1000)
		cases = append(cases, noiseCase("n1", "fresh", 0, pass, 1000))
		return noiseReport("h", "c", cases...)
	}
	got, _ := JudgeNoise(extra(true), extra(false), noise, false)
	if verdictOf(t, got, CategoryKeyPrefix+"fresh") != VerdictNoBaseline {
		t.Fatalf("rows = %+v", got.Rows)
	}
	if slices.Contains(got.Declines, CategoryKeyPrefix+"fresh") {
		t.Fatal("无基线的指标不算超出波动的下降")
	}
}

func TestJudgeNoiseIgnoresModelErrorRuns(t *testing.T) {
	noise := judgeNoiseBaseline()
	old := noiseReport("h", "c", passingCases(10, 8, 1000)...)
	cases := passingCases(10, 8, 1000)
	for i := 8; i < 10; i++ { // 本来就未通过的两条换成模型不可用，通过率应从 8/10 变成 8/8，只会上升
		cases[i].ModelError = true
	}
	got, _ := JudgeNoise(old, noiseReport("h", "c", cases...), noise, false)
	if verdictOf(t, got, MetricOverall) != VerdictRise {
		t.Fatalf("rows = %+v", got.Rows)
	}
}

func TestJudgeNoiseCaseFileHashMismatch(t *testing.T) {
	noise := judgeNoiseBaseline()
	old := noiseReport("other", "c", passingCases(10, 8, 1000)...)
	cur := noiseReport("h", "c", passingCases(10, 8, 1000)...)
	if _, err := JudgeNoise(old, cur, noise, false); err == nil || !strings.Contains(err.Error(), "用例文件哈希") {
		t.Fatalf("err = %v", err)
	}
	got, err := JudgeNoise(old, cur, noise, true)
	if err != nil || len(got.Notes) != 1 {
		t.Fatalf("err = %v notes = %v", err, got.Notes)
	}
}

func TestCompareDoesNotCallAnAllModelErrorCaseMissing(t *testing.T) {
	oldCases := passingCases(3, 3, 100)
	newCases := passingCases(3, 3, 100)
	newCases[2].ModelError, newCases[2].Overall = true, false
	// 反过来：旧报告里 c00 每次都模型不可用。
	oldCases[0].ModelError, oldCases[0].Overall = true, false
	got, err := Compare(noiseReport("h", "a", oldCases...), noiseReport("h", "b", newCases...), false)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.OnlyOld) != 0 || len(got.OnlyNew) != 0 {
		t.Fatalf("only_old = %v only_new = %v：整条都模型不可用不是缺用例", got.OnlyOld, got.OnlyNew)
	}
}

func TestBuildNoiseDropsAMetricMissingFromAnyReport(t *testing.T) {
	withLatency := noiseReport("h", "c", passingCases(4, 4, 100)...)
	cases := passingCases(4, 3, 100)
	for i := range cases { // 离线回放的报告没有耗时
		cases[i].LatencyMS, cases[i].FirstReplyMS = nil, nil
	}
	noise, notes, err := BuildNoise([]NoiseInput{{Path: "1", Report: withLatency}, {Path: "2", Report: noiseReport("h", "c", cases...)}})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := noise.Metrics[MetricLatencyP50]; ok {
		t.Fatal("有一份报告没有耗时，耗时不该进基线")
	}
	if _, ok := noise.Metrics[MetricOverall]; !ok {
		t.Fatal("总体通过率两份都有，应在基线里")
	}
	joined := strings.Join(notes, "\n")
	if !strings.Contains(joined, "耗时中位数") || !strings.Contains(joined, "2") || !strings.Contains(joined, "首字中位数") {
		t.Fatalf("notes = %v，应写明丢掉的指标和缺它的报告", notes)
	}
}

func TestBuildNoiseWithTwoReportsWarnsTheSpanMayBeNarrow(t *testing.T) {
	a := NoiseInput{Path: "a.json", Report: noiseReport("h", "c", passingCases(4, 4, 10)...)}
	b := NoiseInput{Path: "b.json", Report: noiseReport("h", "c", passingCases(4, 3, 10)...)}
	_, notes, err := BuildNoise([]NoiseInput{a, b})
	if err != nil || !strings.Contains(strings.Join(notes, "\n"), "只有 2 份，跨度可能偏窄，建议至少 3 份") {
		t.Fatalf("err = %v notes = %v", err, notes)
	}
	_, notes, _ = BuildNoise([]NoiseInput{a, b, a})
	if strings.Contains(strings.Join(notes, "\n"), "只有 2 份") {
		t.Fatalf("3 份不该提示：%v", notes)
	}
}

// repeatNoiseReport 是跑了 repeat 次的两条用例的报告；b 的最后一次是否通过由 passB 定。
func repeatNoiseReport(repeat int, passB bool) Report {
	var cases []CaseResult
	for run := 1; run <= repeat; run++ {
		cases = append(cases, noiseCase("a", "x", run, true, 10), noiseCase("b", "x", run, passB || run < repeat, 10))
	}
	report := noiseReport("h", "c", cases...)
	report.Run.Repeat = repeat
	return report
}

func TestBuildNoiseRejectsDifferentRepeatCounts(t *testing.T) {
	_, _, err := BuildNoise([]NoiseInput{{Path: "5.json", Report: repeatNoiseReport(5, true)}, {Path: "3.json", Report: repeatNoiseReport(3, true)}})
	if err == nil || !strings.Contains(err.Error(), "重复次数") {
		t.Fatalf("err = %v", err)
	}
}

func TestJudgeNoisePassKNeedsTheBaselineRepeatCount(t *testing.T) {
	noise, _, err := BuildNoise([]NoiseInput{{Path: "1", Report: repeatNoiseReport(5, true)}, {Path: "2", Report: repeatNoiseReport(5, false)}})
	if err != nil {
		t.Fatal(err)
	}
	same, _ := JudgeNoise(repeatNoiseReport(5, true), repeatNoiseReport(5, false), noise, false)
	if verdictOf(t, same, MetricPassK) != VerdictWithin {
		t.Fatalf("N 一样应照常判：%+v", same.Rows)
	}
	got, err := JudgeNoise(repeatNoiseReport(5, true), repeatNoiseReport(3, false), noise, false)
	if err != nil {
		t.Fatal(err)
	}
	if verdictOf(t, got, MetricPassK) != VerdictNoBaseline || verdictOf(t, got, MetricOverall) == VerdictNoBaseline {
		t.Fatalf("N 不同只有 pass^N 标无基线：%+v", got.Rows)
	}
	if !strings.Contains(strings.Join(got.Notes, "\n"), "重复次数") {
		t.Fatalf("notes = %v", got.Notes)
	}
}

func TestJudgeNoiseMetricOnOneSideOnlyIsNoBaselineWithANote(t *testing.T) {
	noise := judgeNoiseBaseline()
	old := noiseReport("h", "c", passingCases(10, 8, 1000)...)
	cases := append(passingCases(10, 8, 1000), noiseCase("n1", "fresh", 0, true, 1000))
	got, err := JudgeNoise(old, noiseReport("h", "c", cases...), noise, false)
	if err != nil {
		t.Fatal(err)
	}
	var row NoiseRow
	for _, r := range got.Rows {
		if r.Key == CategoryKeyPrefix+"fresh" {
			row = r
		}
	}
	if row.Verdict != VerdictNoBaseline || row.Missing != "旧报告" {
		t.Fatalf("rows = %+v", got.Rows)
	}
	if !strings.Contains(strings.Join(got.Notes, "\n"), "旧报告缺") {
		t.Fatalf("notes = %v", got.Notes)
	}
	// 旧报告多出的类别：缺的是新报告。
	got, _ = JudgeNoise(noiseReport("h", "c", cases...), old, noise, false)
	if !strings.Contains(strings.Join(got.Notes, "\n"), "新报告缺") {
		t.Fatalf("notes = %v", got.Notes)
	}
}

func TestJudgeNoiseFirstReplyLongerIsADecline(t *testing.T) {
	noise := judgeNoiseBaseline() // 首字中位数跨度 200ms
	old := noiseReport("h", "c", passingCases(10, 8, 1000)...)
	slower, _ := JudgeNoise(old, noiseReport("h", "c", passingCases(10, 8, 2000)...), noise, false)
	if verdictOf(t, slower, MetricFirstReplyP50) != VerdictDecline || !slices.Contains(slower.Declines, MetricFirstReplyP50) {
		t.Fatalf("slower = %+v", slower)
	}
	faster, _ := JudgeNoise(noiseReport("h", "c", passingCases(10, 8, 2000)...), old, noise, false)
	if verdictOf(t, faster, MetricFirstReplyP50) != VerdictRise {
		t.Fatalf("faster = %+v", faster)
	}
}
