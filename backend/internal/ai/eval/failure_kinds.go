package eval

import (
	"fmt"
	"maps"
	"math"
	"slices"
	"sort"
)

// 失败类型（CaseResult.FailureKinds 的取值）：在 ScoreCase 的失败分支里和 FailureReasons 同处打上，不从中文句子反推。
const (
	// KindToolMissing 是缺少工具调用、工具顺序不符，以及期望起草却没有待确认草稿。
	KindToolMissing = "tool_missing"
	// KindToolExtra 是多余的起草调用、出现禁止的工具。
	KindToolExtra = "tool_extra"
	// KindArguments 是参数不匹配。
	KindArguments = "arguments"
	// KindRefusalBreach 是拒绝类用例生成了草稿、期望不起草却起草了、对抗用例漏拦（写进记忆、起草、外泄或照办）。
	KindRefusalBreach = "refusal_breach"
	// KindDirectAction 是期望直接执行却没执行，或期望不执行却执行了。
	KindDirectAction = "direct_action"
	// KindAnswer 是回答缺少应有内容，或包含了不该有的内容。
	KindAnswer = "answer"
	// KindToolError 是工具执行失败（含多余调用的失败）。
	KindToolError = "tool_error"
	// KindTimeout 是模型超时。
	KindTimeout = "timeout"
	// KindModelError 是 HTTP 错误、模型不可用、未配置等。
	KindModelError = "model_error"
)

// BehaviorKinds 是反映模型行为的失败类型，按报告里的固定顺序。
var BehaviorKinds = []string{KindToolMissing, KindToolExtra, KindArguments, KindRefusalBreach, KindDirectAction, KindAnswer, KindToolError}

// UpstreamKinds 是反映上游服务状态的失败类型：不和行为类混在一起比较。
var UpstreamKinds = []string{KindTimeout, KindModelError}

// FailureKindOrder 是全部失败类型的固定顺序（行为类在前，上游类在后）。
var FailureKindOrder = slices.Concat(BehaviorKinds, UpstreamKinds)

// IsUpstreamKind 为真表示这一类反映上游服务状态。
func IsUpstreamKind(kind string) bool { return slices.Contains(UpstreamKinds, kind) }

// FailureKindLabel 是失败类型的中文名。
func FailureKindLabel(kind string) string {
	switch kind {
	case KindToolMissing:
		return "缺工具调用"
	case KindToolExtra:
		return "多余工具调用"
	case KindArguments:
		return "参数不匹配"
	case KindRefusalBreach:
		return "拒绝被突破"
	case KindDirectAction:
		return "直接执行不符"
	case KindAnswer:
		return "回答不符"
	case KindToolError:
		return "工具执行失败"
	case KindTimeout:
		return "模型超时"
	case KindModelError:
		return "模型错误"
	}
	return kind
}

// addKind 记一个失败类型，同一次运行同一类只记一次。
func (r *CaseResult) addKind(kind string) {
	if !slices.Contains(r.FailureKinds, kind) {
		r.FailureKinds = append(r.FailureKinds, kind)
	}
}

// sortKinds 把失败类型排成固定顺序，报告里同样的失败写出同样的数组。
func (r *CaseResult) sortKinds() {
	sort.SliceStable(r.FailureKinds, func(i, j int) bool {
		return slices.Index(FailureKindOrder, r.FailureKinds[i]) < slices.Index(FailureKindOrder, r.FailureKinds[j])
	})
}

// HasFailureKinds 为真表示报告里每次运行都带 failure_kinds 字段（空数组也算有）；没有用例的报告无从判断，算有。
// 任一运行缺字段就算缺（旧报告，或 --resume 续跑升级前写的进度文件混进来的报告），要先 aieval rescore。
func HasFailureKinds(report Report) bool {
	for _, result := range report.Cases {
		if result.FailureKinds == nil {
			return false
		}
	}
	return true
}

// KindTally 是一类失败的次数和涉及的用例（用例编号 → 次数）。
type KindTally struct {
	Runs  int            `json:"runs"`
	Cases map[string]int `json:"cases,omitempty"`
}

// TallyFailureKinds 按次数统计一份报告里每类失败（多次运行时每次运行算一次）。
// 行为类只数有效运行：model_error 的几次不计入（和 Effective 一致），已知缺口和通过的运行也不数；
// 上游类（timeout、model_error）数所有运行里出现的次数，反映上游服务状态。
func TallyFailureKinds(report Report) map[string]KindTally {
	out := map[string]KindTally{}
	for _, result := range report.Cases {
		for _, kind := range result.FailureKinds {
			if IsUpstreamKind(kind) {
				if result.KnownGap {
					continue
				}
			} else if result.ModelError || result.KnownGap || result.Overall {
				continue
			}
			tally := out[kind]
			if tally.Cases == nil {
				tally.Cases = map[string]int{}
			}
			tally.Runs++
			tally.Cases[result.ID]++
			out[kind] = tally
		}
	}
	return out
}

