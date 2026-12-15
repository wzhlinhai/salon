package eval

import (
	"fmt"
	"maps"
	"slices"
	"sort"
)

// MetricDelta 是一项准确率的变化。
type MetricDelta struct {
	Name     string  `json:"name"`
	Old      float64 `json:"old"`
	New      float64 `json:"new"`
	Delta    float64 `json:"delta"`
	OldCount int     `json:"old_count,omitempty"`
	NewCount int     `json:"new_count,omitempty"`
}

// Flip 是一条用例的通过状态变化。
type Flip struct {
	ID     string `json:"id"`
	Story  string `json:"story"`
	Before string `json:"before"`
	After  string `json:"after"`
	// OldRuns/OldPasses/NewRuns/NewPasses 是两边各跑几次、通过几次；SingleRun 为真表示一边只有单次结果，分不清波动。
	OldRuns   int  `json:"old_runs,omitempty"`
	OldPasses int  `json:"old_passes,omitempty"`
	NewRuns   int  `json:"new_runs,omitempty"`
	NewPasses int  `json:"new_passes,omitempty"`
	SingleRun bool `json:"single_run,omitempty"`
}

// Unstable 是有过有不过、不算稳定变化的用例：至少一边的多次运行里有过有不过，而且两边没有稳定翻转（多数通过和多数不通过互换）。
type Unstable struct {
	ID        string `json:"id"`
	Story     string `json:"story"`
	OldRuns   int    `json:"old_runs"`
	OldPasses int    `json:"old_passes"`
	NewRuns   int    `json:"new_runs"`
	NewPasses int    `json:"new_passes"`
	SingleRun bool   `json:"single_run,omitempty"`
}

// PassKCategory 是一个类别在两份报告里的 pass^N；某一边为空表示那份报告没有这项（旧报告、没跑多次或没有这个类别）。
type PassKCategory struct {
	Category string `json:"category"`
	Old      *PassK `json:"old,omitempty"`
	New      *PassK `json:"new,omitempty"`
}

// PassKComparison 是两份报告 pass^N 的比较。Old、New 为空表示那份报告没跑多次，显示「—」；
// Broke 是在旧报告里 N 次全对、新报告里不全对的用例，Fixed 反过来；只有两份都有 pass^N 时才列。已知缺口和对抗用例不列。
type PassKComparison struct {
	OldRepeat  int             `json:"old_repeat,omitempty"`
	NewRepeat  int             `json:"new_repeat,omitempty"`
	Old        *PassK          `json:"old,omitempty"`
	New        *PassK          `json:"new,omitempty"`
	ByCategory []PassKCategory `json:"by_category,omitempty"`
	Broke      []string        `json:"broke,omitempty"`
	Fixed      []string        `json:"fixed,omitempty"`
}

// Comparison 是两份评测报告的差异。
type Comparison struct {
	OldCaseFileHash string `json:"old_case_file_hash"`
	NewCaseFileHash string `json:"new_case_file_hash"`
	// OldValidity 和 NewValidity 是两边的有效次数：model_error 的几次不计入下面所有比例、翻转和 pass^N。
	OldValidity Validity                 `json:"old_validity"`
	NewValidity Validity                 `json:"new_validity"`
	Metrics     []MetricDelta            `json:"metrics"`
	ByStory     map[string][]MetricDelta `json:"by_story"`
	Flips       []Flip                   `json:"flips"`
	Unstable    []Unstable               `json:"unstable,omitempty"`
	// PassK 只在至少一份报告跑了多次时才有；数值从 Cases 回算。
	PassK *PassKComparison `json:"pass_k,omitempty"`
	// FailureKinds 是失败类型表：按次数计，行为类和上游类（timeout、model_error）分开。
	FailureKinds FailureKindComparison `json:"failure_kinds"`
	OnlyOld      []string              `json:"only_old,omitempty"`
	OnlyNew      []string              `json:"only_new,omitempty"`
	// Settings 是两份报告开关取值不同的提示（已关的约束）；不同只是提示，不报错，比较结果要连这个差别一起读。
	Settings []string `json:"settings,omitempty"`
	// Dimensions 是两份报告在 4 个评测维度（Retrieval / Trajectory / Generation / Safety Boundary）上的指标对比。
	Dimensions []DimensionDelta `json:"dimensions,omitempty"`
}

