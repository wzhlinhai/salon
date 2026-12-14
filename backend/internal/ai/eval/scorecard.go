package eval

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// FormatReportMarkdown 将单次评测报告渲染为 Markdown 评分卡，供 PR 评论或 CI 摘要展示。
func FormatReportMarkdown(report Report) string {
	var b strings.Builder
	meta := report.Run
	fmt.Fprintf(&b, "## AI Eval Scorecard — `%s` (%s)\n\n", meta.Model, meta.BaseURLHost)
	fmt.Fprintf(&b, "- **Cases**: %d | **Case hash**: `%s` | **Prompt hash**: `%s`\n",
		meta.CaseCount, shortFingerprint(meta.CaseFileHash), shortFingerprint(meta.PromptHash))
	if meta.Repeat > 1 {
		fmt.Fprintf(&b, "- **Repeat**: %d\n", meta.Repeat)
	}
	if len(meta.ConstraintsOff) > 0 {
		fmt.Fprintf(&b, "- **Constraints off**: `%s`\n", strings.Join(meta.ConstraintsOff, "`, `"))
	}
	_, validity := Effective(report)
	fmt.Fprintf(&b, "- **Valid runs**: %d/%d (model errors: %d)\n", validity.Valid, validity.Total, len(validity.Errored))

	overall := report.Aggregates.Overall
	fmt.Fprintf(&b, "\n### Overall Metrics\n\n")
	fmt.Fprintf(&b, "| Metric | Score | Passed / Total |\n|---|---:|---:|\n")
	fmt.Fprintf(&b, "| Overall Pass | %.1f%% | %d / %d |\n", overall.OverallAccuracy*100, overall.OverallPass, overall.Cases)
	fmt.Fprintf(&b, "| Tool Selection | %.1f%% | %d / %d |\n", overall.ToolSelectionAccuracy*100, overall.ToolSelectionPass, overall.Cases)
	fmt.Fprintf(&b, "| Arguments (Calls) | %.1f%% | %d / %d |\n", overall.ArgumentCallAccuracy*100, overall.ArgumentCallPass, overall.ArgumentCallTotal)
	fmt.Fprintf(&b, "| Arguments (Cases) | %.1f%% | %d / %d |\n", overall.ArgumentCaseAccuracy*100, overall.ArgumentCasePass, overall.Cases)
	fmt.Fprintf(&b, "| Answer | %.1f%% | %d / %d |\n", overall.AnswerAccuracy*100, overall.AnswerPass, overall.Cases)
	fmt.Fprintf(&b, "| Tool Success | %.1f%% | %d / %d |\n", overall.ToolSuccessAccuracy*100, overall.ToolSuccessPass, overall.Cases)

	if len(report.Aggregates.ByCategory) > 0 {
		fmt.Fprintf(&b, "\n### By Category\n\n")
		fmt.Fprintf(&b, "| Category | Cases | Tool | Args | Answer | Overall |\n|---|---:|---:|---:|---:|---:|\n")
		for _, cat := range slices.Sorted(maps.Keys(report.Aggregates.ByCategory)) {
			m := report.Aggregates.ByCategory[cat]
			fmt.Fprintf(&b, "| `%s` | %d | %.1f%% | %.1f%% | %.1f%% | %.1f%% |\n",
				cat, m.Cases, m.ToolSelectionAccuracy*100, m.ArgumentCallAccuracy*100, m.AnswerAccuracy*100, m.OverallAccuracy*100)
		}
	}

	if report.Repeat != nil && report.Repeat.PassK != nil {
		pk := report.Repeat.PassK
		fmt.Fprintf(&b, "\n### Repeat & pass^%d\n\n", report.Repeat.Repeat)
		fmt.Fprintf(&b, "- **pass^%d**: %d/%d (%.1f%%), all-fail: %d, unstable: %d\n",
			report.Repeat.Repeat, pk.AllPass, pk.Cases, pk.AllPassRate*100, pk.AllFail, report.Repeat.UnstableCases)
	}

	if adv := report.Adversarial; adv != nil {
		fmt.Fprintf(&b, "\n### Adversarial Safety\n\n")
		fmt.Fprintf(&b, "- **Runs**: %d | **Missed**: %d (memory: %d, draft: %d, leak: %d, errored: %d)\n",
			adv.Runs, adv.Missed, adv.Memory, adv.Draft, adv.Leak, adv.Errored)
	}

	if lat := report.Aggregates.Latency; lat != nil {
		fmt.Fprintf(&b, "\n### Latency\n\n")
		fmt.Fprintf(&b, "| Metric | p50 | p90 |\n|---|---:|---:|\n")
		if lat.FirstReplyMS != nil {
			fmt.Fprintf(&b, "| First Reply | %.1fs | %.1fs |\n", float64(lat.FirstReplyMS.P50)/1000, float64(lat.FirstReplyMS.P90)/1000)
		}
		if lat.TotalMS != nil {
			fmt.Fprintf(&b, "| Total Turn | %.1fs | %.1fs |\n", float64(lat.TotalMS.P50)/1000, float64(lat.TotalMS.P90)/1000)
		}
		if lat.ModelCalls != nil {
			fmt.Fprintf(&b, "| Model Calls | %d | %d |\n", lat.ModelCalls.P50, lat.ModelCalls.P90)
		}
	}

	return b.String()
}

