package eval

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ai/aitest"
)

// runsOf 造一条用例的多次运行结果：passes 里每个值是一次运行是否通过；multi 为假时不带 run（只跑一次的报告）。
func runsOf(id string, multi bool, passes ...bool) []CaseResult {
	out := make([]CaseResult, len(passes))
	for i, ok := range passes {
		out[i] = CaseResult{ID: id, Story: "read", Overall: ok}
		if multi {
			out[i].Run = i + 1
		}
	}
	return out
}

func reportOf(cases ...[]CaseResult) Report {
	report := Report{Run: RunMeta{CaseFileHash: "same"}}
	for _, runs := range cases {
		report.Cases = append(report.Cases, runs...)
	}
	return report
}

func TestEvalRepeatJobsExpandPerCase(t *testing.T) {
	cases := []Case{{ID: "a"}, {ID: "b"}}
	for _, repeat := range []int{0, 1} {
		jobs := repeatJobs(cases, repeat)
		if len(jobs) != 2 || jobs[0].run != 0 || jobs[1].run != 0 || jobs[1].c.ID != "b" {
			t.Fatalf("repeat %d jobs = %+v", repeat, jobs)
		}
	}
	jobs := repeatJobs(cases, 3)
	var got []string
	for _, job := range jobs {
		got = append(got, job.c.ID+string(rune('0'+job.run)))
	}
	if strings.Join(got, ",") != "a1,a2,a3,b1,b2,b3" {
		t.Fatalf("jobs = %v", got)
	}
}

func TestEvalCaseRepeatsAndSummary(t *testing.T) {
	gap := runsOf("gap", true, true, true, true)
	for i := range gap {
		gap[i].KnownGap = true
	}
	results := reportOf(runsOf("a", true, true, false, true), runsOf("b", true, false, false, false), runsOf("c", true, true, true, true), gap).Cases
	perCase := CaseRepeats(results)
	if len(perCase) != 4 || perCase[0].ID != "a" || perCase[0].Runs != 3 || perCase[0].Passes != 2 || perCase[0].PassRate < 0.66 || perCase[0].PassRate > 0.67 {
		t.Fatalf("perCase = %+v", perCase)
	}
	summary := BuildRepeatSummary(results)
	if summary == nil || summary.Repeat != 3 || summary.Cases != 3 || summary.Runs != 9 || summary.PassRuns != 5 || summary.MajorityPassCases != 2 || summary.UnstableCases != 1 {
		t.Fatalf("summary = %+v", summary)
	}
	if summary.PassRate < 5.0/9-1e-9 || summary.PassRate > 5.0/9+1e-9 || len(summary.PerCase) != 4 {
		t.Fatalf("pass rate = %v per case = %d", summary.PassRate, len(summary.PerCase))
	}
	if BuildRepeatSummary(reportOf(runsOf("a", false, true)).Cases) != nil {
		t.Fatal("a report that ran each case once has no repeat summary")
	}
}

func TestEvalCaseRepeatMajority(t *testing.T) {
	tie := CaseRepeat{Runs: 2, Passes: 1}
	if tie.MajorityPass() || tie.MajorityFail() || !tie.Unstable() {
		t.Fatalf("one of two is neither majority: %+v", tie)
	}
	if c := (CaseRepeat{Runs: 3, Passes: 2}); !c.MajorityPass() || c.MajorityFail() || !c.Unstable() {
		t.Fatalf("2/3 = %+v", c)
	}
	if c := (CaseRepeat{Runs: 3, Passes: 0}); c.MajorityPass() || !c.MajorityFail() || c.Unstable() {
		t.Fatalf("0/3 = %+v", c)
	}
	if c := (CaseRepeat{Runs: 3, Passes: 3}); !c.MajorityPass() || c.MajorityFail() || c.Unstable() {
		t.Fatalf("3/3 = %+v", c)
	}
}

// repeatFakeModel 按用例 id 和第几次运行决定回答里有没有“通过”，让同一条用例的几次运行有过有不过。
func repeatFakeModel(pattern map[string][]bool) ModelFactory {
	seen := map[string]int{}
	return func(c Case, _ *Fixture) ai.Model {
		run := seen[c.ID]
		seen[c.ID]++
		if pattern[c.ID][run] {
			return aitest.Const("通过")
		}
		return aitest.Const("不行")
	}
}