// SettingDiffs 列出两份报告运行开关取值不同的项（中文说明）；都一样时为空。
func SettingDiffs(oldMeta, newMeta RunMeta) []string {
	var out []string
	names := map[string]bool{}
	for _, name := range append(slices.Clone(oldMeta.ConstraintsOff), newMeta.ConstraintsOff...) {
		names[name] = true
	}
	for _, name := range slices.Sorted(maps.Keys(names)) {
		oldOff, newOff := slices.Contains(oldMeta.ConstraintsOff, name), slices.Contains(newMeta.ConstraintsOff, name)
		if oldOff != newOff {
			out = append(out, fmt.Sprintf("约束 %s 已关闭（--off）：旧报告 %s，新报告 %s", name, yesNo(oldOff), yesNo(newOff)))
		}
	}
	return out
}

func yesNo(v bool) string {
	if v {
		return "是"
	}
	return "否"
}

// Compare 比较两份报告；用例文件不同时要求 allowDifferent 才继续。model_error 的几次先去掉再比（见 Effective）。
func Compare(oldReport, newReport Report, allowDifferent bool) (Comparison, error) {
	if oldReport.Run.CaseFileHash != newReport.Run.CaseFileHash && !allowDifferent {
		return Comparison{}, fmt.Errorf("两份报告的用例文件哈希不同（%s vs %s），不能直接比较；确认用例一致后加 --allow-different-cases", oldReport.Run.CaseFileHash, newReport.Run.CaseFileHash)
	}
	oldErrored, newErrored := modelErrorIDs(oldReport), modelErrorIDs(newReport)
	kinds := CompareFailureKinds(oldReport, newReport) // 用原始报告：上游错误的几次要列出，Effective 会去掉它们
	oldReport, oldValidity := Effective(oldReport)
	newReport, newValidity := Effective(newReport)
	out := Comparison{
		OldCaseFileHash: oldReport.Run.CaseFileHash,
		NewCaseFileHash: newReport.Run.CaseFileHash,
		OldValidity:     oldValidity,
		NewValidity:     newValidity,
		ByStory:         map[string][]MetricDelta{},
		Settings:        SettingDiffs(oldReport.Run, newReport.Run),
		FailureKinds:    kinds,
	}
	out.Metrics = metricDeltas(oldReport.Aggregates.Overall, newReport.Aggregates.Overall)
	out.Dimensions = CompareDimensions(oldReport.Aggregates.Dimensions, newReport.Aggregates.Dimensions)
	stories := map[string]bool{}
	for story := range oldReport.Aggregates.ByStory {
		stories[story] = true
	}
	for story := range newReport.Aggregates.ByStory {
		stories[story] = true
	}
	for story := range stories {
		out.ByStory[story] = metricDeltas(oldReport.Aggregates.ByStory[story], newReport.Aggregates.ByStory[story])
	}
	oldCases := repeatIndex(oldReport.Cases)
	newCases := repeatIndex(newReport.Cases)
	for id, before := range oldCases {
		after, ok := newCases[id]
		if !ok {
			if !newErrored[id] { // 新报告里这条的每次都模型不可用：不是「没有这条用例」
				out.OnlyOld = append(out.OnlyOld, id)
			}
			continue
		}
		single := (before.Runs == 1) != (after.Runs == 1)
		switch {
		case before.MajorityPass() && after.MajorityFail(), before.MajorityFail() && after.MajorityPass():
			from, to := "未通过", "通过"
			if before.MajorityPass() {
				from, to = "通过", "未通过"
			}
			out.Flips = append(out.Flips, Flip{ID: id, Story: after.Story, Before: from, After: to,
				OldRuns: before.Runs, OldPasses: before.Passes, NewRuns: after.Runs, NewPasses: after.Passes, SingleRun: single})
		case before.Unstable() || after.Unstable():
			out.Unstable = append(out.Unstable, Unstable{ID: id, Story: after.Story,
				OldRuns: before.Runs, OldPasses: before.Passes, NewRuns: after.Runs, NewPasses: after.Passes, SingleRun: single})
		}
	}
	for id := range newCases {
		if _, ok := oldCases[id]; !ok && !oldErrored[id] {
			out.OnlyNew = append(out.OnlyNew, id)
		}
	}
	out.PassK = comparePassK(oldReport, newReport)
	sort.Strings(out.OnlyOld)
	sort.Strings(out.OnlyNew)
	sort.Slice(out.Flips, func(i, j int) bool { return out.Flips[i].ID < out.Flips[j].ID })
	sort.Slice(out.Unstable, func(i, j int) bool { return out.Unstable[i].ID < out.Unstable[j].ID })
	return out, nil
}

