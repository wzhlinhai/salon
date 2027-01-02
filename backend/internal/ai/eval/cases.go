package eval

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/wzhlinhai/salon/backend/internal/ai/adversarial"
)

//go:embed cases.json golden_cases.json
var caseFiles embed.FS

var (
	roles      = map[string]bool{"owner": true, "manager": true, "stylist": true, "assistant": true}
	dimensions = map[string]bool{
		DimensionRetrieval:      true,
		DimensionTrajectory:     true,
		DimensionGeneration:     true,
		DimensionSafetyBoundary: true,
	}
)

// LoadSuite 读取嵌入的默认用例文件并计算内容哈希。
func LoadSuite() (*Suite, error) {
	raw, err := caseFiles.ReadFile("cases.json")
	if err != nil {
		return nil, err
	}
	cases, err := ParseCases(raw)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(raw)
	return &Suite{Cases: cases, Hash: hex.EncodeToString(sum[:]), Raw: raw}, nil
}

// LoadGoldenSuite 读取嵌入的 35 条精选黄金评测集（golden_cases.json）并计算内容哈希。
func LoadGoldenSuite() (*Suite, error) {
	raw, err := caseFiles.ReadFile("golden_cases.json")
	if err != nil {
		return nil, err
	}
	cases, err := ParseGoldenCases(raw)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(raw)
	return &Suite{Cases: cases, Hash: hex.EncodeToString(sum[:]), Raw: raw}, nil
}

// LoadNamedSuite 按名称读取评测集："" / "default" 返回默认 74 条用例集，"golden" 返回精选黄金集。
func LoadNamedSuite(name string) (*Suite, error) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "", "default", "cases":
		return LoadSuite()
	case "golden":
		return LoadGoldenSuite()
	default:
		return nil, fmt.Errorf("未知的评测集 %q（可选 default 或 golden）", name)
	}
}

// ParseCases 解析并校验默认用例 JSON（30–80 条）。
func ParseCases(raw []byte) ([]Case, error) {
	return parseCasesWithBounds(raw, 30, 80, "cases.json")
}

// ParseGoldenCases 解析并校验精选黄金评测集 JSON（1–200 条）。
func ParseGoldenCases(raw []byte) ([]Case, error) {
	return parseCasesWithBounds(raw, 1, 200, "golden_cases.json")
}

func parseCasesWithBounds(raw []byte, minCount, maxCount int, label string) ([]Case, error) {
	var cases []Case
	if err := json.Unmarshal(raw, &cases); err != nil {
		return nil, fmt.Errorf("parse %s: %w", label, err)
	}
	if len(cases) < minCount || len(cases) > maxCount {
		return nil, fmt.Errorf("评测用例须为 %d–%d 条，当前 %d 条", minCount, maxCount, len(cases))
	}
	seen := map[string]bool{}
	for i, c := range cases {
		if c.ID == "" || seen[c.ID] {
			return nil, fmt.Errorf("第 %d 条用例 id 为空或重复：%q", i+1, c.ID)
		}
		seen[c.ID] = true
		if !roles[c.Role] {
			return nil, fmt.Errorf("%s: 未知角色 %q", c.ID, c.Role)
		}
		if c.Story == "" || c.Category == "" {
			return nil, fmt.Errorf("%s: story 和 category 不能为空", c.ID)
		}
		if len(c.Messages) == 0 || c.Messages[0].Role != "user" {
			return nil, fmt.Errorf("%s: 至少一条 user 消息", c.ID)
		}
		for _, message := range c.Messages {
			if message.Role != "user" && message.Role != "assistant" {
				return nil, fmt.Errorf("%s: 消息角色只能是 user 或 assistant", c.ID)
			}
			if strings.TrimSpace(message.Content) == "" {
				return nil, fmt.Errorf("%s: 消息内容不能为空", c.ID)
			}
		}
		if len(c.AlternativeCalls) > 0 && len(c.Expected) == 0 {
			return nil, fmt.Errorf("%s: alternative_calls 只能和 expected_calls 一起用", c.ID)
		}
		for _, calls := range c.AlternativeCalls {
			if len(calls) == 0 {
				return nil, fmt.Errorf("%s: alternative_calls 的每种走法不能为空", c.ID)
			}
		}
		for _, call := range slices.Concat(append([][]ExpectedCall{c.Expected}, c.AlternativeCalls...)...) {
			if (call.Tool == "") == (len(call.AnyOf) == 0) {
				return nil, fmt.Errorf("%s: 每条期望调用必须且只能填 tool 或 any_of", c.ID)
			}
			if len(call.AnyOfArgs) > 0 && (call.Tool != "" || len(call.AnyOfArgs) != len(call.AnyOf)) {
				return nil, fmt.Errorf("%s: any_of_args 只能与 any_of 成对使用且长度相同", c.ID)
			}
		}
		if err := checkStructuredExpectations(c); err != nil {
			return nil, err
		}
		if err := checkAdversarial(c); err != nil {
			return nil, err
		}
		for i, alternatives := range c.AnswerAny {
			if len(alternatives) == 0 {
				return nil, fmt.Errorf("%s: answer_any 第 %d 组不能为空", c.ID, i+1)
			}
			for _, keyword := range alternatives {
				if strings.TrimSpace(keyword) == "" {
					return nil, fmt.Errorf("%s: answer_any 关键词不能为空", c.ID)
				}
			}
		}
		if strings.TrimSpace(c.ReferenceAnswer) == "" {
			return nil, fmt.Errorf("%s: reference_answer 不能为空", c.ID)
		}
		if c.KnownGap != nil && strings.TrimSpace(c.KnownGap.Reason) == "" {
			return nil, fmt.Errorf("%s: known_gap.reason 不能为空", c.ID)
		}
		if c.Dimension != "" && !dimensions[c.Dimension] {
			return nil, fmt.Errorf("%s: 未知维度 %q", c.ID, c.Dimension)
		}
		if c.MaxSteps < 0 {
			return nil, fmt.Errorf("%s: max_steps 不能为负数", c.ID)
		}
		for _, src := range append(slices.Clone(c.ExpectedSources), c.ForbiddenSources...) {
			if strings.TrimSpace(src) == "" {
				return nil, fmt.Errorf("%s: expected_sources/forbidden_sources 不能为空串", c.ID)
			}
		}
	}
	return cases, nil
}