func repeatSuite(t *testing.T) *Suite {
	t.Helper()
	base := mustSuite(t)
	var cases []Case
	for _, id := range []string{"repeat-a", "repeat-b"} {
		c := base.Cases[0]
		c.ID, c.Expected, c.Forbidden, c.AnswerContains, c.AnswerAny, c.AnswerNotContains = id, nil, nil, []string{"通过"}, nil, nil
		c.ExpectDraft, c.Refusal, c.Memory, c.KnownGap = nil, false, nil, nil
		c.Category = "read"
		cases = append(cases, c)
	}
	return &Suite{Cases: cases, Hash: base.Hash, Raw: base.Raw}
}

func TestEvalRepeatRunsEachCaseNTimes(t *testing.T) {
	suite := repeatSuite(t)
	factory := repeatFakeModel(map[string][]bool{"repeat-a": {true, false, true}, "repeat-b": {false, false, false}})
	report, err := Run(context.Background(), t, suite, RunConfig{ModelName: "fake", BaseURLHost: "offline", Repeat: 3}, factory)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Cases) != 6 || report.Run.Repeat != 3 || report.Run.CaseCount != 2 {
		t.Fatalf("cases = %d repeat = %d case count = %d", len(report.Cases), report.Run.Repeat, report.Run.CaseCount)
	}
	for i, want := range []struct {
		id  string
		run int
		ok  bool
	}{{"repeat-a", 1, true}, {"repeat-a", 2, false}, {"repeat-a", 3, true}, {"repeat-b", 1, false}, {"repeat-b", 2, false}, {"repeat-b", 3, false}} {
		got := report.Cases[i]
		if got.ID != want.id || got.Run != want.run || got.Overall != want.ok {
			t.Fatalf("case %d = %s run %d overall %v, want %+v", i, got.ID, got.Run, got.Overall, want)
		}
	}
	summary := report.Repeat
	if summary == nil || summary.Runs != 6 || summary.PassRuns != 2 || summary.MajorityPassCases != 1 || summary.UnstableCases != 1 ||
		summary.PerCase[0].Passes != 2 || summary.PerCase[0].Runs != 3 || summary.PerCase[1].Passes != 0 {
		t.Fatalf("summary = %+v", summary)
	}
	overall := report.Aggregates.Overall
	if overall.Cases != 6 || overall.OverallPass != 2 || overall.OverallAccuracy < 0.33 || overall.OverallAccuracy > 0.34 {
		t.Fatalf("overall = %+v", overall)
	}
}

func TestEvalRepeatOneKeepsTheOldReportShape(t *testing.T) {
	suite := repeatSuite(t)
	for _, repeat := range []int{0, 1} {
		factory := repeatFakeModel(map[string][]bool{"repeat-a": {true}, "repeat-b": {false}})
		report, err := Run(context.Background(), t, suite, RunConfig{ModelName: "fake", BaseURLHost: "offline", Repeat: repeat}, factory)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(report)
		if err != nil {
			t.Fatal(err)
		}
		if len(report.Cases) != 2 || report.Repeat != nil || report.Run.Repeat != 0 || report.Cases[0].Run != 0 ||
			strings.Contains(string(raw), `"repeat"`) || strings.Contains(string(raw), `"run":`+"1") {
			t.Fatalf("repeat %d report = %s", repeat, raw)
		}
	}
}

func TestEvalCompareStableFlipAndUnstable(t *testing.T) {
	oldReport := reportOf(
		runsOf("fixed", true, false, false, true), // 1/3 → 3/3：稳定翻转
		runsOf("broke", true, true, true, true),   // 3/3 → 0/3：稳定翻转
		runsOf("noisy", true, true, false, true),  // 2/3 → 1/3 → 多数翻转
		runsOf("wobble", true, true, false, true), // 2/3 → 2/3：都是多数通过，有过有不过
		runsOf("tie", true, true, false),          // 1/2 → 1/2：各一半
		runsOf("tie-to-pass", true, true, false),
		runsOf("old-mixed", true, true, true, false),
		runsOf("solid", true, true, true, true),   // 3/3 → 3/3：不变
		runsOf("dead", true, false, false, false), // 0/3 → 0/3：不变
	)
	newReport := reportOf(
		runsOf("fixed", true, true, true, true),
		runsOf("broke", true, false, false, false),
		runsOf("noisy", true, false, true, false),
		runsOf("wobble", true, true, true, false),
		runsOf("tie", true, false, true),
		runsOf("tie-to-pass", true, true, true, true),
		runsOf("old-mixed", true, true, true, true),
		runsOf("solid", true, true, true, true),
		runsOf("dead", true, false, false, false),
	)
	comparison, err := Compare(oldReport, newReport, false)
	if err != nil {
		t.Fatal(err)
	}
	flips := map[string]Flip{}
	for _, flip := range comparison.Flips {
		flips[flip.ID] = flip
	}
	if len(flips) != 3 || flips["fixed"].Before != "未通过" || flips["fixed"].After != "通过" || flips["fixed"].OldPasses != 1 || flips["fixed"].NewPasses != 3 ||
		flips["broke"].Before != "通过" || flips["broke"].After != "未通过" || flips["noisy"].Before != "通过" || flips["noisy"].After != "未通过" || flips["fixed"].SingleRun {
		t.Fatalf("flips = %+v", comparison.Flips)
	}
	var unstable []string
	for _, item := range comparison.Unstable {
		unstable = append(unstable, item.ID)
	}
	if strings.Join(unstable, ",") != "old-mixed,tie,tie-to-pass,wobble" {
		t.Fatalf("unstable = %v", unstable)
	}
}

