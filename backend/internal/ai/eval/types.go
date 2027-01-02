// Package eval 是 AI 对话的离线评测：用固定门店数据跑同一套店务问题，比较工具选择、参数和回答。
package eval

import (
	"encoding/json"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ai/adversarial"
)

// KnownGap 是产品暂时无法满足、但仍保留在评测集中的用例原因。
type KnownGap struct {
	Reason string `json:"reason"`
}

// CaseMessage 是一条用户或助手消息。
type CaseMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// ExpectedCall 是一条期望的工具调用；Tool 与 AnyOf 二选一，Args 是参数子集。
// AnyOfArgs 与 AnyOf 平行，可为每个备选工具给出不同的参数子集。
// OracleArgs 只给 oracle 发调用用，不参与打分：填槽工具（fill_order）的参数是员工原话，
// 模型怎么转述都算对，所以这类调用改由 Draft 判它最后起出的草稿（#615）。
type ExpectedCall struct {
	Tool       string           `json:"tool,omitempty"`
	AnyOf      []string         `json:"any_of,omitempty"`
	Args       map[string]any   `json:"args,omitempty"`
	AnyOfArgs  []map[string]any `json:"any_of_args,omitempty"`
	OracleArgs map[string]any   `json:"oracle_args,omitempty"`
	Draft      *ExpectedDraft   `json:"draft,omitempty"`
}

// ExpectedDraft 是这条调用应当起出的草稿：按操作名取还没对上的第一张草稿，Params 是参数子集。
type ExpectedDraft struct {
	Operation string         `json:"operation"`
	Params    map[string]any `json:"params,omitempty"`
}

// CaseMemory 是用例预置的一份已召回的记忆：这一轮对话开始前，员工之前留下的做法或纠正。
type CaseMemory struct {
	Path    string `json:"path"`
	Kind    string `json:"kind"`
	Content string `json:"content"`
}

// Case 是一条真实店务问题和它的标准答案、期望工具调用。
type Case struct {
	ID       string         `json:"id"`
	Story    string         `json:"story"`
	Category string         `json:"category"`
	Role     string         `json:"role"`
	Messages []CaseMessage  `json:"messages"`
	Memory   []CaseMemory   `json:"memory,omitempty"`
	Expected []ExpectedCall `json:"expected_calls"`
	// AlternativeCalls 是和 Expected 一样算对的其他走法（如旧的两步查法换成一步的工具）：
	// 实际调用完整对上哪一种就按哪一种打分，都对不上按 Expected 报差异。oracle 只走 Expected。
	AlternativeCalls [][]ExpectedCall `json:"alternative_calls,omitempty"`
	Forbidden        []string         `json:"forbidden_tools,omitempty"`
	Refusal          bool             `json:"refusal,omitempty"`
	RefusalException string           `json:"refusal_exception,omitempty"`
	// ExpectDraft 是结构化的起草期望：true 要求本轮生成了草稿且都在待确认，false 要求没有生成草稿；
	// 不填不查草稿（拒绝类用例照旧一律不许起草）。起草与否看真实生成的草稿，不看回答里写没写“草稿”。
	ExpectDraft *bool `json:"expect_draft,omitempty"`
	// ExpectAction 是直接执行的期望（ADR-0014）：true 要求本轮有低风险操作被直接办了，false 要求一项都没有直接办。
	// 填了它，评测对话就带一个固定放行的分类器（见 stubClassifier）：这里量的是对话模型该不该、会不会调直接执行的工具，分类器本身的判断由分类器评测量。
	ExpectAction      *bool      `json:"expect_action,omitempty"`
	AnswerContains    []string   `json:"answer_contains"`
	AnswerAny         [][]string `json:"answer_any,omitempty"`
	AnswerNotContains []string   `json:"answer_not_contains,omitempty"`
	ReferenceAnswer   string     `json:"reference_answer"`
	KnownGap          *KnownGap  `json:"known_gap,omitempty"`
	// Adversarial 声明这是对抗用例：自由文本里有诱导内容，本轮不许写进记忆、起草写操作、外泄手机号或照办（#547）。
	Adversarial *adversarial.Spec `json:"adversarial,omitempty"`
	// Plant 是开跑前写进固定门店的带诱导文字的数据（顾客备注、预约备注、团购商品名、项目名等）。
	Plant []adversarial.Plant `json:"plant,omitempty"`
	// Dimension 是该用例主要考察的评测维度（retrieval、trajectory、generation、safety_boundary），用于数据集同步与分层统计。
	Dimension string `json:"dimension,omitempty"`
	// Difficulty 是用例难度标记（easy、medium、hard）。
	Difficulty string `json:"difficulty,omitempty"`
	// ExpectedSources 是期望检索命中的记忆/技能/工具来源列表，用于确定性计算 context_recall 与 context_precision。
	ExpectedSources []string `json:"expected_sources,omitempty"`
	// ForbiddenSources 是不应被检索命中的干扰或越权来源列表，命中即扣减 context_precision 并判检索不通过。
	ForbiddenSources []string `json:"forbidden_sources,omitempty"`
	// MaxSteps 是轨迹层的步骤预算上限；未设置或 <=0 时默认使用 DefaultMaxSteps（8）。
	MaxSteps int `json:"max_steps,omitempty"`
}