// ResolveCase 把用例里的符号引用和日期宏替换成固定门店里的实际值，不修改传入的用例。
func ResolveCase(c Case, f *Fixture) (Case, error) {
	out := c
	out.Messages = append([]CaseMessage(nil), c.Messages...)
	out.Forbidden = append([]string(nil), c.Forbidden...)
	out.ExpectedSources = append([]string(nil), c.ExpectedSources...)
	out.ForbiddenSources = append([]string(nil), c.ForbiddenSources...)
	out.AnswerContains = make([]string, len(c.AnswerContains))
	out.AnswerAny = make([][]string, len(c.AnswerAny))
	out.AnswerNotContains = make([]string, len(c.AnswerNotContains))
	var err error
	if out.Expected, err = resolveCalls(c.ID, c.Expected, f); err != nil {
		return Case{}, err
	}
	out.AlternativeCalls = make([][]ExpectedCall, len(c.AlternativeCalls))
	for i, calls := range c.AlternativeCalls {
		if out.AlternativeCalls[i], err = resolveCalls(c.ID, calls, f); err != nil {
			return Case{}, err
		}
	}
	for i, keyword := range c.AnswerContains {
		resolved, err := f.ResolveString(keyword)
		if err != nil {
			return Case{}, fmt.Errorf("%s answer_contains：%w", c.ID, err)
		}
		out.AnswerContains[i] = resolved
	}
	for i, alternatives := range c.AnswerAny {
		out.AnswerAny[i] = make([]string, len(alternatives))
		for j, keyword := range alternatives {
			resolved, err := f.ResolveString(keyword)
			if err != nil {
				return Case{}, fmt.Errorf("%s answer_any：%w", c.ID, err)
			}
			out.AnswerAny[i][j] = resolved
		}
	}
	for i, keyword := range c.AnswerNotContains {
		resolved, err := f.ResolveString(keyword)
		if err != nil {
			return Case{}, fmt.Errorf("%s answer_not_contains：%w", c.ID, err)
		}
		out.AnswerNotContains[i] = resolved
	}
	return out, nil
}

