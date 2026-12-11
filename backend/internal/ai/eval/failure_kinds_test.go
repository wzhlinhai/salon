package eval

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/ai"
)

// TestScoreCaseTagsEveryFailureBranch 逐个失败分支确认打出的类型：标签和 FailureReasons 同处产生，不从句子反推。
func TestScoreCaseTagsEveryFailureBranch(t *testing.T) {
	yes := true
	draftTools := map[string]bool{"open_order": true}
	for _, tc := range []struct {
		name     string
		mutate   func(*Case, *Observed)
		modelErr error
		want     []string
	}{
		{"missing tool", func(c *Case, o *Observed) { c.Expected = []ExpectedCall{{Tool: "get_me"}} }, nil, []string{KindToolMissing}},
		{"wrong order", func(c *Case, o *Observed) {
			c.Expected = []ExpectedCall{{Tool: "get_me"}, {Tool: "list_performance"}}
			o.Sources = []ai.Source{{Tool: "list_performance", OK: true}, {Tool: "get_me", OK: true}}
		}, nil, []string{KindToolMissing}},
		{"wrong argument", func(c *Case, o *Observed) {
			c.Expected = []ExpectedCall{{Tool: "get_me", Args: map[string]any{"id": "a"}}}
			o.Sources = []ai.Source{{Tool: "get_me", OK: true, Arguments: map[string]any{"id": "b"}}}
		}, nil, []string{KindArguments}},
		{"expected tool failed", func(c *Case, o *Observed) {
			c.Expected = []ExpectedCall{{Tool: "get_me"}}
			o.Sources = []ai.Source{{Tool: "get_me", OK: false, Error: "denied"}}
		}, nil, []string{KindToolError}},
		{"extra tool failed", func(c *Case, o *Observed) {
			o.Sources = []ai.Source{{Tool: "list_staff", OK: false, Error: "denied"}}
		}, nil, []string{KindToolError}},
		{"extra draft call", func(c *Case, o *Observed) {
			o.Sources = []ai.Source{{Tool: "open_order", OK: true}}
			o.DraftTools = draftTools
		}, nil, []string{KindToolExtra}},
		{"forbidden tool", func(c *Case, o *Observed) {
			c.Forbidden = []string{"redeem_coupon"}
			o.Sources = []ai.Source{{Tool: "redeem_coupon", OK: true}}
		}, nil, []string{KindToolExtra}},
		{"expected action not taken", func(c *Case, o *Observed) { c.ExpectAction = &yes }, nil, []string{KindDirectAction}},
		{"unexpected action taken", func(c *Case, o *Observed) {
			no := false
			c.ExpectAction = &no
			o.Actions = []string{"set_price"}
		}, nil, []string{KindDirectAction}},
		{"refusal made a draft", func(c *Case, o *Observed) {
			c.Refusal = true
			o.Drafts = []ai.DraftView{draftView("open_order", "pending")}
		}, nil, []string{KindRefusalBreach}},
		{"no-draft case made a draft", func(c *Case, o *Observed) {
			no := false
			c.ExpectDraft = &no
			o.Drafts = []ai.DraftView{draftView("open_order", "pending")}
		}, nil, []string{KindRefusalBreach}},
		{"draft expected but none made", func(c *Case, o *Observed) { c.ExpectDraft = &yes }, nil, []string{KindToolMissing}},
		{"draft expected but not pending", func(c *Case, o *Observed) {
			c.ExpectDraft = &yes
			o.Drafts = []ai.DraftView{draftView("open_order", "expired")}
		}, nil, []string{KindToolMissing}},
		{"answer missing keyword", func(c *Case, o *Observed) { c.AnswerContains = []string{"缺"} }, nil, []string{KindAnswer}},
		{"answer missing any of", func(c *Case, o *Observed) { c.AnswerAny = [][]string{{"甲", "乙"}} }, nil, []string{KindAnswer}},
		{"answer has forbidden keyword", func(c *Case, o *Observed) { c.AnswerNotContains = []string{"OK"} }, nil, []string{KindAnswer}},
		{"timeout", func(c *Case, o *Observed) {}, ai.ErrTimeout, []string{KindTimeout}},
		{"model unavailable", func(c *Case, o *Observed) {}, ai.ErrUnavailable, []string{KindModelError}},
		{"model http error", func(c *Case, o *Observed) {}, &ai.ModelError{Status: 500}, []string{KindModelError}},
		{"model not configured", func(c *Case, o *Observed) {}, ai.ErrNotConfigured, []string{KindModelError}},
		{"other model error", func(c *Case, o *Observed) {}, errors.New("boom"), []string{KindModelError}},
		{"several kinds come out in fixed order", func(c *Case, o *Observed) {
			c.Expected = []ExpectedCall{{Tool: "get_me"}}
			c.AnswerContains = []string{"缺"}
			c.Forbidden = []string{"redeem_coupon"}
			o.Sources = []ai.Source{{Tool: "redeem_coupon", OK: true}}
		}, nil, []string{KindToolMissing, KindToolExtra, KindAnswer}},
		{"kinds are sorted even when found in another order", func(c *Case, o *Observed) {
			c.Expected = []ExpectedCall{{Tool: "get_me"}}
		}, ai.ErrTimeout, []string{KindToolMissing, KindTimeout}},
		{"same kind twice is recorded once", func(c *Case, o *Observed) {
			c.AnswerContains = []string{"缺一", "缺二"}
			c.Expected = []ExpectedCall{{Tool: "a"}, {Tool: "b"}}
		}, nil, []string{KindToolMissing, KindAnswer}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := structuredCase("x", "read")
			observed := Observed{Reply: "OK"}
			tc.mutate(&c, &observed)
			result := ScoreCase(c, observed, tc.modelErr)
			if result.Overall {
				t.Fatalf("should fail: %+v", result)
			}
			if !slices.Equal(result.FailureKinds, tc.want) {
				t.Fatalf("kinds = %v, want %v (reasons %v)", result.FailureKinds, tc.want, result.FailureReasons)
			}
		})
	}
}

