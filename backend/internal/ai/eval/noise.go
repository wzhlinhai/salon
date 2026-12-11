package eval

import (
	"fmt"
	"maps"
	"math"
	"slices"
	"sort"
	"strings"
	"time"
)

// MaxModelErrorPercent 是单边「模型不可用」次数占总次数的上限（百分比）：超过就认为这一边有效次数不足、要重跑。
// 2% 约 7 次（355 次对话里），再多就可能把一两个类别整个拉低，比较结果不可信。
const MaxModelErrorPercent = 2

// Validity 是一份报告里有效次数的统计：model_error 的那几次不算有效，按用例编号列出。
type Validity struct {
	Total int `json:"total"`
	Valid int `json:"valid"`
	// Errored 是模型不可用的那几次：只跑一次的写用例编号，--repeat 的写「编号#第几次」。
	Errored []string `json:"errored,omitempty"`
}

// Insufficient 为真表示模型不可用的次数超过总次数的 MaxModelErrorPercent。
func (v Validity) Insufficient() bool {
	return len(v.Errored)*100 > v.Total*MaxModelErrorPercent
}

// Effective 去掉报告里 model_error 的几次，按剩下的次数重算汇总（总体、各故事、各类别、延迟、重复汇总），返回有效次数统计。
// 一次都没有 model_error 时原样返回。原报告不动；旧报告本来就有 model_error 字段，不用迁移。
func Effective(report Report) (Report, Validity) {
	valid := Validity{Total: len(report.Cases)}
	kept := make([]CaseResult, 0, len(report.Cases))
	for _, result := range report.Cases {
		if result.ModelError {
			name := result.ID
			if result.Run > 0 {
				name = jobKey(result.ID, result.Run)
			}
			valid.Errored = append(valid.Errored, name)
			continue
		}
		kept = append(kept, result)
	}
	sort.Strings(valid.Errored)
	valid.Valid = len(kept)
	if len(valid.Errored) == 0 {
		return report, valid // 没有模型不可用的次数：照报告里存的汇总，不重算
	}
	report.Cases = kept
	report.Aggregates = Aggregate(kept, false)
	report.KnownGaps = Aggregate(kept, true)
	report.Repeat = BuildRepeatSummary(kept)
	return report, valid
}

// 指标的稳定名字（波动文件里的键）；各类别通过率的键是 CategoryKeyPrefix 加类别名。
const (
	MetricOverall       = "overall_pass_rate"
	MetricToolSelection = "tool_selection_accuracy"
	MetricArgumentCall  = "argument_call_accuracy"
	MetricAnswer        = "answer_accuracy"
	MetricPassK         = "pass_k_all_pass"
	MetricLatencyP50    = "latency_p50_ms"
	MetricFirstReplyP50 = "first_reply_p50_ms"
	CategoryKeyPrefix   = "category:"
)

// MetricLabel 是指标的中文名。
func MetricLabel(key string) string {
	switch key {
	case MetricOverall:
		return "总体通过率"
	case MetricToolSelection:
		return "工具选择"
	case MetricArgumentCall:
		return "参数（逐次调用）"
	case MetricAnswer:
		return "回答"
	case MetricPassK:
		return "pass^N 全对用例数"
	case MetricLatencyP50:
		return "耗时中位数(ms)"
	case MetricFirstReplyP50:
		return "首字中位数(ms)"
	}
	if name, ok := strings.CutPrefix(key, CategoryKeyPrefix); ok {
		return "类别 " + name + " 通过率"
	}
	return key
}

// LowerIsBetter 为真表示这项指标越小越好（耗时类）；变长算下降。
func LowerIsBetter(key string) bool { return key == MetricLatencyP50 || key == MetricFirstReplyP50 }

// IsRate 为真表示这项指标是 0 到 1 的比例（打印成百分比）。
func IsRate(key string) bool {
	_, category := strings.CutPrefix(key, CategoryKeyPrefix)
	return category || key == MetricOverall || key == MetricToolSelection || key == MetricArgumentCall || key == MetricAnswer
}