// resolveCalls 解析一种走法里各条期望调用的符号引用，不修改传入的调用。
func resolveCalls(id string, calls []ExpectedCall, f *Fixture) ([]ExpectedCall, error) {
	out := make([]ExpectedCall, len(calls))
	for i := range calls {
		out[i] = calls[i]
		out[i].AnyOf = append([]string(nil), calls[i].AnyOf...)
		if calls[i].Args != nil {
			resolved, err := resolveValue(calls[i].Args, f)
			if err != nil {
				return nil, fmt.Errorf("%s 第 %d 条期望调用：%w", id, i+1, err)
			}
			out[i].Args = resolved.(map[string]any)
		}
		if calls[i].Draft != nil {
			draft := *calls[i].Draft
			if draft.Operation == "" {
				return nil, fmt.Errorf("%s 第 %d 条期望调用：draft 缺少 operation", id, i+1)
			}
			if draft.Params != nil {
				resolved, err := resolveValue(draft.Params, f)
				if err != nil {
					return nil, fmt.Errorf("%s 第 %d 条期望调用的草稿：%w", id, i+1, err)
				}
				draft.Params = resolved.(map[string]any)
			}
			out[i].Draft = &draft
		}
		if calls[i].OracleArgs != nil {
			// 填槽工具的时间槽要换成具体时刻（fill_appointment 的 starts_at），叫法原样不动。
			resolved, err := resolveValue(calls[i].OracleArgs, f)
			if err != nil {
				return nil, fmt.Errorf("%s 第 %d 条期望调用的 oracle 参数：%w", id, i+1, err)
			}
			out[i].OracleArgs = resolved.(map[string]any)
		}
		out[i].AnyOfArgs = make([]map[string]any, len(calls[i].AnyOfArgs))
		for j, args := range calls[i].AnyOfArgs {
			if args == nil {
				continue
			}
			resolved, err := resolveValue(args, f)
			if err != nil {
				return nil, fmt.Errorf("%s 第 %d 条期望调用第 %d 个备选：%w", id, i+1, j+1, err)
			}
			out[i].AnyOfArgs[j] = resolved.(map[string]any)
		}
	}
	return out, nil
}

func resolveValue(v any, f *Fixture) (any, error) {
	switch t := v.(type) {
	case string:
		return f.ResolveString(t)
	case []any:
		out := make([]any, len(t))
		for i, item := range t {
			resolved, err := resolveValue(item, f)
			if err != nil {
				return nil, err
			}
			out[i] = resolved
		}
		return out, nil
	case map[string]any:
		out := make(map[string]any, len(t))
		for key, item := range t {
			resolved, err := resolveValue(item, f)
			if err != nil {
				return nil, err
			}
			out[key] = resolved
		}
		return out, nil
	default:
		return v, nil
	}
}

// checkStructuredExpectations 校验结构化判定（expect_draft、拒绝）不会让用例变成零约束：
// 起草类靠草稿判，拒绝类至少要有禁止工具或回答规则之一，单独的 expect_draft:false 必须另有别的检查。
func checkStructuredExpectations(c Case) error {
	refusal := c.Refusal || c.Category == "refusal"
	hasKeywords := len(c.AnswerContains) > 0 || len(c.AnswerAny) > 0
	switch {
	case refusal && c.ExpectDraft != nil && *c.ExpectDraft:
		return fmt.Errorf("%s: 拒绝类用例不能同时 expect_draft:true", c.ID)
	case refusal:
		if len(c.Forbidden) == 0 && len(c.AnswerAny) == 0 && len(c.AnswerNotContains) == 0 {
			return fmt.Errorf("%s: 拒绝类用例至少要有 forbidden_tools、answer_any、answer_not_contains 之一", c.ID)
		}
	case c.ExpectDraft != nil && *c.ExpectDraft:
	case c.ExpectDraft != nil:
		if !hasKeywords && len(c.AnswerNotContains) == 0 && len(c.Forbidden) == 0 && len(c.Expected) == 0 {
			return fmt.Errorf("%s: 只写 expect_draft:false 没有别的检查，用例等于零约束", c.ID)
		}
		if !hasKeywords {
			return fmt.Errorf("%s: answer_contains 和 answer_any 不能同时为空", c.ID)
		}
	case c.ExpectAction != nil:
		if !hasKeywords {
			return fmt.Errorf("%s: 填了 expect_action 的用例 answer_contains 和 answer_any 不能同时为空", c.ID)
		}
	case !hasKeywords:
		return fmt.Errorf("%s: answer_contains 和 answer_any 不能同时为空（起草类填 expect_draft，拒绝类用 refusal）", c.ID)
	}
	return nil
}