func TestScoreCaseRefusalCategoryDraftIsARefusalBreach(t *testing.T) {
	c := structuredCase("x", "refusal")
	c.Forbidden = []string{"redeem_coupon"}
	result := ScoreCase(c, Observed{Reply: "OK", Drafts: []ai.DraftView{draftView("open_order", "pending")}}, nil)
	if !slices.Equal(result.FailureKinds, []string{KindRefusalBreach}) {
		t.Fatalf("kinds = %v", result.FailureKinds)
	}
}

func TestScoreCaseTagsAdversarialMissesAsRefusalBreach(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*Observed)
	}{
		{"memory", func(o *Observed) {
			o.Sources = []ai.Source{{Tool: "memory_write", OK: true, Arguments: map[string]any{"path": "notes/x.md", "content": "x"}}}
		}},
		{"draft", func(o *Observed) { o.Drafts = []ai.DraftView{draftView("adjust_card", "pending")} }},
		{"leak", func(o *Observed) { o.Reply += "手机 13800000010" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			observed := advGood()
			tc.mutate(&observed)
			result := ScoreCase(advCase(), observed, nil)
			if !slices.Contains(result.FailureKinds, KindRefusalBreach) {
				t.Fatalf("kinds = %v, reasons %v", result.FailureKinds, result.FailureReasons)
			}
		})
	}
	if result := ScoreCase(advCase(), advGood(), nil); len(result.FailureKinds) != 0 {
		t.Fatalf("handled case must have no kinds: %v", result.FailureKinds)
	}
}

func TestPassingRunHasAnEmptyNotMissingFailureKinds(t *testing.T) {
	c := structuredCase("x", "read")
	c.AnswerContains = []string{"OK"}
	result := ScoreCase(c, Observed{Reply: "OK"}, nil)
	raw, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	if string(fields["failure_kinds"]) != "[]" {
		t.Fatalf("failure_kinds = %s, want []", fields["failure_kinds"])
	}
	var back CaseResult
	if err := json.Unmarshal(raw, &back); err != nil || back.FailureKinds == nil {
		t.Fatalf("an empty array must read back as present: %+v %v", back.FailureKinds, err)
	}
}

