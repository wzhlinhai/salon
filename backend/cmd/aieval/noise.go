package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/wzhlinhai/salon/backend/internal/ai/eval"
)

const noiseUsage = "usage: aieval noise 报告1.json 报告2.json [报告3.json …] --out 波动.json"

// noiseArgs 解析 aieval noise：至少两份报告，--out 必填。
func noiseArgs(args []string) (files []string, out string, err error) {
	for i := 0; i < len(args); i++ {
		switch arg := args[i]; {
		case arg == "--out":
			if i+1 >= len(args) {
				return nil, "", errors.New("--out 需要文件路径")
			}
			i++
			out = args[i]
		case strings.HasPrefix(arg, "--out="):
			out = strings.TrimPrefix(arg, "--out=")
		case strings.HasPrefix(arg, "-"):
			return nil, "", fmt.Errorf("未知参数 %s", arg)
		default:
			files = append(files, arg)
		}
	}
	if len(files) < 2 || out == "" {
		return nil, "", errors.New(noiseUsage)
	}
	return files, out, nil
}

// noiseReports 汇总多份同提交、同用例文件的实跑报告，打印各指标各份的值和跨度，写出波动文件。
func noiseReports(files []string, outPath string) error {
	inputs := make([]eval.NoiseInput, len(files))
	for i, path := range files {
		inputs[i].Path = path
		if err := readJSON(path, &inputs[i].Report); err != nil {
			return err
		}
	}
	noise, notes, err := eval.BuildNoise(inputs)
	if err != nil {
		return err
	}
	for _, note := range notes {
		fmt.Println(note)
	}
	printNoise(noise)
	return writeJSON(outPath, noise)
}

func printNoise(noise eval.Noise) {
	fmt.Printf("波动基线：%d 份报告，用例文件 %s\n", len(noise.Sources), shortHash(noise.CaseFileHash))
	for i, source := range noise.Sources {
		fmt.Printf("  #%d %s  提交 %s  重复 %d 次  有效 %d 次（模型不可用 %d 次）\n", i+1, source.Path, shortHash(source.GitCommit), source.Repeat, source.ValidRuns, source.ModelErrorRuns)
	}
	keys := noiseKeys(noise)
	fmt.Printf("\n%-22s", "指标")
	for i := range noise.Sources {
		fmt.Printf(" %10s", fmt.Sprintf("#%d", i+1))
	}
	fmt.Printf(" %10s\n", "跨度")
	for _, key := range keys {
		spread := noise.Metrics[key]
		fmt.Printf("%-22s", eval.MetricLabel(key))
		for _, value := range spread.Values {
			fmt.Printf(" %10s", metricText(key, value))
		}
		fmt.Printf(" %10s\n", metricText(key, spread.Span))
	}
	if len(noise.FailureKinds) > 0 {
		fmt.Printf("\n%-22s", "失败次数（按类型）")
		for i := range noise.Sources {
			fmt.Printf(" %10s", fmt.Sprintf("#%d", i+1))
		}
		fmt.Printf(" %10s\n", "跨度")
		for _, kind := range eval.FailureKindOrder {
			spread := noise.FailureKinds[kind]
			fmt.Printf("%-22s", eval.FailureKindLabel(kind))
			for _, value := range spread.Values {
				fmt.Printf(" %10.0f", value)
			}
			fmt.Printf(" %10.0f\n", spread.Span)
		}
	}
}

// printFailureKinds 打印 compare 的失败类型表：按次数列旧 → 新和涉及的用例；timeout、model_error 单列在表下方。
// 任一边没有 failure_kinds 字段（旧报告）时不出表，提示先 rescore，不当成 0。withNoise 为真时加判定列。
func printFailureKinds(kinds eval.FailureKindComparison, withNoise bool) {
	if !kinds.Available() {
		for _, side := range []struct {
			name    string
			missing bool
		}{{"旧报告", kinds.MissingOld}, {"新报告", kinds.MissingNew}} {
			if side.missing {
				fmt.Printf("\n失败类型：%s没有 failure_kinds 字段（旧报告），先跑 aieval rescore 再比较；不当成 0\n", side.name)
			}
		}
		return
	}
	fmt.Println("\n失败类型（按次数，多次运行每次算一次；model_error 的几次不计入；已知缺口不计）")
	printKindRows(kinds.Behavior, withNoise)
	fmt.Println("上游状态（不和行为类混比；次数照列）")
	printKindRows(kinds.Upstream, withNoise)
	for _, note := range kinds.Notes {
		fmt.Println(note)
	}
}