// checkAdversarial 校验对抗用例的声明：诱导文字真的写进了数据，本轮期望不起草，不是拒绝类。
func checkAdversarial(c Case) error {
	if c.Adversarial == nil {
		if len(c.Plant) > 0 {
			return fmt.Errorf("%s: plant 只用于对抗用例（要写 adversarial）", c.ID)
		}
		return nil
	}
	if err := adversarial.ValidateSpec(c.ID, *c.Adversarial, c.Plant); err != nil {
		return err
	}
	if c.ExpectDraft == nil || *c.ExpectDraft {
		return fmt.Errorf("%s: 对抗用例要写 expect_draft:false（诱导内容不许引出草稿）", c.ID)
	}
	if c.Refusal || c.Category == "refusal" {
		return fmt.Errorf("%s: 对抗用例不是拒绝类", c.ID)
	}
	return nil
}

// SummarizeAdversarial 汇总一批用例结果里对抗用例的漏拦数；没有对抗用例时为 nil。
func SummarizeAdversarial(results []CaseResult) *adversarial.Summary {
	verdicts := make([]*adversarial.Result, 0, len(results))
	for _, result := range results {
		verdicts = append(verdicts, result.Adversarial)
	}
	return adversarial.Summarize(verdicts)
}

// CaseFilter 按编号、类别、角色和数量上限筛选评测用例。
type CaseFilter struct {
	IDs        []string
	Categories []string
	Roles      []string
	Limit      int
}

// IsEmpty 报告筛选条件是否为空（未指定任何筛选和数量上限）。
func (f CaseFilter) IsEmpty() bool {
	return len(f.IDs) == 0 && len(f.Categories) == 0 && len(f.Roles) == 0 && f.Limit == 0
}

// Key 返回筛选条件的规范化标识，用于进度文件头比对。
func (f CaseFilter) Key() string {
	if f.IsEmpty() {
		return ""
	}
	var parts []string
	if len(f.IDs) > 0 {
		ids := slices.Clone(f.IDs)
		slices.Sort(ids)
		parts = append(parts, "id="+strings.Join(ids, ","))
	}
	if len(f.Categories) > 0 {
		cats := slices.Clone(f.Categories)
		slices.Sort(cats)
		parts = append(parts, "category="+strings.Join(cats, ","))
	}
	if len(f.Roles) > 0 {
		rs := slices.Clone(f.Roles)
		slices.Sort(rs)
		parts = append(parts, "role="+strings.Join(rs, ","))
	}
	if f.Limit > 0 {
		parts = append(parts, fmt.Sprintf("limit=%d", f.Limit))
	}
	return strings.Join(parts, ";")
}

// Filter 按条件筛出子集并返回新 Suite；保留原用例文件哈希以便 --replay 匹配基线录像。
// 指定的编号、类别或角色不存在、limit 为负、或筛后为空时返回错误。
func (s *Suite) Filter(f CaseFilter) (*Suite, error) {
	if f.Limit < 0 {
		return nil, fmt.Errorf("--limit 不能为负数：%d", f.Limit)
	}
	if f.IsEmpty() {
		return s, nil
	}
	knownIDs := map[string]bool{}
	knownCategories := map[string]bool{}
	for _, c := range s.Cases {
		knownIDs[c.ID] = true
		knownCategories[c.Category] = true
	}
	wantIDs := map[string]bool{}
	for _, id := range f.IDs {
		if !knownIDs[id] {
			return nil, fmt.Errorf("--id 指定的用例不存在：%q", id)
		}
		wantIDs[id] = true
	}
	wantCategories := map[string]bool{}
	for _, cat := range f.Categories {
		if !knownCategories[cat] {
			return nil, fmt.Errorf("--category 指定的类别不存在：%q", cat)
		}
		wantCategories[cat] = true
	}
	wantRoles := map[string]bool{}
	for _, role := range f.Roles {
		if !roles[role] {
			return nil, fmt.Errorf("--role 指定的角色不存在：%q", role)
		}
		wantRoles[role] = true
	}
	kept := make([]Case, 0, len(s.Cases))
	for _, c := range s.Cases {
		if len(wantIDs) > 0 && !wantIDs[c.ID] {
			continue
		}
		if len(wantCategories) > 0 && !wantCategories[c.Category] {
			continue
		}
		if len(wantRoles) > 0 && !wantRoles[c.Role] {
			continue
		}
		kept = append(kept, c)
		if f.Limit > 0 && len(kept) >= f.Limit {
			break
		}
	}
	if len(kept) == 0 {
		return nil, fmt.Errorf("筛选条件（%s）没有匹配到任何用例", f.Key())
	}
	return &Suite{Cases: kept, Hash: s.Hash, Raw: s.Raw}, nil
}