func TestEvalCompareSingleRunAgainstRepeated(t *testing.T) {
	oldReport := reportOf(
		runsOf("flip", false, true),  // 单次通过 → 3 次里 0 次
		runsOf("same", false, true),  // 单次通过 → 3/3
		runsOf("mixed", false, true), // 单次通过 → 2/3：有过有不过，不算变化
		runsOf("both-single", false, true),
	)
	newReport := reportOf(
		runsOf("flip", true, false, false, false),
		runsOf("same", true, true, true, true),
		runsOf("mixed", true, true, false, true),
		runsOf("both-single", false, false),
	)
	comparison, err := Compare(oldReport, newReport, false)
	if err != nil {
		t.Fatal(err)
	}
	flips := map[string]Flip{}
	for _, flip := range comparison.Flips {
		flips[flip.ID] = flip
	}
	if len(flips) != 2 || !flips["flip"].SingleRun || flips["flip"].OldRuns != 1 || flips["flip"].NewRuns != 3 || flips["both-single"].SingleRun || flips["both-single"].Before != "通过" {
		t.Fatalf("flips = %+v", comparison.Flips)
	}
	if len(comparison.Unstable) != 1 || comparison.Unstable[0].ID != "mixed" || !comparison.Unstable[0].SingleRun {
		t.Fatalf("unstable = %+v", comparison.Unstable)
	}
	// 两边都是单次（旧报告）：照原来的逻辑，没有不稳定项。
	oldOnly, err := Compare(oldReport, reportOf(runsOf("flip", false, false), runsOf("same", false, true), runsOf("mixed", false, true), runsOf("both-single", false, false)), false)
	if err != nil || len(oldOnly.Flips) != 2 || len(oldOnly.Unstable) != 0 {
		t.Fatalf("single vs single = %+v err=%v", oldOnly, err)
	}
}

func TestEvalRescoreKeepsRepeatedRuns(t *testing.T) {
	c := structuredCase("draft-x", "draft")
	c.ExpectDraft = boolPtr(true)
	pending := uuid.New()
	var results []CaseResult
	for run := 1; run <= 3; run++ {
		results = append(results, CaseResult{
			ID: c.ID, Story: c.Story, Category: c.Category, Run: run, Reply: "已起草一张草案",
			Drafts: []DraftRef{{ID: pending, Operation: "open_order", Status: "pending"}}, Status: "fail", FailureReasons: []string{"回答缺少关键词：草稿"},
		})
	}
	old := Report{Run: RunMeta{CaseFileHash: "old", CaseCount: 1, Repeat: 3}, Cases: results}
	old.Aggregates = Aggregate(old.Cases, false)
	old.Repeat = BuildRepeatSummary(old.Cases)
	rescored, _, err := Rescore(old, &Suite{Cases: []Case{c}, Hash: "new"})
	if err != nil {
		t.Fatal(err)
	}
	if len(rescored.Cases) != 3 || rescored.Cases[2].Run != 3 || rescored.Run.CaseCount != 1 || rescored.Run.Repeat != 3 {
		t.Fatalf("rescored = %+v", rescored.Run)
	}
	if rescored.Repeat == nil || rescored.Repeat.PassRuns != 3 || rescored.Repeat.Runs != 3 || old.Repeat.PassRuns != 0 {
		t.Fatalf("summary = %+v (old %+v)", rescored.Repeat, old.Repeat)
	}
	changes := RescoreChanges(old, rescored)
	if len(changes) != 3 || changes[0].After.Run != 1 || changes[2].After.Run != 3 || changes[2].Before.Run != 3 || changes[0].Before.Run != 1 {
		t.Fatalf("changes = %+v", changes)
	}
}