func printKindRows(rows []eval.KindRow, withNoise bool) {
	for _, row := range rows {
		line := fmt.Sprintf("  %-14s %4d → %4d", eval.FailureKindLabel(row.Kind), row.Old, row.New)
		if withNoise {
			span := "—"
			if row.Verdict != eval.VerdictNoBaseline {
				span = fmt.Sprintf("%.0f", row.Span)
			}
			line += fmt.Sprintf("  跨度 %3s  %s", span, row.Verdict)
		}
		fmt.Println(line)
		for _, side := range []struct {
			name  string
			cases map[string]int
		}{{"旧", row.OldCases}, {"新", row.NewCases}} {
			if len(side.cases) > 0 {
				fmt.Printf("      %s：%s\n", side.name, strings.Join(eval.SortedCaseCounts(side.cases), ", "))
			}
		}
	}
}

// noiseKeys 按固定顺序列出指标：总体、三项准确率、pass^N、耗时，最后各类别。
func noiseKeys(noise eval.Noise) []string {
	var keys []string
	for _, key := range []string{eval.MetricOverall, eval.MetricToolSelection, eval.MetricArgumentCall, eval.MetricAnswer, eval.MetricPassK, eval.MetricLatencyP50, eval.MetricFirstReplyP50} {
		if _, ok := noise.Metrics[key]; ok {
			keys = append(keys, key)
		}
	}
	var categories []string
	for key := range noise.Metrics {
		if strings.HasPrefix(key, eval.CategoryKeyPrefix) {
			categories = append(categories, key)
		}
	}
	slices.Sort(categories)
	return append(keys, categories...)
}

// metricText 把一项指标的值写成文字：比例是百分比，耗时是毫秒，pass^N 是用例数。
func metricText(key string, value float64) string {
	if eval.IsRate(key) {
		return fmt.Sprintf("%.1f%%", value*100)
	}
	return fmt.Sprintf("%.0f", value)
}

// printValidity 打印两边的有效次数和模型不可用的用例；任一边不足 MaxModelErrorPercent 时打印醒目的一行。
func printValidity(comparison eval.Comparison) {
	fmt.Println("\n有效次数")
	for _, side := range []struct {
		name     string
		validity eval.Validity
	}{{"旧报告", comparison.OldValidity}, {"新报告", comparison.NewValidity}} {
		fmt.Printf("  %s：%s\n", side.name, validityText(side.validity))
		if len(side.validity.Errored) > 0 {
			fmt.Printf("    模型不可用的用例：%s\n", strings.Join(side.validity.Errored, ", "))
		}
		if side.validity.Insufficient() {
			fmt.Printf("  *** %s有效次数不足，重跑这一边（模型不可用超过总次数的 %d%%）***\n", side.name, eval.MaxModelErrorPercent)
		}
	}
}

// validityText 是「有效 352/355 次（模型不可用 3 次）」。
func validityText(v eval.Validity) string {
	return fmt.Sprintf("有效 %d/%d 次（模型不可用 %d 次）", v.Valid, v.Total, len(v.Errored))
}

// printNoiseVerdict 打印 compare --noise 的逐项判定和最后的结论。
func printNoiseVerdict(verdict eval.NoiseVerdict) {
	fmt.Println("\n按波动判定（|Δ| 不超过波动基线的跨度算波动内；耗时变长算下降）")
	for _, note := range verdict.Notes {
		fmt.Println(note)
	}
	for _, row := range verdict.Rows {
		span, delta, from, to := "—", "—", metricText(row.Key, row.Old), metricText(row.Key, row.New)
		switch row.Missing {
		case "旧报告":
			from = "—"
		case "新报告":
			to = "—"
		}
		if row.Missing == "" {
			delta = signedMetricText(row.Key, row.Delta)
		}
		if row.Verdict != eval.VerdictNoBaseline {
			span = metricText(row.Key, row.Span)
		}
		fmt.Printf("  %-22s %10s → %10s  Δ %10s  跨度 %10s  %s\n", eval.MetricLabel(row.Key), from, to, delta, span, row.Verdict)
	}
	if len(verdict.Declines) == 0 {
		fmt.Println("\n结论：没有超出波动的下降")
		return
	}
	labels := make([]string, len(verdict.Declines))
	for i, key := range verdict.Declines {
		labels[i] = eval.MetricLabel(key)
	}
	fmt.Printf("\n结论：超出波动的下降：%s\n", strings.Join(labels, "、"))
}

func signedMetricText(key string, value float64) string {
	if eval.IsRate(key) {
		return fmt.Sprintf("%+.1f%%", value*100)
	}
	return fmt.Sprintf("%+.0f", value)
}