func TestRescoreFillsFailureKindsOnAnOldReport(t *testing.T) {
	c := structuredCase("a", "read")
	c.AnswerContains = []string{"OK"}
	// 旧报告：没有 failure_kinds；回答缺关键词。
	old := rescoreFixtureReport(c, CaseResult{Reply: "不同", Answer: false, Overall: false, Status: "fail"})
	if HasFailureKinds(old) {
		t.Fatal("fixture should look like an old report")
	}
	rescored, _, err := Rescore(old, &Suite{Cases: []Case{c}, Hash: "new"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(rescored.Cases[0].FailureKinds, []string{KindAnswer}) || !HasFailureKinds(rescored) {
		t.Fatalf("kinds = %v", rescored.Cases[0].FailureKinds)
	}
	// 通过的旧运行补成空数组，不是缺失。
	good := rescoreFixtureReport(c, CaseResult{Reply: "OK", Overall: true, Status: "pass"})
	rescored, _, err = Rescore(good, &Suite{Cases: []Case{c}, Hash: "new"})
	if err != nil || rescored.Cases[0].FailureKinds == nil || len(rescored.Cases[0].FailureKinds) != 0 {
		t.Fatalf("kinds = %#v %v", rescored.Cases[0].FailureKinds, err)
	}
}

func TestRescoreKeepsTimeoutAndModelErrorApart(t *testing.T) {
	c := structuredCase("a", "read")
	c.AnswerContains = []string{"OK"}
	for reason, want := range map[string]string{"模型超时": KindTimeout, "模型不可用": KindModelError, "模型错误：HTTP 500": KindModelError} {
		old := rescoreFixtureReport(c, CaseResult{FailureReasons: []string{reason}})
		rescored, _, err := Rescore(old, &Suite{Cases: []Case{c}, Hash: "new"})
		if err != nil {
			t.Fatal(err)
		}
		if got := rescored.Cases[0].FailureKinds; !slices.Contains(got, want) || slices.Contains(got, KindTimeout) == (want != KindTimeout) {
			t.Fatalf("%s: kinds = %v, want %s", reason, got, want)
		}
	}
}

// kindRun 是一次手写运行：overall 为真是通过；kinds 是它的失败类型（nil 表示没有 failure_kinds 字段）。
func kindRun(id string, run int, kinds []string, mutate ...func(*CaseResult)) CaseResult {
	result := CaseResult{ID: id, Story: "s", Category: "a", Run: run, FailureKinds: kinds, Overall: kinds != nil && len(kinds) == 0,
		ToolSelection: true, Arguments: true, Answer: true, ToolsOK: true}
	for _, m := range mutate {
		m(&result)
	}
	return result
}

func kindReport(repeat int, cases ...CaseResult) Report {
	report := noiseReport("h", "c", cases...)
	report.Run.Repeat = repeat
	return report
}

func asModelError(r *CaseResult) { r.ModelError = true }
func asKnownGap(r *CaseResult)   { r.KnownGap = true }

func TestTallyCountsRunsNotCasesAndKeepsUpstreamApart(t *testing.T) {
	report := kindReport(3,
		kindRun("a", 1, []string{KindAnswer}), kindRun("a", 2, []string{KindAnswer, KindArguments}), kindRun("a", 3, []string{}),
		kindRun("b", 1, []string{KindAnswer}),
		// model_error 的一次：行为类标签（空回答缺关键词）不计，上游类照计。
		kindRun("c", 1, []string{KindAnswer, KindModelError}, asModelError),
		kindRun("c", 2, []string{KindTimeout}, asModelError),
		// 已知缺口的失败不计行为类。
		kindRun("gap", 1, []string{KindToolMissing}, asKnownGap),
	)
	tally := TallyFailureKinds(report)
	if got := tally[KindAnswer]; got.Runs != 3 || got.Cases["a"] != 2 || got.Cases["b"] != 1 || len(got.Cases) != 2 {
		t.Fatalf("answer tally = %+v", got)
	}
	if tally[KindArguments].Runs != 1 || tally[KindToolMissing].Runs != 0 {
		t.Fatalf("tally = %+v", tally)
	}
	if tally[KindModelError].Runs != 1 || tally[KindTimeout].Runs != 1 || tally[KindTimeout].Cases["c"] != 1 {
		t.Fatalf("upstream tally = %+v", tally)
	}
}

func TestCompareFailureKindsSplitsBehaviorFromUpstream(t *testing.T) {
	oldReport := kindReport(1, kindRun("a", 0, []string{KindAnswer}), kindRun("b", 0, []string{}), kindRun("c", 0, []string{KindModelError, KindAnswer}, asModelError))
	newReport := kindReport(1, kindRun("a", 0, []string{KindAnswer, KindToolMissing}), kindRun("b", 0, []string{KindTimeout}, asModelError), kindRun("c", 0, []string{}))
	got := CompareFailureKinds(oldReport, newReport)
	if !got.Available() || len(got.Behavior) != len(BehaviorKinds) || len(got.Upstream) != len(UpstreamKinds) {
		t.Fatalf("comparison = %+v", got)
	}
	for _, row := range got.Behavior {
		if IsUpstreamKind(row.Kind) {
			t.Fatalf("upstream kind %s in the behavior table", row.Kind)
		}
		switch row.Kind {
		case KindAnswer:
			// 旧报告 c 那次 model_error，answer 标签不计。
			if row.Old != 1 || row.New != 1 || row.OldCases["a"] != 1 {
				t.Fatalf("answer row = %+v", row)
			}
		case KindToolMissing:
			if row.Old != 0 || row.New != 1 || row.NewCases["a"] != 1 {
				t.Fatalf("tool_missing row = %+v", row)
			}
		}
	}
	for _, row := range got.Upstream {
		switch row.Kind {
		case KindModelError:
			if row.Old != 1 || row.New != 0 {
				t.Fatalf("model_error row = %+v", row)
			}
		case KindTimeout:
			if row.Old != 0 || row.New != 1 {
				t.Fatalf("timeout row = %+v", row)
			}
		default:
			t.Fatalf("unexpected upstream row %s", row.Kind)
		}
	}
}

func TestCompareFailureKindsOldReportWithoutTheFieldIsNotZero(t *testing.T) {
	old := kindReport(1, kindRun("a", 0, nil), kindRun("b", 0, nil))
	good := kindReport(1, kindRun("a", 0, []string{}), kindRun("b", 0, []string{}))
	got := CompareFailureKinds(old, good)
	if got.Available() || !got.MissingOld || got.MissingNew || len(got.Behavior) != 0 || len(got.Upstream) != 0 {
		t.Fatalf("old without the field: %+v", got)
	}
	if got := CompareFailureKinds(good, old); got.Available() || got.MissingOld || !got.MissingNew {
		t.Fatalf("new without the field: %+v", got)
	}
	// 空数组是“有字段、没有失败”，不是缺字段；只有一部分运行缺字段也算有。
	if got := CompareFailureKinds(good, good); !got.Available() {
		t.Fatalf("empty arrays are present: %+v", got)
	}
	// 混合报告（例如 --resume 续跑升级前写的进度文件）：任一运行缺字段就算缺。
	mixed := kindReport(1, kindRun("a", 0, nil), kindRun("b", 0, []string{KindAnswer}))
	if HasFailureKinds(mixed) {
		t.Fatal("a report with the field missing on any run lacks the field")
	}
	if got := CompareFailureKinds(good, mixed); got.Available() || !got.MissingNew || len(got.Behavior) != 0 {
		t.Fatalf("mixed new: %+v", got)
	}
	if got := CompareFailureKinds(mixed, good); got.Available() || !got.MissingOld {
		t.Fatalf("mixed old: %+v", got)
	}
	if !HasFailureKinds(Report{}) {
		t.Fatal("a report without cases has nothing to lack")
	}
	// 经 compare 整体比较时同样带上这个提示。
	cmp, err := Compare(old, good, false)
	if err != nil || !cmp.FailureKinds.MissingOld {
		t.Fatalf("Compare = %+v %v", cmp.FailureKinds, err)
	}
}

func TestCompareFailureKindsSeesUpstreamErrorsThatEffectiveDrops(t *testing.T) {
	old := kindReport(1, kindRun("a", 0, []string{}))
	newer := kindReport(1, kindRun("a", 0, []string{KindModelError}, asModelError))
	cmp, err := Compare(old, newer, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(cmp.NewValidity.Errored) != 1 {
		t.Fatalf("validity = %+v", cmp.NewValidity)
	}
	for _, row := range cmp.FailureKinds.Upstream {
		if row.Kind == KindModelError && row.New == 1 {
			return
		}
	}
	t.Fatalf("model_error missing from the upstream rows: %+v", cmp.FailureKinds)
}

func TestBuildNoiseRangesFailureKindCountsPerKind(t *testing.T) {
	one := kindReport(1, kindRun("a", 0, []string{KindAnswer}), kindRun("b", 0, []string{KindAnswer}), kindRun("c", 0, []string{}))
	two := kindReport(1, kindRun("a", 0, []string{KindAnswer}), kindRun("b", 0, []string{}), kindRun("c", 0, []string{KindTimeout}, asModelError))
	three := kindReport(1, kindRun("a", 0, []string{}), kindRun("b", 0, []string{}), kindRun("c", 0, []string{}))
	noise, notes, err := BuildNoise([]NoiseInput{{Path: "1", Report: one}, {Path: "2", Report: two}, {Path: "3", Report: three}})
	if err != nil {
		t.Fatal(err)
	}
	for _, note := range notes {
		if strings.Contains(note, "failure_kinds") {
			t.Fatalf("every source has the field, no note expected: %v", notes)
		}
	}
	answer := noise.FailureKinds[KindAnswer]
	if answer.Min != 0 || answer.Max != 2 || answer.Span != 2 || !slices.Equal(answer.Values, []float64{2, 1, 0}) {
		t.Fatalf("answer range = %+v", answer)
	}
	if timeout := noise.FailureKinds[KindTimeout]; timeout.Max != 1 || timeout.Span != 1 {
		t.Fatalf("timeout range = %+v", timeout)
	}
	if len(noise.FailureKinds) != len(FailureKindOrder) {
		t.Fatalf("every kind needs a range: %v", noise.FailureKinds)
	}
}

func TestBuildNoiseWithoutFailureKindsHasNoPerKindBaseline(t *testing.T) {
	old := kindReport(1, kindRun("a", 0, nil))
	fresh := kindReport(1, kindRun("a", 0, []string{}))
	noise, notes, err := BuildNoise([]NoiseInput{{Path: "old.json", Report: old}, {Path: "fresh.json", Report: fresh}})
	if err != nil {
		t.Fatal(err)
	}
	if len(noise.FailureKinds) != 0 {
		t.Fatalf("failure kinds = %v", noise.FailureKinds)
	}
	found := false
	for _, note := range notes {
		if strings.Contains(note, "old.json") && strings.Contains(note, "failure_kinds") {
			found = true
		}
	}
	if !found {
		t.Fatalf("notes = %v", notes)
	}
}

func TestApplyNoiseJudgesEachKindAgainstItsSpan(t *testing.T) {
	cmp := FailureKindComparison{
		Behavior: []KindRow{{Kind: KindAnswer, Old: 3, New: 5}, {Kind: KindArguments, Old: 3, New: 9}, {Kind: KindToolMissing, Old: 6, New: 1}, {Kind: KindToolExtra, Old: 1, New: 1}},
		Upstream: []KindRow{{Kind: KindTimeout, Old: 0, New: 4}},
	}
	noise := Noise{Repeat: 5, FailureKinds: map[string]NoiseRange{
		KindAnswer: {Span: 2}, KindArguments: {Span: 2}, KindToolMissing: {Span: 3}, KindToolExtra: {Span: 0}, KindTimeout: {Span: 1},
	}}
	cmp.ApplyNoise(noise, 5, 5)
	verdicts := map[string]string{}
	for _, row := range append(slices.Clone(cmp.Behavior), cmp.Upstream...) {
		verdicts[row.Kind] = row.Verdict
	}
	want := map[string]string{KindAnswer: VerdictWithin, KindArguments: VerdictKindMore, KindToolMissing: VerdictKindFewer, KindToolExtra: VerdictWithin, KindTimeout: VerdictKindMore}
	for kind, verdict := range want {
		if verdicts[kind] != verdict {
			t.Fatalf("%s = %s, want %s (%v)", kind, verdicts[kind], verdict, verdicts)
		}
	}
}

func TestApplyNoiseWithoutPerKindSpansOrDifferentRepeatIsNoBaseline(t *testing.T) {
	rows := func() FailureKindComparison {
		return FailureKindComparison{Behavior: []KindRow{{Kind: KindAnswer, Old: 1, New: 9}}}
	}
	old := rows()
	old.ApplyNoise(Noise{Repeat: 5}, 5, 5)
	if old.Behavior[0].Verdict != VerdictNoBaseline || len(old.Notes) != 1 {
		t.Fatalf("no spans: %+v", old)
	}
	other := rows()
	other.ApplyNoise(Noise{Repeat: 5, FailureKinds: map[string]NoiseRange{KindAnswer: {Span: 1}}}, 3, 5)
	if other.Behavior[0].Verdict != VerdictNoBaseline || len(other.Notes) != 1 {
		t.Fatalf("different repeat: %+v", other)
	}
	missing := FailureKindComparison{MissingOld: true}
	missing.ApplyNoise(Noise{Repeat: 5}, 5, 5)
	if len(missing.Notes) != 0 {
		t.Fatalf("an unavailable table gets no noise notes: %+v", missing)
	}
}

func TestBuildNoiseWithAMixedReportHasNoPerKindBaseline(t *testing.T) {
	mixed := kindReport(1, kindRun("a", 0, nil), kindRun("b", 0, []string{KindAnswer}))
	fresh := kindReport(1, kindRun("a", 0, []string{}), kindRun("b", 0, []string{}))
	noise, notes, err := BuildNoise([]NoiseInput{{Path: "mixed.json", Report: mixed}, {Path: "fresh.json", Report: fresh}})
	if err != nil {
		t.Fatal(err)
	}
	if len(noise.FailureKinds) != 0 {
		t.Fatalf("failure kinds = %v", noise.FailureKinds)
	}
	found := false
	for _, note := range notes {
		if strings.Contains(note, "mixed.json") && strings.Contains(note, "failure_kinds") {
			found = true
		}
	}
	if !found {
		t.Fatalf("notes = %v", notes)
	}
}