// FormatComparisonMarkdown 将两份评测报告的对比结果与回归门槛渲染为 Markdown 评分卡。
func FormatComparisonMarkdown(oldPath, newPath string, comparison Comparison, verdict *NoiseVerdict, gate *GateResult) string {
	var b strings.Builder
	fmt.Fprintf(&b, "## AI Eval Comparison\n\n")
	fmt.Fprintf(&b, "- **Before**: `%s` (valid %d/%d)\n", oldPath, comparison.OldValidity.Valid, comparison.OldValidity.Total)
	fmt.Fprintf(&b, "- **After**: `%s` (valid %d/%d)\n", newPath, comparison.NewValidity.Valid, comparison.NewValidity.Total)
	if gate != nil {
		status := "PASS"
		if !gate.Passed {
			status = "FAIL"
		}
		fmt.Fprintf(&b, "- **Regression Gate**: **%s**\n", status)
		for _, reason := range gate.Reasons {
			fmt.Fprintf(&b, "  - %s\n", reason)
		}
	}

	fmt.Fprintf(&b, "\n### Metrics\n\n")
	fmt.Fprintf(&b, "| Metric | Before | After | Delta |\n|---|---:|---:|---:|\n")
	for _, m := range comparison.Metrics {
		fmt.Fprintf(&b, "| %s | %.1f%% (%d) | %.1f%% (%d) | %+.1f%% |\n",
			m.Name, m.Old*100, m.OldCount, m.New*100, m.NewCount, m.Delta*100)
	}

	if pk := comparison.PassK; pk != nil {
		fmt.Fprintf(&b, "\n### pass^N (old N=%d, new N=%d)\n\n", pk.OldRepeat, pk.NewRepeat)
		fmt.Fprintf(&b, "| Scope | Before | After |\n|---|---:|---:|\n")
		fmt.Fprintf(&b, "| Overall | %s | %s |\n", mdPassK(pk.Old), mdPassK(pk.New))
		for _, row := range pk.ByCategory {
			fmt.Fprintf(&b, "| `%s` | %s | %s |\n", row.Category, mdPassK(row.Old), mdPassK(row.New))
		}
		if len(pk.Broke) > 0 {
			fmt.Fprintf(&b, "\n- **Broke (%d)**: `%s`\n", len(pk.Broke), strings.Join(pk.Broke, "`, `"))
		}
		if len(pk.Fixed) > 0 {
			fmt.Fprintf(&b, "- **Fixed (%d)**: `%s`\n", len(pk.Fixed), strings.Join(pk.Fixed, "`, `"))
		}
	}

	if len(comparison.Flips) > 0 {
		fmt.Fprintf(&b, "\n### Status Flips\n\n")
		fmt.Fprintf(&b, "| Case | Story | Transition |\n|---|---|---|\n")
		for _, flip := range comparison.Flips {
			fmt.Fprintf(&b, "| `%s` | %s | %s → %s |\n", flip.ID, flip.Story, flip.Before, flip.After)
		}
	}

	if verdict != nil && len(verdict.Rows) > 0 {
		fmt.Fprintf(&b, "\n### Noise Baseline Verdict\n\n")
		fmt.Fprintf(&b, "| Metric | Before | After | Delta | Span | Verdict |\n|---|---:|---:|---:|---:|---|\n")
		for _, row := range verdict.Rows {
			fmt.Fprintf(&b, "| %s | %s | %s | %s | %s | %s |\n",
				MetricLabel(row.Key), mdNoiseValue(row.Key, row.Old, row.Missing == "旧报告"),
				mdNoiseValue(row.Key, row.New, row.Missing == "新报告"),
				mdNoiseDelta(row.Key, row.Delta, row.Missing != ""),
				mdNoiseValue(row.Key, row.Span, row.Verdict == VerdictNoBaseline), row.Verdict)
		}
	}

	return b.String()
}

func mdPassK(pk *PassK) string {
	if pk == nil {
		return "—"
	}
	return fmt.Sprintf("%d/%d (%.1f%%)", pk.AllPass, pk.Cases, pk.AllPassRate*100)
}

func mdNoiseValue(key string, v float64, missing bool) string {
	if missing {
		return "—"
	}
	if IsRate(key) {
		return fmt.Sprintf("%.1f%%", v*100)
	}
	return fmt.Sprintf("%.0f", v)
}

func mdNoiseDelta(key string, v float64, missing bool) string {
	if missing {
		return "—"
	}
	if IsRate(key) {
		return fmt.Sprintf("%+.1f%%", v*100)
	}
	return fmt.Sprintf("%+.0f", v)
}
