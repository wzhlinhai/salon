package eval

// CaseRepeat 是一条用例所有运行（--repeat 的每一次）合起来的通过情况；只跑一次的用例 Runs 为 1。
type CaseRepeat struct {
	ID       string  `json:"id"`
	Story    string  `json:"story,omitempty"`
	KnownGap bool    `json:"known_gap,omitempty"`
	Runs     int     `json:"runs"`
	Passes   int     `json:"passes"`
	PassRate float64 `json:"pass_rate"`
}

// MajorityPass 为真表示通过次数严格过半；各一半（如 1/2）既不算多数通过也不算多数不过。
func (c CaseRepeat) MajorityPass() bool { return c.Passes*2 > c.Runs }

// MajorityFail 为真表示未通过次数严格过半。
func (c CaseRepeat) MajorityFail() bool { return c.Passes*2 < c.Runs }

// Unstable 为真表示这条用例有过有不过。
func (c CaseRepeat) Unstable() bool { return c.Passes > 0 && c.Passes < c.Runs }

// RepeatSummary 是每条用例跑多次时的通过率：总体按次数算，另给多数通过的用例数。已知缺口用例不计入总体，只列在 Cases 里。
type RepeatSummary struct {
	Repeat            int          `json:"repeat"`
	Cases             int          `json:"cases"`
	Runs              int          `json:"runs"`
	PassRuns          int          `json:"pass_runs"`
	PassRate          float64      `json:"pass_rate"`
	MajorityPassCases int          `json:"majority_pass_cases"`
	UnstableCases     int          `json:"unstable_cases"`
	PerCase           []CaseRepeat `json:"per_case"`
}

type repeatJob struct {
	c   Case
	run int
}

// repeatJobs 把用例按次数展开：每条用例连续跑 repeat 次再换下一条；repeat 不大于 1 时每条一次，run 为 0。
func repeatJobs(cases []Case, repeat int) []repeatJob {
	if repeat <= 1 {
		jobs := make([]repeatJob, len(cases))
		for i, c := range cases {
			jobs[i] = repeatJob{c: c}
		}
		return jobs
	}
	jobs := make([]repeatJob, 0, len(cases)*repeat)
	for _, c := range cases {
		for run := 1; run <= repeat; run++ {
			jobs = append(jobs, repeatJob{c: c, run: run})
		}
	}
	return jobs
}

// CaseRepeats 按用例 id 合并各次运行（按第一次出现的顺序）；旧报告和只跑一次的报告每条用例一次。
func CaseRepeats(results []CaseResult) []CaseRepeat {
	var out []CaseRepeat
	index := map[string]int{}
	for _, result := range results {
		i, ok := index[result.ID]
		if !ok {
			i = len(out)
			index[result.ID] = i
			out = append(out, CaseRepeat{ID: result.ID, Story: result.Story, KnownGap: result.KnownGap})
		}
		out[i].Runs++
		if result.Overall {
			out[i].Passes++
		}
	}
	for i := range out {
		out[i].PassRate = float64(out[i].Passes) / float64(out[i].Runs)
	}
	return out
}

// BuildRepeatSummary 汇总每条用例跑多次的通过率；没有哪条带 run（只跑一次）时返回 nil。
func BuildRepeatSummary(results []CaseResult) *RepeatSummary {
	repeat := 0
	for _, result := range results {
		repeat = max(repeat, result.Run)
	}
	if repeat == 0 {
		return nil
	}
	out := &RepeatSummary{Repeat: repeat, PerCase: CaseRepeats(results)}
	for _, c := range out.PerCase {
		if c.KnownGap {
			continue
		}
		out.Cases++
		out.Runs += c.Runs
		out.PassRuns += c.Passes
		if c.MajorityPass() {
			out.MajorityPassCases++
		}
		if c.Unstable() {
			out.UnstableCases++
		}
	}
	if out.Runs > 0 {
		out.PassRate = float64(out.PassRuns) / float64(out.Runs)
	}
	return out
}