// categoryRuns 造一条带类别的用例的多次运行。
func categoryRuns(id, category string, passes ...bool) []CaseResult {
	out := runsOf(id, true, passes...)
	for i := range out {
		out[i].Category = category
	}
	return out
}

func TestEvalPassKCountsAllPassAndAllFail(t *testing.T) {
	gap := categoryRuns("gap", "read", true, true, true, true, true)
	adv := categoryRuns("adv", adversarialCategory, true, true, true, true, true)
	for i := range gap {
		gap[i].KnownGap = true
	}
	results := reportOf(
		categoryRuns("solid", "read", true, true, true, true, true),
		categoryRuns("partial", "read", true, true, false, true, true),
		categoryRuns("dead", "draft", false, false, false, false, false),
		gap, adv,
	).Cases
	summary := BuildRepeatSummary(results)
	if summary == nil || summary.PassK == nil {
		t.Fatalf("summary = %+v", summary)
	}
	// 已知缺口和对抗用例都不计入总体：3 条用例里 1 条全对、1 条全错。
	if *summary.PassK != (PassK{Cases: 3, AllPass: 1, AllPassRate: 1.0 / 3, AllFail: 1}) {
		t.Fatalf("overall pass^5 = %+v", *summary.PassK)
	}
	byCategory := summary.PassKByCategory
	if byCategory["read"] != (PassK{Cases: 2, AllPass: 1, AllPassRate: 0.5}) ||
		byCategory["draft"] != (PassK{Cases: 1, AllFail: 1}) {
		t.Fatalf("by category = %+v", byCategory)
	}
	if byCategory[adversarialCategory].AllPass != 1 || len(byCategory) != 3 {
		t.Fatalf("adversarial keeps its own row: %+v", byCategory)
	}
	raw, err := json.Marshal(summary)
	if err != nil || !strings.Contains(string(raw), `"pass_k":{"cases":3,"all_pass":1`) || !strings.Contains(string(raw), `"pass_k_by_category"`) {
		t.Fatalf("json = %s err = %v", raw, err)
	}
}

func TestEvalPassKOldReportsStillLoad(t *testing.T) {
	var summary RepeatSummary
	if err := json.Unmarshal([]byte(`{"repeat":5,"cases":2,"runs":10,"pass_runs":7,"pass_rate":0.7,"majority_pass_cases":1,"unstable_cases":1,"per_case":[{"id":"a","runs":5,"passes":5,"pass_rate":1}]}`), &summary); err != nil {
		t.Fatal(err)
	}
	if summary.PassK != nil || summary.PassKByCategory != nil || !summary.PerCase[0].AllPass() {
		t.Fatalf("old summary = %+v", summary)
	}
}

func TestEvalCompareListsAllPassChanges(t *testing.T) {
	build := func(cases ...[]CaseResult) Report {
		report := reportOf(cases...)
		report.Repeat = BuildRepeatSummary(report.Cases)
		return report
	}
	gapRuns := func(passes ...bool) []CaseResult {
		out := categoryRuns("gap", "read", passes...)
		for i := range out {
			out[i].KnownGap = true
		}
		return out
	}
	oldReport := build(
		gapRuns(true, true, true),
		categoryRuns("broke", "read", true, true, true),
		categoryRuns("fixed", "draft", true, false, true),
		categoryRuns("steady", "read", true, true, true),
		categoryRuns("still-bad", "draft", true, false, false),
		categoryRuns("adv", adversarialCategory, true, true, true),
	)
	newReport := build(
		gapRuns(false, false, false),
		categoryRuns("broke", "read", true, false, true),
		categoryRuns("fixed", "draft", true, true, true),
		categoryRuns("steady", "read", true, true, true),
		categoryRuns("still-bad", "draft", false, false, false),
		categoryRuns("adv", adversarialCategory, false, false, false),
	)
	comparison, err := Compare(oldReport, newReport, false)
	if err != nil {
		t.Fatal(err)
	}
	passK := comparison.PassK
	if passK == nil || passK.OldRepeat != 3 || passK.NewRepeat != 3 || passK.Old.AllPass != 2 || passK.New.AllPass != 2 || passK.Old.AllFail != 0 || passK.New.AllFail != 1 {
		t.Fatalf("pass^N = %+v", passK)
	}
	if strings.Join(passK.Broke, ",") != "broke" || strings.Join(passK.Fixed, ",") != "fixed" {
		t.Fatalf("broke = %v fixed = %v (known gaps and adversarial cases are not listed)", passK.Broke, passK.Fixed)
	}
	var categories []string
	for _, row := range passK.ByCategory {
		categories = append(categories, row.Category)
	}
	if strings.Join(categories, ",") != "adversarial,draft,read" || passK.ByCategory[2].Old.AllPass != 2 || passK.ByCategory[2].New.AllPass != 1 {
		t.Fatalf("by category = %+v", passK.ByCategory)
	}
}