// ReportMetrics 是一份报告的各项指标值（先去掉 model_error 的几次）：比例用 0 到 1，pass^N 是全对用例数，耗时是毫秒。
// 没有数的项（旧报告没有耗时、没跑多次没有 pass^N）不出现。
func ReportMetrics(report Report) map[string]float64 {
	report, _ = Effective(report)
	overall := report.Aggregates.Overall
	out := map[string]float64{
		MetricOverall:       overall.OverallAccuracy,
		MetricToolSelection: overall.ToolSelectionAccuracy,
		MetricArgumentCall:  overall.ArgumentCallAccuracy,
		MetricAnswer:        overall.AnswerAccuracy,
	}
	for category, metrics := range report.Aggregates.ByCategory {
		out[CategoryKeyPrefix+category] = metrics.OverallAccuracy
	}
	if report.Repeat != nil && report.Repeat.PassK != nil {
		out[MetricPassK] = float64(report.Repeat.PassK.AllPass)
	}
	if latency := report.Aggregates.Latency; latency != nil {
		if latency.TotalMS != nil {
			out[MetricLatencyP50] = float64(latency.TotalMS.P50)
		}
		if latency.FirstReplyMS != nil {
			out[MetricFirstReplyP50] = float64(latency.FirstReplyMS.P50)
		}
	}
	return out
}

// NoiseSource 是波动文件的一份来源报告。
type NoiseSource struct {
	Path         string    `json:"path"`
	GitCommit    string    `json:"git_commit,omitempty"`
	Timestamp    time.Time `json:"timestamp"`
	CaseFileHash string    `json:"case_file_hash"`
	Repeat       int       `json:"repeat,omitempty"`
	// ValidRuns 和 ModelErrorRuns 是这份报告的有效次数和模型不可用次数。
	ValidRuns      int `json:"valid_runs"`
	ModelErrorRuns int `json:"model_error_runs"`
}

// NoiseRange 是一项指标在各份来源报告之间的范围；Values 按来源顺序。
type NoiseRange struct {
	Min    float64   `json:"min"`
	Max    float64   `json:"max"`
	Span   float64   `json:"span"`
	Values []float64 `json:"values"`
}

// Noise 是正常波动基线：同一提交、同一份用例文件多次实跑的各项指标范围。compare --noise 用它判断差值算不算波动。
type Noise struct {
	CaseFileHash string `json:"case_file_hash"`
	// Repeat 是来源报告的重复次数 N（各份必须一致）：pass^N 的跨度只对同一个 N 成立。
	Repeat  int                   `json:"repeat,omitempty"`
	Sources []NoiseSource         `json:"sources"`
	Metrics map[string]NoiseRange `json:"metrics"`
	// FailureKinds 是每类失败次数（行为类和上游类，口径见 TallyFailureKinds）在各份来源报告之间的范围；
	// 来源报告缺 failure_kinds 字段（旧报告）时没有这一项，compare --noise 的失败类型表标无基线。
	FailureKinds map[string]NoiseRange `json:"failure_kinds,omitempty"`
}

// NoiseInput 是一份来源报告和它的路径。
type NoiseInput struct {
	Path   string
	Report Report
}