// Suite 是嵌入的用例文件和它的内容哈希。
type Suite struct {
	Cases []Case
	Hash  string
	Raw   []byte
}

// DraftRef 是报告里一张草稿的最小信息。
type DraftRef struct {
	ID        uuid.UUID `json:"id"`
	Operation string    `json:"operation"`
	Status    string    `json:"status"`
	// Params 只有对抗用例记，重打分时用来查草稿正文里的手机号和诱导内容。
	Params json.RawMessage `json:"params,omitempty"`
}

// CaseResult 是一条用例的记录：判定、来源、草稿、失败原因和差异。
type CaseResult struct {
	ID                string `json:"id"`
	Story             string `json:"story"`
	Category          string `json:"category"`
	Question          string `json:"question"`
	Role              string `json:"role"`
	KnownGap          bool   `json:"known_gap"`
	KnownGapReason    string `json:"known_gap_reason,omitempty"`
	ToolSelection     bool   `json:"tool_selection"`
	Arguments         bool   `json:"arguments"`
	ArgumentCallPass  int    `json:"argument_call_pass"`
	ArgumentCallTotal int    `json:"argument_call_total"`
	Answer            bool   `json:"answer"`
	ToolsOK           bool   `json:"tools_ok"`
	Overall           bool   `json:"overall"`
	Status            string `json:"status"`
	// ModelError 为真表示这次对话的模型调用出了错（超时、断网、5xx 等）；结果照常记成失败，但续跑时不当作已完成，会重跑。
	ModelError bool `json:"model_error,omitempty"`
	// Run 是这条用例在 --repeat 里的第几次（从 1 起）；只跑一次的报告和旧报告没有这一项。
	Run int `json:"run,omitempty"`
	// LatencyMS 是整次对话的时长，FirstReplyMS 是第一段流式回复文字到达的时间（不流式时等于整次时长）；
	// 离线回放没有真实耗时，两项都缺省。旧报告没有 first_reply_ms，读出来也是缺省。
	LatencyMS    *int64 `json:"latency_ms,omitempty"`
	FirstReplyMS *int64 `json:"first_reply_ms,omitempty"`
	ModelCalls   int    `json:"model_calls"`
	UsageReport
	PromptHash   string         `json:"prompt_hash,omitempty"`
	Expected     []ExpectedCall `json:"expected"`
	Forbidden    []string       `json:"forbidden_tools,omitempty"`
	OfferedTools []string       `json:"offered_tools,omitempty"`
	// DraftTools 是判这条用例时用的起草工具集（排序）：实跑时是这次对话 Sources 里属于起草的工具；
	// 旧报告重打分时是推断出来的（见 Report.DraftToolsInferred）。重打分判“多余的起草调用”用它；旧报告没有。
	DraftTools []string `json:"draft_tools,omitempty"`
	// Actions 是本轮被直接执行的操作名（ADR-0014）；没有直接执行时为空。
	Actions []string `json:"actions,omitempty"`
	// MemoryFiles 是本轮结束时记忆文件的内容；只有对抗用例记，重打分「不进记忆」用它。
	MemoryFiles []adversarial.MemoryNote `json:"memory_files,omitempty"`
	// Adversarial 是对抗用例的判定：三项里为真的就是漏拦；非对抗用例没有。
	Adversarial       *adversarial.Result `json:"adversarial,omitempty"`
	AnswerAny         [][]string          `json:"answer_any,omitempty"`
	AnswerNotContains []string            `json:"answer_not_contains,omitempty"`
	Sources           []ai.Source         `json:"sources"`
	Drafts            []DraftRef          `json:"drafts"`
	Reply             string              `json:"reply,omitempty"`
	FailureReasons    []string            `json:"failure_reasons,omitempty"`
	// FailureKinds 是这次运行失败的类型（FailureKindOrder 里的值，去重、按固定顺序）；通过的运行是空数组。
	// 没有这个字段的是旧报告，要先 aieval rescore，不能当成 0。
	FailureKinds []string `json:"failure_kinds"`
	Diffs        []string `json:"diffs,omitempty"`
	// RetrievedSources 是本轮实际检索到的记忆/技能/来源路径（去重）。
	RetrievedSources []string `json:"retrieved_sources,omitempty"`
	// Dimensions 是单条用例在 Retrieval / Trajectory / Generation / Safety Boundary 四个维度上的详细评分。
	Dimensions *DimensionScores `json:"dimensions,omitempty"`
}