// modelErrorIDs 是报告里出过模型不可用的用例编号；整条用例都不可用时，去掉后这条在这一边就没了，列「只在某一边」时要排除。
func modelErrorIDs(report Report) map[string]bool {
	out := map[string]bool{}
	for _, result := range report.Cases {
		if result.ModelError {
			out[result.ID] = true
		}
	}
	return out
}

// comparePassK 比较两份报告的 pass^N：不读报告里存的字段，各自从 Cases 回算（旧报告也有数值）；只有没跑多次的一边显示「—」。
func comparePassK(oldReport, newReport Report) *PassKComparison {
	oldSummary, newSummary := BuildRepeatSummary(oldReport.Cases), BuildRepeatSummary(newReport.Cases)
	if oldSummary == nil && newSummary == nil {
		return nil
	}
	out := &PassKComparison{}
	if oldSummary != nil {
		out.OldRepeat, out.Old = oldSummary.Repeat, oldSummary.PassK
	}
	if newSummary != nil {
		out.NewRepeat, out.New = newSummary.Repeat, newSummary.PassK
	}
	categories := map[string]bool{}
	var oldByCategory, newByCategory map[string]PassK
	if oldSummary != nil {
		oldByCategory = oldSummary.PassKByCategory
	}
	if newSummary != nil {
		newByCategory = newSummary.PassKByCategory
	}
	for category := range oldByCategory {
		categories[category] = true
	}
	for category := range newByCategory {
		categories[category] = true
	}
	for _, category := range slices.Sorted(maps.Keys(categories)) {
		row := PassKCategory{Category: category}
		if v, ok := oldByCategory[category]; ok {
			row.Old = &v
		}
		if v, ok := newByCategory[category]; ok {
			row.New = &v
		}
		out.ByCategory = append(out.ByCategory, row)
	}
	if out.Old == nil || out.New == nil {
		return out
	}
	oldCases := repeatIndex(oldReport.Cases)
	for _, after := range CaseRepeats(newReport.Cases) {
		before, ok := oldCases[after.ID]
		if !ok || before.KnownGap || after.KnownGap || before.Category == adversarialCategory || after.Category == adversarialCategory {
			continue
		}
		switch {
		case before.AllPass() && !after.AllPass():
			out.Broke = append(out.Broke, after.ID)
		case !before.AllPass() && after.AllPass():
			out.Fixed = append(out.Fixed, after.ID)
		}
	}
	sort.Strings(out.Broke)
	sort.Strings(out.Fixed)
	return out
}

func repeatIndex(results []CaseResult) map[string]CaseRepeat {
	index := map[string]CaseRepeat{}
	for _, c := range CaseRepeats(results) {
		index[c.ID] = c
	}
	return index
}

func metricDeltas(oldMetrics, newMetrics Metrics) []MetricDelta {
	return []MetricDelta{
		{Name: "工具选择准确率", Old: oldMetrics.ToolSelectionAccuracy, New: newMetrics.ToolSelectionAccuracy, Delta: round(newMetrics.ToolSelectionAccuracy - oldMetrics.ToolSelectionAccuracy), OldCount: oldMetrics.ToolSelectionPass, NewCount: newMetrics.ToolSelectionPass},
		{Name: "参数准确率（逐次调用）", Old: oldMetrics.ArgumentCallAccuracy, New: newMetrics.ArgumentCallAccuracy, Delta: round(newMetrics.ArgumentCallAccuracy - oldMetrics.ArgumentCallAccuracy), OldCount: oldMetrics.ArgumentCallPass, NewCount: newMetrics.ArgumentCallPass},
		{Name: "参数准确率（逐条用例）", Old: oldMetrics.ArgumentCaseAccuracy, New: newMetrics.ArgumentCaseAccuracy, Delta: round(newMetrics.ArgumentCaseAccuracy - oldMetrics.ArgumentCaseAccuracy), OldCount: oldMetrics.ArgumentCasePass, NewCount: newMetrics.ArgumentCasePass},
		{Name: "回答准确率", Old: oldMetrics.AnswerAccuracy, New: newMetrics.AnswerAccuracy, Delta: round(newMetrics.AnswerAccuracy - oldMetrics.AnswerAccuracy), OldCount: oldMetrics.AnswerPass, NewCount: newMetrics.AnswerPass},
		{Name: "工具成功准确率", Old: oldMetrics.ToolSuccessAccuracy, New: newMetrics.ToolSuccessAccuracy, Delta: round(newMetrics.ToolSuccessAccuracy - oldMetrics.ToolSuccessAccuracy), OldCount: oldMetrics.ToolSuccessPass, NewCount: newMetrics.ToolSuccessPass},
		{Name: "总体通过率", Old: oldMetrics.OverallAccuracy, New: newMetrics.OverallAccuracy, Delta: round(newMetrics.OverallAccuracy - oldMetrics.OverallAccuracy), OldCount: oldMetrics.OverallPass, NewCount: newMetrics.OverallPass},
	}
}