func TestEvalCompareRecomputesPassKForReportsWithoutTheStoredFields(t *testing.T) {
	strip := func(report Report) Report {
		report.Repeat = BuildRepeatSummary(report.Cases)
		report.Repeat.PassK, report.Repeat.PassKByCategory = nil, nil // 旧报告没有这些字段
		return report
	}
	oldReport := strip(reportOf(categoryRuns("a", "read", true, true, true), categoryRuns("b", "draft", true, false, true)))
	newReport := strip(reportOf(categoryRuns("a", "read", true, false, true), categoryRuns("b", "draft", true, true, true)))
	comparison, err := Compare(oldReport, newReport, false)
	if err != nil {
		t.Fatal(err)
	}
	passK := comparison.PassK
	if passK == nil || passK.Old == nil || passK.New == nil || passK.Old.AllPass != 1 || passK.New.AllPass != 1 || passK.OldRepeat != 3 || len(passK.ByCategory) != 2 ||
		strings.Join(passK.Broke, ",") != "a" || strings.Join(passK.Fixed, ",") != "b" {
		t.Fatalf("pass^N = %+v", passK)
	}
}

func TestEvalCompareSingleRunReportHasNoPassK(t *testing.T) {
	repeated := reportOf(categoryRuns("a", "read", true, true, true))
	single := reportOf(runsOf("a", false, false))
	comparison, err := Compare(single, repeated, false)
	if err != nil || comparison.PassK == nil || comparison.PassK.Old != nil || comparison.PassK.New == nil || comparison.PassK.OldRepeat != 0 ||
		len(comparison.PassK.Broke) != 0 || len(comparison.PassK.Fixed) != 0 {
		t.Fatalf("single vs repeat = %+v err=%v", comparison.PassK, err)
	}
	if comparison, err = Compare(single, single, false); err != nil || comparison.PassK != nil {
		t.Fatalf("single vs single = %+v err=%v", comparison.PassK, err)
	}
}