// BuildNoise 汇总至少两份实跑报告的各项指标范围。用例文件哈希不同直接报错；提交不同、有效次数不足只返回注意（照算）。
// 各份报告的重复次数必须一致，不同报错。某项指标只要有一份报告没有（如没有耗时），就整项不列，notes 里写明哪项、缺在哪份。
// 只有 2 份也照算，但跨度可能偏窄，给一条注意。
func BuildNoise(inputs []NoiseInput) (Noise, []string, error) {
	if len(inputs) < 2 {
		return Noise{}, nil, fmt.Errorf("至少需要 2 份报告才能量波动，收到 %d 份", len(inputs))
	}
	out := Noise{CaseFileHash: inputs[0].Report.Run.CaseFileHash, Repeat: inputs[0].Report.Run.Repeat, Metrics: map[string]NoiseRange{}}
	var notes []string
	var withoutKinds []string
	if len(inputs) == 2 {
		notes = append(notes, "注意：只有 2 份，跨度可能偏窄，建议至少 3 份")
	}
	commits := map[string]bool{}
	perReport := make([]map[string]float64, len(inputs))
	for i, in := range inputs {
		meta := in.Report.Run
		if meta.CaseFileHash != out.CaseFileHash {
			return Noise{}, nil, fmt.Errorf("%s 的用例文件哈希 %s 与 %s 的 %s 不同，不能放在一起量波动", in.Path, meta.CaseFileHash, inputs[0].Path, out.CaseFileHash)
		}
		if meta.Repeat != out.Repeat {
			return Noise{}, nil, fmt.Errorf("%s 的重复次数 %d 与 %s 的 %d 不同，pass^N 的跨度只对同一个 N 成立，不能放在一起量波动", in.Path, meta.Repeat, inputs[0].Path, out.Repeat)
		}
		_, validity := Effective(in.Report)
		out.Sources = append(out.Sources, NoiseSource{Path: in.Path, GitCommit: meta.GitCommit, Timestamp: meta.Timestamp, CaseFileHash: meta.CaseFileHash,
			Repeat: meta.Repeat, ValidRuns: validity.Valid, ModelErrorRuns: len(validity.Errored)})
		if validity.Insufficient() {
			notes = append(notes, fmt.Sprintf("%s 有效次数不足（模型不可用 %d/%d 次，超过 %d%%），建议重跑这份", in.Path, len(validity.Errored), validity.Total, MaxModelErrorPercent))
		}
		commits[meta.GitCommit] = true
		if !HasFailureKinds(in.Report) {
			withoutKinds = append(withoutKinds, in.Path)
		}
		perReport[i] = ReportMetrics(in.Report)
	}
	if len(commits) > 1 {
		notes = append(notes, fmt.Sprintf("注意：各份报告的 git_commit 不同（%v），照算；确认它们跑的是同一份代码", slices.Sorted(maps.Keys(commits))))
	}
	all := map[string]bool{}
	for _, metrics := range perReport {
		for key := range metrics {
			all[key] = true
		}
	}
	for _, key := range slices.Sorted(maps.Keys(all)) {
		values := make([]float64, 0, len(inputs))
		var missing []string
		for i, metrics := range perReport {
			value, ok := metrics[key]
			if !ok {
				missing = append(missing, inputs[i].Path)
				continue
			}
			values = append(values, value)
		}
		if len(missing) > 0 {
			notes = append(notes, fmt.Sprintf("注意：指标「%s」没有进基线，缺它的报告：%s", MetricLabel(key), strings.Join(missing, "、")))
			continue
		}
		low, high := slices.Min(values), slices.Max(values)
		out.Metrics[key] = NoiseRange{Min: low, Max: high, Span: round(high - low), Values: values}
	}
	if len(withoutKinds) > 0 {
		notes = append(notes, fmt.Sprintf("注意：失败类型没有进基线，缺 failure_kinds 字段的报告：%s（先 aieval rescore）", strings.Join(withoutKinds, "、")))
	} else {
		out.FailureKinds = failureKindRanges(inputs)
	}
	return out, notes, nil
}

// failureKindRanges 算每类失败次数在各份报告之间的最小、最大值和跨度。
func failureKindRanges(inputs []NoiseInput) map[string]NoiseRange {
	counts := make([]map[string]int, len(inputs))
	for i, in := range inputs {
		counts[i] = FailureKindCounts(in.Report)
	}
	out := map[string]NoiseRange{}
	for _, kind := range FailureKindOrder {
		values := make([]float64, len(inputs))
		for i := range inputs {
			values[i] = float64(counts[i][kind])
		}
		low, high := slices.Min(values), slices.Max(values)
		out[kind] = NoiseRange{Min: low, Max: high, Span: high - low, Values: values}
	}
	return out
}

// 波动判定结果。
const (
	VerdictWithin     = "波动内"
	VerdictDecline    = "下降"
	VerdictRise       = "上升"
	VerdictNoBaseline = "无基线"
)