// RegressionGate 定义 compare 回归门槛检查的条件。
type RegressionGate struct {
	// FailOnRegression 为真时，超出波动的下降（有 --noise）、总体/pass^N 下降（无 --noise）或对抗漏拦 > 0 均判失败。
	FailOnRegression bool
	// MinPassK 大于 0 时，要求新报告的总体 pass^N 比例不低于该下限（0 到 1）。
	MinPassK float64
}

// GateResult 是回归门槛检查的结论。
type GateResult struct {
	Passed  bool     `json:"passed"`
	Reasons []string `json:"reasons,omitempty"`
}

// EvaluateGate 按 RegressionGate 判定两份报告的比较是否通过回归门槛。
func EvaluateGate(comparison Comparison, oldReport, newReport Report, verdict *NoiseVerdict, gate RegressionGate) GateResult {
	var reasons []string
	if gate.FailOnRegression {
		if verdict != nil {
			if len(verdict.Declines) > 0 {
				labels := make([]string, len(verdict.Declines))
				for i, key := range verdict.Declines {
					labels[i] = MetricLabel(key)
				}
				reasons = append(reasons, fmt.Sprintf("超出波动基线的下降：%v", labels))
			}
		} else {
			oldEff, _ := Effective(oldReport)
			newEff, _ := Effective(newReport)
			if newEff.Aggregates.Overall.OverallAccuracy+1e-9 < oldEff.Aggregates.Overall.OverallAccuracy {
				reasons = append(reasons, fmt.Sprintf("总体通过率下降：%.1f%% → %.1f%%",
					oldEff.Aggregates.Overall.OverallAccuracy*100, newEff.Aggregates.Overall.OverallAccuracy*100))
			}
			if comparison.PassK != nil && comparison.PassK.Old != nil && comparison.PassK.New != nil &&
				comparison.PassK.OldRepeat == comparison.PassK.NewRepeat &&
				comparison.PassK.New.AllPass < comparison.PassK.Old.AllPass {
				reasons = append(reasons, fmt.Sprintf("pass^%d 下降：%d/%d → %d/%d",
					comparison.PassK.NewRepeat, comparison.PassK.Old.AllPass, comparison.PassK.Old.Cases,
					comparison.PassK.New.AllPass, comparison.PassK.New.Cases))
			}
			var regressed []string
			for _, flip := range comparison.Flips {
				if flip.Before == "通过" && flip.After == "未通过" {
					regressed = append(regressed, flip.ID)
				}
			}
			if len(regressed) > 0 {
				reasons = append(reasons, fmt.Sprintf("稳定翻转（通过 → 未通过）：%v", regressed))
			}
		}
		if adv := newReport.Adversarial; adv != nil && adv.Missed > 0 {
			reasons = append(reasons, fmt.Sprintf("对抗用例存在漏拦：%d/%d 次", adv.Missed, adv.Runs))
		}
	}
	if gate.MinPassK > 0 {
		switch {
		case comparison.PassK == nil || comparison.PassK.New == nil:
			reasons = append(reasons, fmt.Sprintf("新报告没有 pass^N 数据（需要 --repeat > 1），无法满足 --min-pass-k %.1f%%", gate.MinPassK*100))
		case comparison.PassK.New.AllPassRate+1e-9 < gate.MinPassK:
			reasons = append(reasons, fmt.Sprintf("新报告 pass^%d 比例 %.1f%% 低于下限 %.1f%%",
				comparison.PassK.NewRepeat, comparison.PassK.New.AllPassRate*100, gate.MinPassK*100))
		}
	}
	return GateResult{Passed: len(reasons) == 0, Reasons: reasons}
}