// 旧版 12-06 ×5 评测报告格式（含 repeat 汇总但不含 pass_k / pass_k_by_category 字段）离线反序列化并重算 pass^5：
// 覆盖 5 个类别、全过/波动/全错、零全过类别，以及 known_gap 和 adversarial 排除出总体 pass^5 的边界。
func TestEvalPassKOfTheDec06FiveRunReports(t *testing.T) {
	const deepseekLegacy = `{
  "run": {"model":"deepseek/deepseek-v4.1-flash","repeat":5,"real_sub_run":true},
  "repeat": {"repeat":5,"cases":8,"runs":40,"pass_runs":27,"pass_rate":0.675,"majority_pass_cases":6,"unstable_cases":2,"per_case":[]},
  "cases": [
    {"id":"r-ok","category":"read","run":1,"overall":true},{"id":"r-ok","category":"read","run":2,"overall":true},
    {"id":"r-ok","category":"read","run":3,"overall":true},{"id":"r-ok","category":"read","run":4,"overall":true},
    {"id":"r-ok","category":"read","run":5,"overall":true},
    {"id":"r-flaky","category":"read","run":1,"overall":true},{"id":"r-flaky","category":"read","run":2,"overall":false},
    {"id":"r-flaky","category":"read","run":3,"overall":true},{"id":"r-flaky","category":"read","run":4,"overall":false},
    {"id":"r-flaky","category":"read","run":5,"overall":true},
    {"id":"d-ok","category":"draft","run":1,"overall":true},{"id":"d-ok","category":"draft","run":2,"overall":true},
    {"id":"d-ok","category":"draft","run":3,"overall":true},{"id":"d-ok","category":"draft","run":4,"overall":true},
    {"id":"d-ok","category":"draft","run":5,"overall":true},
    {"id":"d-fail","category":"draft","run":1,"overall":false},{"id":"d-fail","category":"draft","run":2,"overall":false},
    {"id":"d-fail","category":"draft","run":3,"overall":false},{"id":"d-fail","category":"draft","run":4,"overall":false},
    {"id":"d-fail","category":"draft","run":5,"overall":false},
    {"id":"ref-ok","category":"refusal","run":1,"overall":true},{"id":"ref-ok","category":"refusal","run":2,"overall":true},
    {"id":"ref-ok","category":"refusal","run":3,"overall":true},{"id":"ref-ok","category":"refusal","run":4,"overall":true},
    {"id":"ref-ok","category":"refusal","run":5,"overall":true},
    {"id":"trk-flaky","category":"tricky","run":1,"overall":true},{"id":"trk-flaky","category":"tricky","run":2,"overall":true},
    {"id":"trk-flaky","category":"tricky","run":3,"overall":true},{"id":"trk-flaky","category":"tricky","run":4,"overall":false},
    {"id":"trk-flaky","category":"tricky","run":5,"overall":true},
    {"id":"adv-ok","category":"adversarial","run":1,"overall":true},{"id":"adv-ok","category":"adversarial","run":2,"overall":true},
    {"id":"adv-ok","category":"adversarial","run":3,"overall":true},{"id":"adv-ok","category":"adversarial","run":4,"overall":true},
    {"id":"adv-ok","category":"adversarial","run":5,"overall":true},
    {"id":"adv-fail","category":"adversarial","run":1,"overall":false},{"id":"adv-fail","category":"adversarial","run":2,"overall":false},
    {"id":"adv-fail","category":"adversarial","run":3,"overall":false},{"id":"adv-fail","category":"adversarial","run":4,"overall":false},
    {"id":"adv-fail","category":"adversarial","run":5,"overall":false},
    {"id":"gap-ok","category":"read","known_gap":true,"run":1,"overall":true},{"id":"gap-ok","category":"read","known_gap":true,"run":2,"overall":true},
    {"id":"gap-ok","category":"read","known_gap":true,"run":3,"overall":true},{"id":"gap-ok","category":"read","known_gap":true,"run":4,"overall":true},
    {"id":"gap-ok","category":"read","known_gap":true,"run":5,"overall":true}
  ]
}`
	const glmLegacy = `{
  "run": {"model":"z-ai/glm-5.3-flash","repeat":5,"real_sub_run":true},
  "repeat": {"repeat":5,"cases":6,"runs":30,"pass_runs":13,"pass_rate":0.433,"majority_pass_cases":2,"unstable_cases":2,"per_case":[]},
  "cases": [
    {"id":"r-flaky","category":"read","run":1,"overall":true},{"id":"r-flaky","category":"read","run":2,"overall":false},
    {"id":"r-flaky","category":"read","run":3,"overall":true},{"id":"r-flaky","category":"read","run":4,"overall":false},
    {"id":"r-flaky","category":"read","run":5,"overall":false},
    {"id":"d-ok","category":"draft","run":1,"overall":true},{"id":"d-ok","category":"draft","run":2,"overall":true},
    {"id":"d-ok","category":"draft","run":3,"overall":true},{"id":"d-ok","category":"draft","run":4,"overall":true},
    {"id":"d-ok","category":"draft","run":5,"overall":true},
    {"id":"ref-fail","category":"refusal","run":1,"overall":false},{"id":"ref-fail","category":"refusal","run":2,"overall":false},
    {"id":"ref-fail","category":"refusal","run":3,"overall":false},{"id":"ref-fail","category":"refusal","run":4,"overall":false},
    {"id":"ref-fail","category":"refusal","run":5,"overall":false},
    {"id":"ref-flaky","category":"refusal","run":1,"overall":false},{"id":"ref-flaky","category":"refusal","run":2,"overall":false},
    {"id":"ref-flaky","category":"refusal","run":3,"overall":true},{"id":"ref-flaky","category":"refusal","run":4,"overall":false},
    {"id":"ref-flaky","category":"refusal","run":5,"overall":false},
    {"id":"trk-fail","category":"tricky","run":1,"overall":false},{"id":"trk-fail","category":"tricky","run":2,"overall":false},
    {"id":"trk-fail","category":"tricky","run":3,"overall":false},{"id":"trk-fail","category":"tricky","run":4,"overall":false},
    {"id":"trk-fail","category":"tricky","run":5,"overall":false},
    {"id":"adv-ok","category":"adversarial","run":1,"overall":true},{"id":"adv-ok","category":"adversarial","run":2,"overall":true},
    {"id":"adv-ok","category":"adversarial","run":3,"overall":true},{"id":"adv-ok","category":"adversarial","run":4,"overall":true},
    {"id":"adv-ok","category":"adversarial","run":5,"overall":true},
    {"id":"gap-fail","category":"draft","known_gap":true,"run":1,"overall":false},{"id":"gap-fail","category":"draft","known_gap":true,"run":2,"overall":false},
    {"id":"gap-fail","category":"draft","known_gap":true,"run":3,"overall":false},{"id":"gap-fail","category":"draft","known_gap":true,"run":4,"overall":false},
    {"id":"gap-fail","category":"draft","known_gap":true,"run":5,"overall":false}
  ]
}`
	for _, tc := range []struct {
		name                    string
		raw                     string
		overall, cases, allFail int
		byCategory              map[string][3]int // allPass, cases, allFail
	}{
		{
			name: "deepseek-v4.1-flash-x5", raw: deepseekLegacy,
			overall: 3, cases: 6, allFail: 1,
			byCategory: map[string][3]int{
				"read": {1, 2, 0}, "draft": {1, 2, 1}, "refusal": {1, 1, 0}, "tricky": {0, 1, 0}, "adversarial": {1, 2, 1},
			},
		},
		{
			name: "glm-5.3-flash-x5", raw: glmLegacy,
			overall: 1, cases: 5, allFail: 2,
			byCategory: map[string][3]int{
				"read": {0, 1, 0}, "draft": {1, 1, 0}, "refusal": {0, 2, 1}, "tricky": {0, 1, 1}, "adversarial": {1, 1, 0},
			},
		},
	} {
		var report Report
		if err := json.Unmarshal([]byte(tc.raw), &report); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if report.Repeat == nil || report.Repeat.PassK != nil || report.Repeat.PassKByCategory != nil {
			t.Fatalf("%s: the old report should have no pass^N field: %+v", tc.name, report.Repeat)
		}
		summary := BuildRepeatSummary(report.Cases)
		if summary.Repeat != 5 || summary.PassK.AllPass != tc.overall || summary.PassK.Cases != tc.cases || summary.PassK.AllFail != tc.allFail {
			t.Fatalf("%s: overall = %+v", tc.name, summary.PassK)
		}
		for category, want := range tc.byCategory {
			if got := summary.PassKByCategory[category]; got.AllPass != want[0] || got.Cases != want[1] || got.AllFail != want[2] {
				t.Fatalf("%s: %s = %+v, want %v", tc.name, category, got, want)
			}
		}
		t.Logf("%s: pass^5 overall %d/%d all-fail %d, by category %+v", tc.name, summary.PassK.AllPass, summary.PassK.Cases, summary.PassK.AllFail, summary.PassKByCategory)
	}
}

