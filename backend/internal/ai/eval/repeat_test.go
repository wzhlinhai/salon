package eval

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ops"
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
		return replyModel(pattern[c.ID][run])
	}
}

type replyModel bool

func (m replyModel) Chat(context.Context, []ai.Message, []ops.Tool) (ai.Message, error) {
	reply := "不行"
	if m {
		reply = "通过"
	}
	return ai.Message{Role: ai.RoleAssistant, Content: reply}, nil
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