// NoiseRow 是 compare --noise 里一项指标的判定。
type NoiseRow struct {
	Key string `json:"key"`
	// Missing 是缺这项指标的一边（「旧报告」或「新报告」）；两边都有时为空。缺的一边 Old 或 New 是 0，Delta 不算。
	Missing string  `json:"missing,omitempty"`
	Old     float64 `json:"old"`
	New     float64 `json:"new"`
	Delta   float64 `json:"delta"`
	Span    float64 `json:"span"`
	Verdict string  `json:"verdict"`
}

// NoiseVerdict 是 compare --noise 的整体判定。
type NoiseVerdict struct {
	Rows  []NoiseRow `json:"rows"`
	Notes []string   `json:"notes,omitempty"`
	// Declines 是超出波动的下降指标（键）；为空就是「没有超出波动的下降」。
	Declines []string `json:"declines,omitempty"`
}

// JudgeNoise 按波动基线判定新旧两份报告每项指标的差值：|Δ| 不超过该项的 span 算波动内，超出的按方向算下降或上升
// （耗时类变长算下降）；基线里没有的指标标无基线。用例文件哈希和基线不同时报错，allowDifferent 时只返回注意。
func JudgeNoise(oldReport, newReport Report, noise Noise, allowDifferent bool) (NoiseVerdict, error) {
	var out NoiseVerdict
	for _, side := range []struct{ name, hash string }{{"旧报告", oldReport.Run.CaseFileHash}, {"新报告", newReport.Run.CaseFileHash}} {
		if side.hash == noise.CaseFileHash {
			continue
		}
		message := fmt.Sprintf("波动文件的用例文件哈希 %s 与%s的 %s 不同，波动范围可能不适用", noise.CaseFileHash, side.name, side.hash)
		if !allowDifferent {
			return NoiseVerdict{}, fmt.Errorf("%s；确认用例一致后加 --allow-different-cases，或重新量波动", message)
		}
		out.Notes = append(out.Notes, "注意："+message)
	}
	oldMetrics, newMetrics := ReportMetrics(oldReport), ReportMetrics(newReport)
	passKComparable := true
	for _, side := range []struct {
		name   string
		repeat int
	}{{"旧报告", oldReport.Run.Repeat}, {"新报告", newReport.Run.Repeat}} {
		if side.repeat != noise.Repeat {
			passKComparable = false
			out.Notes = append(out.Notes, fmt.Sprintf("注意：%s的重复次数 %d 与波动文件的 %d 不同，pass^N 标无基线", side.name, side.repeat, noise.Repeat))
		}
	}
	keys := map[string]bool{}
	for key := range oldMetrics {
		keys[key] = true
	}
	for key := range newMetrics {
		keys[key] = true
	}
	for _, key := range slices.Sorted(maps.Keys(keys)) {
		oldValue, inOld := oldMetrics[key]
		newValue, inNew := newMetrics[key]
		row := NoiseRow{Key: key, Old: oldValue, New: newValue}
		spread, known := noise.Metrics[key]
		row.Span = spread.Span
		switch {
		case !inOld || !inNew:
			row.Missing = "旧报告"
			if inOld {
				row.Missing = "新报告"
			}
			row.Verdict = VerdictNoBaseline
			out.Notes = append(out.Notes, fmt.Sprintf("注意：指标「%s」只有一边有，%s缺，标无基线", MetricLabel(key), row.Missing))
		case !known || key == MetricPassK && !passKComparable:
			row.Delta = round(newValue - oldValue)
			row.Verdict = VerdictNoBaseline
		default:
			row.Delta = round(newValue - oldValue)
			switch {
			case math.Abs(row.Delta) <= spread.Span+1e-9:
				row.Verdict = VerdictWithin
			case (row.Delta > 0) != LowerIsBetter(key):
				row.Verdict = VerdictRise
			default:
				row.Verdict = VerdictDecline
				out.Declines = append(out.Declines, key)
			}
		}
		out.Rows = append(out.Rows, row)
	}
	return out, nil
}