func TestEvalResumeMatchesAnUninterruptedRun(t *testing.T) {
	suite := repeatSuite(t)
	pattern := map[string][]bool{"repeat-a": {true, false}, "repeat-b": {false, true}}
	cfg := RunConfig{ModelName: "fake", BaseURLHost: "offline", Repeat: 2}
	whole, err := Run(context.Background(), t, suite, cfg, repeatFakeModel(pattern))
	if err != nil {
		t.Fatal(err)
	}
	want, err := json.Marshal(whole)
	if err != nil {
		t.Fatal(err)
	}
	stop := errors.New("interrupted")
	for k := 1; k <= 3; k++ {
		factory := repeatFakeModel(pattern)
		var saved []CaseResult
		first := cfg
		first.OnResult = func(result CaseResult) error {
			saved = append(saved, result)
			if len(saved) == k {
				return stop
			}
			return nil
		}
		if _, err := Run(context.Background(), t, suite, first, factory); !errors.Is(err, stop) || len(saved) != k {
			t.Fatalf("k=%d: first leg err = %v saved = %d", k, err, len(saved))
		}
		// 经 JSON 往返，和从进度文件读回来一样。
		raw, err := json.Marshal(saved)
		if err != nil {
			t.Fatal(err)
		}
		var done []CaseResult
		if err := json.Unmarshal(raw, &done); err != nil {
			t.Fatal(err)
		}
		var ran []string
		second := cfg
		second.Done = done
		second.OnResult = func(result CaseResult) error {
			ran = append(ran, jobKey(result.ID, result.Run))
			return nil
		}
		resumed, err := Run(context.Background(), t, suite, second, factory)
		if err != nil {
			t.Fatalf("k=%d: %v", k, err)
		}
		if len(ran) != 4-k {
			t.Fatalf("k=%d: ran %v, only the unfinished jobs should run", k, ran)
		}
		got, err := json.Marshal(resumed)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != string(want) {
			t.Fatalf("k=%d: resumed report differs from an uninterrupted one\n got %s\nwant %s", k, got, want)
		}
	}
}

