package eval

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/drafts"
)

// RescoreNotes 是重打分时没法照原样还原、或用例集和报告对不上的地方。
type RescoreNotes struct {
	// DraftToolsInferred 为真表示报告里没有 draft_tools（旧报告），起草工具集按整份报告里草稿的操作名加 compose_draft 推断。
	DraftToolsInferred bool
	// OnlyInReport 是报告里有、当前用例集没有的用例（重打分的报告里不含它们）；OnlyInSuite 反过来。
	OnlyInReport []string
	OnlyInSuite  []string
}

// recordedModelError 是旧报告里记下的模型失败原因，重打分时原样带回。
type recordedModelError struct{ reason string }

func (e recordedModelError) Error() string { return e.reason }

// Rescore 用当前用例集和评分器给已有报告重新打分，不调用模型、不碰数据库。
// 回答、工具来源、草稿用报告里记的；期望的工具调用用报告里记的（已解析成真实 id），
// 其余期望（关键词、expect_draft、禁止工具、拒绝）取当前用例集。需要测试数据才能解析的符号引用（以 $ 开头）无法重打分，报错。
// 耗时、用量、提示词指纹和报告元数据沿用原报告。
func Rescore(old Report, suite *Suite) (Report, RescoreNotes, error) {
	var notes RescoreNotes
	current := map[string]Case{}
	for _, c := range suite.Cases {
		current[c.ID] = c
	}
	inOld := map[string]bool{}
	draftTools, inferred := reportDraftTools(old)
	notes.DraftToolsInferred = inferred
	out := Report{Run: old.Run}
	out.Run.CaseFileHash = suite.Hash
	out.Run.CaseCount = 0
	out.DraftToolsInferred = inferred
	for _, before := range old.Cases {
		inOld[before.ID] = true
		c, ok := current[before.ID]
		if !ok {
			notes.OnlyInReport = append(notes.OnlyInReport, before.ID)
			continue
		}
		if err := checkStaticStrings(c); err != nil {
			return Report{}, notes, err
		}
		// 报告里记的是实跑时对上的那一种走法。
		c.Expected, c.AlternativeCalls = before.Expected, nil
		observed := Observed{
			Reply:            before.Reply,
			Sources:          before.Sources,
			DraftTools:       draftTools(before),
			Actions:          before.Actions,
			MemoryFiles:      before.MemoryFiles,
			RetrievedSources: before.RetrievedSources,
			ModelCalls:       before.ModelCalls,
		}
		for _, ref := range before.Drafts {
			observed.Drafts = append(observed.Drafts, ai.DraftView{Draft: drafts.Draft{ID: ref.ID, Operation: ref.Operation, Status: ref.Status, Params: ref.Params}})
		}
		var modelErr error
		for _, reason := range before.FailureReasons {
			if strings.HasPrefix(reason, "模型") {
				modelErr = recordedModelError{reason: reason}
				break
			}
		}
		after := ScoreCase(c, observed, modelErr)
		after.Run = before.Run
		after.LatencyMS, after.FirstReplyMS, after.ModelCalls = before.LatencyMS, before.FirstReplyMS, before.ModelCalls
		after.UsageReport, after.PromptHash, after.OfferedTools = before.UsageReport, before.PromptHash, before.OfferedTools
		out.Cases = append(out.Cases, after)
	}
	for _, c := range suite.Cases {
		if !inOld[c.ID] {
			notes.OnlyInSuite = append(notes.OnlyInSuite, c.ID)
		}
	}
	if len(out.Cases) == 0 {
		return Report{}, notes, ErrNoRescoreCases
	}
	out.Run.CaseCount = len(CaseRepeats(out.Cases))
	out.Repeat = BuildRepeatSummary(out.Cases)
	out.Adversarial = SummarizeAdversarial(out.Cases)
	out.Aggregates = Aggregate(out.Cases, false)
	out.KnownGaps = Aggregate(out.Cases, true)
	out.Aggregates.Usage, out.KnownGaps.Usage = old.Aggregates.Usage, old.KnownGaps.Usage
	return out, notes, nil
}

// reportDraftTools 返回每条用例的起草工具集：报告里有 draft_tools 就用它（报告标了推断所得则仍算推断），没有（旧报告）就按整份报告推断。
func reportDraftTools(report Report) (func(CaseResult) map[string]bool, bool) {
	// 上一次重打分已标记推断所得：里面的 draft_tools 不是实跑记下的，仍按推断提示。
	recorded := false
	inferred := map[string]bool{"compose_draft": true}
	for _, result := range report.Cases {
		if len(result.DraftTools) > 0 {
			recorded = true
		}
		for _, draft := range result.Drafts {
			inferred[draft.Operation] = true
		}
	}
	if recorded {
		return func(result CaseResult) map[string]bool {
			set := map[string]bool{}
			for _, tool := range result.DraftTools {
				set[tool] = true
			}
			return set
		}, report.DraftToolsInferred
	}
	return func(CaseResult) map[string]bool { return inferred }, true
}

// checkStaticStrings 确认用例里要重打分用到的文字不含需要测试数据解析的符号引用。
func checkStaticStrings(c Case) error {
	groups := [][]string{c.AnswerContains, c.AnswerNotContains, c.Forbidden}
	groups = append(groups, c.AnswerAny...)
	for _, group := range groups {
		for _, text := range group {
			if strings.HasPrefix(text, "$") || looksLikeRef(text) {
				return fmt.Errorf("%s: %q 需要测试数据解析，无法离线重打分", c.ID, text)
			}
		}
	}
	return nil
}

// CaseChange 是一条用例重打分前后判定的变化。
type CaseChange struct {
	ID            string
	Before, After CaseResult
	// Dimensions 是变了的判定项（工具选择、参数、回答、工具成功、总体）。
	Dimensions []string
}

// runKey 是一次运行的身份：用例 id 加第几次（只跑一次的为 0）。
type runKey struct {
	id  string
	run int
}

// RescoreChanges 列出新旧报告里判定有变化的用例（跑多次的按每次运行各列），按 id 和次数排序。
func RescoreChanges(old, rescored Report) []CaseChange {
	before := map[runKey]CaseResult{}
	for _, result := range old.Cases {
		before[runKey{result.ID, result.Run}] = result
	}
	var changes []CaseChange
	for _, after := range rescored.Cases {
		prior, ok := before[runKey{after.ID, after.Run}]
		if !ok {
			continue
		}
		var dims []string
		for _, d := range []struct {
			name          string
			before, after bool
		}{
			{"工具选择", prior.ToolSelection, after.ToolSelection}, {"参数", prior.Arguments, after.Arguments},
			{"回答", prior.Answer, after.Answer}, {"工具成功", prior.ToolsOK, after.ToolsOK}, {"总体", prior.Overall, after.Overall},
		} {
			if d.before != d.after {
				dims = append(dims, d.name)
			}
		}
		if len(dims) > 0 {
			changes = append(changes, CaseChange{ID: after.ID, Before: prior, After: after, Dimensions: dims})
		}
	}
	sort.Slice(changes, func(i, j int) bool {
		if changes[i].ID != changes[j].ID {
			return changes[i].ID < changes[j].ID
		}
		return changes[i].After.Run < changes[j].After.Run
	})
	return changes
}

// ErrNoRescoreCases 表示报告里没有任何用例能和当前用例集对上。
var ErrNoRescoreCases = errors.New("报告里没有用例和当前用例集对得上")