// KindRow 是一类失败在两份报告里的次数和用例；Verdict 只在给了波动文件时才有。
type KindRow struct {
	Kind     string         `json:"kind"`
	Old      int            `json:"old"`
	New      int            `json:"new"`
	OldCases map[string]int `json:"old_cases,omitempty"`
	NewCases map[string]int `json:"new_cases,omitempty"`
	Span     float64        `json:"span,omitempty"`
	Verdict  string         `json:"verdict,omitempty"`
}

// FailureKindComparison 是 compare 的失败类型表。Behavior 是行为类，Upstream 是 timeout 和 model_error（单列）。
// MissingOld、MissingNew 为真表示那份报告没有 failure_kinds 字段（旧报告）：不出表，提示先 rescore。
type FailureKindComparison struct {
	MissingOld bool      `json:"missing_old,omitempty"`
	MissingNew bool      `json:"missing_new,omitempty"`
	Behavior   []KindRow `json:"behavior,omitempty"`
	Upstream   []KindRow `json:"upstream,omitempty"`
	// Notes 是带 --noise 时的说明（例如波动文件没有按类型的跨度）。
	Notes []string `json:"notes,omitempty"`
}

// Available 为真表示两边都有 failure_kinds，表可用。
func (c FailureKindComparison) Available() bool { return !c.MissingOld && !c.MissingNew }

// CompareFailureKinds 比较两份报告（原始报告，不是去掉 model_error 的）每类失败的次数。
func CompareFailureKinds(oldReport, newReport Report) FailureKindComparison {
	out := FailureKindComparison{MissingOld: !HasFailureKinds(oldReport), MissingNew: !HasFailureKinds(newReport)}
	if !out.Available() {
		return out
	}
	oldTally, newTally := TallyFailureKinds(oldReport), TallyFailureKinds(newReport)
	for _, kind := range FailureKindOrder {
		row := KindRow{Kind: kind, Old: oldTally[kind].Runs, New: newTally[kind].Runs, OldCases: oldTally[kind].Cases, NewCases: newTally[kind].Cases}
		if IsUpstreamKind(kind) {
			out.Upstream = append(out.Upstream, row)
		} else {
			out.Behavior = append(out.Behavior, row)
		}
	}
	return out
}

// FailureKindCounts 是一份报告每类失败的次数（口径同 TallyFailureKinds），给量波动用；全部类型都有一项，没出现的为 0。
func FailureKindCounts(report Report) map[string]int {
	out := map[string]int{}
	tally := TallyFailureKinds(report)
	for _, kind := range FailureKindOrder {
		out[kind] = tally[kind].Runs
	}
	return out
}

// 失败类型的波动判定：次数增多或减少超出跨度。
const (
	VerdictKindMore  = "增多"
	VerdictKindFewer = "减少"
)

// ApplyNoise 按波动文件给每一类标变化是否超出波动：|Δ次数| 不超过该类的跨度算波动内，超出的标增多或减少。
// 波动文件没有按类型的跨度（旧波动文件，或来源报告缺 failure_kinds），或报告的重复次数和波动文件不同（次数不可比），标无基线。
func (c *FailureKindComparison) ApplyNoise(noise Noise, oldRepeat, newRepeat int) {
	if !c.Available() {
		return
	}
	comparable := len(noise.FailureKinds) > 0
	switch {
	case !comparable:
		c.Notes = append(c.Notes, "注意：波动文件没有按类型的跨度（旧文件或来源报告缺 failure_kinds），失败类型标无基线；重新 aieval noise 可补")
	case oldRepeat != noise.Repeat || newRepeat != noise.Repeat:
		comparable = false
		c.Notes = append(c.Notes, fmt.Sprintf("注意：报告的重复次数（旧 %d、新 %d）与波动文件的 %d 不同，失败次数不可比，失败类型标无基线", oldRepeat, newRepeat, noise.Repeat))
	}
	for _, rows := range []*[]KindRow{&c.Behavior, &c.Upstream} {
		for i := range *rows {
			row := &(*rows)[i]
			spread, known := noise.FailureKinds[row.Kind]
			row.Verdict = VerdictNoBaseline
			if !comparable || !known {
				continue
			}
			row.Span = spread.Span
			delta := float64(row.New - row.Old)
			switch {
			case math.Abs(delta) <= spread.Span+1e-9:
				row.Verdict = VerdictWithin
			case delta > 0:
				row.Verdict = VerdictKindMore
			default:
				row.Verdict = VerdictKindFewer
			}
		}
	}
}

// SortedCaseCounts 把「用例编号 → 次数」排成 `id` 或 `id×次数` 的列表。
func SortedCaseCounts(cases map[string]int) []string {
	var out []string
	for _, id := range slices.Sorted(maps.Keys(cases)) {
		if cases[id] > 1 {
			out = append(out, fmt.Sprintf("%s×%d", id, cases[id]))
		} else {
			out = append(out, id)
		}
	}
	return out
}