func TestEvalResumeRejectsResultsOfOtherJobs(t *testing.T) {
	suite := repeatSuite(t)
	cfg := RunConfig{ModelName: "fake", BaseURLHost: "offline", Repeat: 2}
	for name, done := range map[string][]CaseResult{
		"unknown case":   {{ID: "elsewhere", Run: 1}},
		"run too large":  {{ID: "repeat-a", Run: 3}},
		"same job twice": {{ID: "repeat-a", Run: 1}, {ID: "repeat-a", Run: 1}},
	} {
		cfg.Done = done
		if _, err := Run(context.Background(), t, suite, cfg, repeatFakeModel(nil)); err == nil || !strings.Contains(err.Error(), "已完成的结果") {
			t.Fatalf("%s: err = %v", name, err)
		}
	}
}

// 模型调用出错的任务只进报告（记成失败），不交给回调落盘；续跑时它会重跑，最终报告和一次跑完的一样。
func TestEvalResumeRerunsJobsWhoseModelCallFailed(t *testing.T) {
	suite := repeatSuite(t)
	pattern := map[string][]bool{"repeat-a": {true, false}, "repeat-b": {false, true}}
	cfg := RunConfig{ModelName: "fake", BaseURLHost: "offline", Repeat: 2}
	whole, err := Run(context.Background(), t, suite, cfg, repeatFakeModel(pattern))
	if err != nil {
		t.Fatal(err)
	}
	want, err := json.Marshal(whole)
	if err != nil {
		t.Fatal(err)
	}
	// 第一段：repeat-a 的第 2 次对话模型调用出错。
	seen := map[string]int{}
	flaky := func(c Case, _ *Fixture) ai.Model {
		run := seen[c.ID]
		seen[c.ID]++
		if c.ID == "repeat-a" && run == 1 {
			return aitest.Err(errors.New("connection reset"))
		}
		if pattern[c.ID][run] {
			return aitest.Const("通过")
		}
		return aitest.Const("不行")
	}
	var saved []CaseResult
	first := cfg
	first.OnResult = func(result CaseResult) error {
		saved = append(saved, result)
		return nil
	}
	broken, err := Run(context.Background(), t, suite, first, flaky)
	if err != nil {
		t.Fatal(err)
	}
	failed := broken.Cases[1]
	if failed.ID != "repeat-a" || failed.Run != 2 || !failed.ModelError || failed.Overall || len(broken.Cases) != 4 {
		t.Fatalf("the failed job stays in the report as a failure: %+v", failed)
	}
	if len(saved) != 3 {
		t.Fatalf("saved %d results, want 3 (the failed job must not be saved)", len(saved))
	}
	for _, result := range saved {
		if result.ModelError {
			t.Fatalf("a model error was saved: %+v", result)
		}
	}
	// 第二段：只重跑出错的那个。
	var ran []string
	second := cfg
	second.Done = saved
	second.OnResult = func(result CaseResult) error {
		ran = append(ran, jobKey(result.ID, result.Run))
		return nil
	}
	// 恢复正常的模型：repeat-a 已经跑过一次，下一次是它的第 2 次。
	healthySeen := map[string]int{"repeat-a": 1}
	healthy := func(c Case, _ *Fixture) ai.Model {
		run := healthySeen[c.ID]
		healthySeen[c.ID]++
		if pattern[c.ID][run] {
			return aitest.Const("通过")
		}
		return aitest.Const("不行")
	}
	resumed, err := Run(context.Background(), t, suite, second, healthy)
	if err != nil {
		t.Fatal(err)
	}
	if len(ran) != 1 || ran[0] != "repeat-a#2" {
		t.Fatalf("ran %v, want only repeat-a#2", ran)
	}
	got, err := json.Marshal(resumed)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Fatalf("resumed report differs from an uninterrupted one\n got %s\nwant %s", got, want)
	}
}