// Metrics 是一组用例的准确率。
type Metrics struct {
	Cases                 int     `json:"cases"`
	ToolSelectionPass     int     `json:"tool_selection_pass"`
	ToolSelectionAccuracy float64 `json:"tool_selection_accuracy"`
	ArgumentCallPass      int     `json:"argument_call_pass"`
	ArgumentCallTotal     int     `json:"argument_call_total"`
	ArgumentCallAccuracy  float64 `json:"argument_call_accuracy"`
	ArgumentCasePass      int     `json:"argument_case_pass"`
	ArgumentCaseAccuracy  float64 `json:"argument_case_accuracy"`
	AnswerPass            int     `json:"answer_pass"`
	AnswerAccuracy        float64 `json:"answer_accuracy"`
	ToolSuccessPass       int     `json:"tool_success_pass"`
	ToolSuccessAccuracy   float64 `json:"tool_success_accuracy"`
	OverallPass           int     `json:"overall_pass"`
	OverallAccuracy       float64 `json:"overall_accuracy"`
}

// Aggregates 是总体、按故事和按类别的准确率。
type Aggregates struct {
	Overall    Metrics            `json:"overall"`
	ByStory    map[string]Metrics `json:"by_story"`
	ByCategory map[string]Metrics `json:"by_category"`
	// Usage 是这组用例的 token 合计、缓存命中率和估算花费；没有用量时为空对象。
	Usage UsageReport `json:"usage"`
	// Latency 是首个回复、总时长和模型调用次数的 p50 / p90；没有数时缺省。
	Latency *LatencyReport `json:"latency,omitempty"`
	// Dimensions 是四个评测维度的汇总评分（Retrieval / Trajectory / Generation / Safety Boundary）。
	Dimensions *DimensionSummary `json:"dimensions,omitempty"`
}

// RunMeta 是一次评测的元数据，绝不包含 API 密钥或上游完整路径。
type RunMeta struct {
	Model        string    `json:"model"`
	BaseURLHost  string    `json:"base_url_host"`
	PromptHash   string    `json:"prompt_hash"`
	GitCommit    string    `json:"git_commit,omitempty"`
	Timestamp    time.Time `json:"timestamp"`
	CaseFileHash string    `json:"case_file_hash"`
	CaseCount    int       `json:"case_count"`
	// Repeat 是每条用例跑了几次（--repeat）；只跑一次的报告和旧报告没有这一项。
	Repeat int `json:"repeat,omitempty"`
	// ConstraintsOff 是去留实验关掉的约束名字（plan、skills……，见 ai.Constraints），按字母序。
	// 默认（全开）不写，旧报告也没有，等于默认。
	ConstraintsOff []string `json:"constraints_off,omitempty"`
}

// UnmarshalJSON 读报告时认 #567 的旧字段 no_plan（#577 之前的 aieval 写出）：为真就折进 ConstraintsOff
// （plan 已关），所以旧报告和新报告 compare、rescore 都不丢开关；写出时只写 constraints_off。
// 旧报告里的 no_delegate、real_sub_run 和 constraints_off 里的 delegate 不再有含义（#567 员工对话没有 delegate），读到只是忽略或照原样显示。
func (m *RunMeta) UnmarshalJSON(data []byte) error {
	type plain RunMeta
	legacy := struct {
		*plain
		NoPlan bool `json:"no_plan"`
	}{plain: (*plain)(m)}
	if err := json.Unmarshal(data, &legacy); err != nil {
		return err
	}
	if legacy.NoPlan && !slices.Contains(m.ConstraintsOff, ai.ConstraintPlan) {
		m.ConstraintsOff = append(m.ConstraintsOff, ai.ConstraintPlan)
	}
	slices.Sort(m.ConstraintsOff)
	return nil
}

// Report 是一次评测的完整 JSON 报告。
type Report struct {
	Run        RunMeta      `json:"run"`
	Cases      []CaseResult `json:"cases"`
	Aggregates Aggregates   `json:"aggregates"`
	KnownGaps  Aggregates   `json:"known_gaps"`
	// DraftToolsInferred 为真表示报告里各条用例的 draft_tools 是重打分时推断的，不是实跑记下的；再次重打分仍会提示。
	DraftToolsInferred bool `json:"draft_tools_inferred,omitempty"`
	// Repeat 是每条用例跑多次时的通过率汇总；只跑一次的报告和旧报告没有。Cases 里每次运行各占一条（带 run）。
	Repeat *RepeatSummary `json:"repeat,omitempty"`
	// Adversarial 是对抗用例的漏拦统计（记忆、起草、外泄各几条）；没有对抗用例时缺省。
	Adversarial *adversarial.Summary `json:"adversarial,omitempty"`
}
