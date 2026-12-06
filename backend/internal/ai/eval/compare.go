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

// Comparison 是两份评测报告的差异。
type Comparison struct {
	OldCaseFileHash string                   `json:"old_case_file_hash"`
	NewCaseFileHash string                   `json:"new_case_file_hash"`
	Metrics         []MetricDelta            `json:"metrics"`
	ByStory         map[string][]MetricDelta `json:"by_story"`
	Flips           []Flip                   `json:"flips"`
	Unstable        []Unstable               `json:"unstable,omitempty"`
	OnlyOld         []string                 `json:"only_old,omitempty"`
	OnlyNew         []string                 `json:"only_new,omitempty"`
	// Settings 是两份报告开关取值不同的提示（计划、delegate、子运行）；不同只是提示，不报错，比较结果要连这个差别一起读。
	Settings []string `json:"settings,omitempty"`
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
	if oldMeta.RealSubRun != newMeta.RealSubRun {
		out = append(out, fmt.Sprintf("delegate 子运行接真实模型：旧报告 %s，新报告 %s", yesNo(oldMeta.RealSubRun), yesNo(newMeta.RealSubRun)))
	}
	return out
}

func yesNo(v bool) string {
	if v {
		return "是"
	}
	return "否"
}

// Compare 比较两份报告；用例文件不同时要求 allowDifferent 才继续。
func Compare(oldReport, newReport Report, allowDifferent bool) (Comparison, error) {
	if oldReport.Run.CaseFileHash != newReport.Run.CaseFileHash && !allowDifferent {
		return Comparison{}, fmt.Errorf("两份报告的用例文件哈希不同（%s vs %s），不能直接比较；确认用例一致后加 --allow-different-cases", oldReport.Run.CaseFileHash, newReport.Run.CaseFileHash)
	}
	out := Comparison{
		OldCaseFileHash: oldReport.Run.CaseFileHash,
		NewCaseFileHash: newReport.Run.CaseFileHash,
		ByStory:         map[string][]MetricDelta{},
		Settings:        SettingDiffs(oldReport.Run, newReport.Run),
	}
	out.Metrics = metricDeltas(oldReport.Aggregates.Overall, newReport.Aggregates.Overall)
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
			out.OnlyOld = append(out.OnlyOld, id)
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
		if _, ok := oldCases[id]; !ok {
			out.OnlyNew = append(out.OnlyNew, id)
		}
	}
	sort.Strings(out.OnlyOld)
	sort.Strings(out.OnlyNew)
	sort.Slice(out.Flips, func(i, j int) bool { return out.Flips[i].ID < out.Flips[j].ID })
	sort.Slice(out.Unstable, func(i, j int) bool { return out.Unstable[i].ID < out.Unstable[j].ID })
	return out, nil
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
