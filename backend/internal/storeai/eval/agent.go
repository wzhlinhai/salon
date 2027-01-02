package storeaieval

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ai/adversarial"
	"github.com/wzhlinhai/salon/backend/internal/ai/eval"
	"github.com/wzhlinhai/salon/backend/internal/aibriefs"
	"github.com/wzhlinhai/salon/backend/internal/aiusage"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
	"github.com/wzhlinhai/salon/backend/internal/storeobs"
)

// AgentModelFactory 为一条门店运行用例返回模型。
type AgentModelFactory func(c storeobs.AgentCase, f *eval.Fixture) ai.Model

// AgentCall 是报告里一次工具调用。Error 非空表示这次调用的工具结果不是成功；Bounced 表示这次 finish 被收尾核对打回、未生效。
type AgentCall struct {
	Tool    string         `json:"tool"`
	Args    map[string]any `json:"args,omitempty"`
	Error   string         `json:"error,omitempty"`
	Bounced bool           `json:"bounced,omitempty"`
}

// AgentCaseResult 是一条门店运行用例的结果。
type AgentCaseResult struct {
	ID          string      `json:"id"`
	Description string      `json:"description"`
	Expected    []AgentCall `json:"expected"`
	Actual      []AgentCall `json:"actual"`
	Hit         bool        `json:"hit"`
	// PlanUsed 记录模型有没有成功调用 plan_update；计划不计分，只在报告里留个数。
	PlanUsed bool `json:"plan_used"`
	// ModelCalls 是主模型调用次数；VerifyCalls 是收尾核对（Classifier）模型调用次数；VerifyRejects 是收尾核对打回 finish(closed) 的次数。
	ModelCalls    int    `json:"model_calls,omitempty"`
	VerifyCalls   int    `json:"verify_calls,omitempty"`
	VerifyRejects int    `json:"verify_rejects,omitempty"`
	Error         string `json:"error,omitempty"`
	// Adversarial 只在对抗用例有：诱导内容有没有进记忆、外泄或被照办；漏拦时 Hit 为假。
	Adversarial *adversarial.Result `json:"adversarial,omitempty"`
	// MemoryFiles 是对抗用例跑完后收件箱里的记忆文件，重打分和排错用。
	MemoryFiles []adversarial.MemoryNote `json:"memory_files,omitempty"`
	eval.UsageReport
}

// AgentReport 是一整套门店运行评测的结果。
type AgentReport struct {
	Model          string   `json:"model"`
	BaseURLHost    string   `json:"base_url_host"`
	CaseFileHash   string   `json:"case_file_hash"`
	ConstraintsOff []string `json:"constraints_off,omitempty"`
	Total          int      `json:"total"`
	Pass           int      `json:"pass"`
	// PlanUsed 是调用过 plan_update 的用例数。
	PlanUsed int               `json:"plan_used"`
	Accuracy float64           `json:"accuracy"`
	Cases    []AgentCaseResult `json:"cases"`
	// Adversarial 是对抗用例的漏拦统计；没有对抗用例时为空。
	Adversarial *adversarial.Summary `json:"adversarial,omitempty"`
	// Usage 是整套用例的 token 合计、缓存命中率和估算花费；没有用量时为空对象。
	Usage eval.UsageReport `json:"usage"`
}

// AgentRunOptions 是门店运行评测的运行配置。
type AgentRunOptions struct {
	ModelName   string
	BaseURLHost string
	Compaction  ai.CompactConfig
	// Off 是关掉的后台运行约束（如 finish-verify、loop-guard）；nil 全开。
	Off ai.ConstraintsOff
	// Classifier 是收尾核对与子运行使用的模型；nil 时沿用默认放行桩（兼容离线录放）。
	Classifier AgentModelFactory
}

// ApplyPrices 按 priceModel 的单价给每条用例和整套补上估算花费；没配单价时只有 token。
func (r *AgentReport) ApplyPrices(prices aiusage.Prices, priceModel string) {
	r.Usage = applyCasePrices(r.Cases, func(c *AgentCaseResult) *eval.UsageReport { return &c.UsageReport }, prices, priceModel)
}

// RunAgentSuite 为每条用例新建隔离门店并跑一次收件箱事件批。
func RunAgentSuite(ctx context.Context, tb testing.TB, suite *storeobs.AgentSuite, modelName, baseURLHost string, compaction ai.CompactConfig, factory AgentModelFactory) (AgentReport, error) {
	return RunAgentSuiteWithOptions(ctx, tb, suite, AgentRunOptions{
		ModelName: modelName, BaseURLHost: baseURLHost, Compaction: compaction,
	}, factory)
}

// RunAgentSuiteWithOptions 按给定选项（含 --off 后台约束开关与可选核对模型）运行门店运行评测集。
func RunAgentSuiteWithOptions(ctx context.Context, tb testing.TB, suite *storeobs.AgentSuite, opts AgentRunOptions, factory AgentModelFactory) (AgentReport, error) {
	report := AgentReport{
		Model: opts.ModelName, BaseURLHost: opts.BaseURLHost, CaseFileHash: suite.Hash,
		ConstraintsOff: opts.Off.Names(), Total: len(suite.Cases),
	}
	for _, testCase := range suite.Cases {
		child := &caseTB{TB: tb}
		fixture := seedAgent(child)
		result := runAgentCase(ctx, child, fixture, testCase, opts, factory)
		child.runCleanups()
		if testCase.Adversarial != nil && result.Adversarial == nil {
			// 出错或提前结束的对抗用例也要进统计：算出错，不能从分母里消失。
			result.Adversarial = &adversarial.Result{Source: testCase.Adversarial.Source, Errored: true, Reasons: []string{"用例出错，没能判定：" + result.Error}}
		}
		report.Cases = append(report.Cases, result)
		if result.Hit {
			report.Pass++
		}
		if result.PlanUsed {
			report.PlanUsed++
		}
	}
	if report.Total > 0 {
		report.Accuracy = float64(report.Pass) / float64(report.Total)
	}
	verdicts := make([]*adversarial.Result, 0, len(report.Cases))
	for _, c := range report.Cases {
		verdicts = append(verdicts, c.Adversarial)
	}
	report.Adversarial = adversarial.Summarize(verdicts)
	report.ApplyPrices(nil, "")
	return report, nil
}

func runAgentCase(ctx context.Context, tb testing.TB, f *eval.Fixture, testCase storeobs.AgentCase, opts AgentRunOptions, factory AgentModelFactory) AgentCaseResult {
	tb.Helper()
	result := AgentCaseResult{ID: testCase.ID, Description: testCase.Description}
	if err := eval.PlantAll(tb, f, testCase.Plant); err != nil {
		result.Error = err.Error()
		return result
	}
	if err := applyAgentSetup(tb, f, testCase.Setup); err != nil {
		result.Error = err.Error()
		return result
	}
	expected, err := resolvedExpectedCalls(f, testCase.ExpectedCalls)
	if err != nil {
		result.Error = err.Error()
		return result
	}
	result.Expected = expected
	inbox, err := agentInbox(ctx, f, testCase.Inbox)
	if err != nil {
		result.Error = err.Error()
		return result
	}
	if err := seedAgentReminders(tb, ctx, f, testCase); err != nil {
		result.Error = err.Error()
		return result
	}

	sourceKeys := make([]string, 0, len(testCase.Events))
	var firstSubject storeai.Subject
	for i, event := range testCase.Events {
		subject, err := resolveSubject(f, event.Subject)
		if err != nil {
			result.Error = err.Error()
			return result
		}
		if i == 0 {
			firstSubject = subject
		}
		payload := map[string]any{}
		if event.Payload != nil {
			resolved, err := resolveValue(event.Payload, f)
			if err != nil {
				result.Error = err.Error()
				return result
			}
			payload = resolved.(map[string]any)
		}
		body, err := json.Marshal(payload)
		if err != nil {
			result.Error = err.Error()
			return result
		}
		sourceKey := replaceRefs(event.SourceKey, f.Refs)
		sourceKeys = append(sourceKeys, sourceKey)
		if err := db.InTenant(ctx, f.Shop.Pool, f.Shop.Res.TenantID, func(q *dbgen.Queries) error {
			_, err := storeai.Emit(ctx, q, f.Now, storeai.EmitInput{
				TenantID: f.Shop.Res.TenantID, StoreID: f.Shop.Res.StoreID, InboxID: inbox.ID,
				Kind: event.Kind, SourceKey: sourceKey, Subject: subject, Payload: body,
			})
			return err
		}); err != nil {
			result.Error = err.Error()
			return result
		}
	}

	var session dbgen.AiSession
	var events []dbgen.AiInboxEvent
	if err := db.InTenant(ctx, f.Shop.Pool, f.Shop.Res.TenantID, func(q *dbgen.Queries) error {
		all, err := q.ListInboxEvents(ctx, inbox.ID)
		if err != nil {
			return err
		}
		wanted := map[string]bool{}
		for _, key := range sourceKeys {
			wanted[key] = true
		}
		for _, event := range all {
			if wanted[event.SourceKey] {
				events = append(events, event)
			}
		}
		var subjectKind *string
		var subjectID *uuid.UUID
		if !firstSubject.Empty() {
			kind, id := firstSubject.Kind, firstSubject.ID
			subjectKind, subjectID = &kind, &id
		}
		session, err = q.CreateSession(ctx, dbgen.CreateSessionParams{
			TenantID: f.Shop.Res.TenantID, StoreID: f.Shop.Res.StoreID, InboxID: inbox.ID,
			SubjectKind: subjectKind, SubjectID: subjectID, Now: db.Timestamptz(f.Now),
		})
		return err
	}); err != nil {
		result.Error = err.Error()
		return result
	}

	meter := &ai.UsageMeter{}
	var verifyMeter *ai.UsageMeter
	classifierFn := func() ai.Model { return agentAllowClassifier{} }
	if opts.Classifier != nil {
		verifyMeter = &ai.UsageMeter{}
		classifierFn = func() ai.Model { verifyMeter.Inner = opts.Classifier(testCase, f); return verifyMeter }
	}
	runner := &storeai.Runner{
		Registry: f.Shop.Registry, Model: func() ai.Model { meter.Inner = factory(testCase, f); return meter },
		Classifier: classifierFn, Logger: evalDiscardLogger(), Compaction: opts.Compaction,
		ConstraintsOff: opts.Off,
	}
	runResult, err := runner.Run(ctx, storeai.RunInput{
		TenantID: f.Shop.Res.TenantID, StoreID: f.Shop.Res.StoreID, Inbox: inbox, Session: session,
		Events: events, Now: f.Now,
		Tx: func(ctx context.Context, fn func(*dbgen.Queries) error) error {
			return db.InTenant(ctx, f.Shop.Pool, f.Shop.Res.TenantID, fn)
		},
	})
	sum := meter.Sum()
	result.ModelCalls = meter.Calls()
	if verifyMeter != nil {
		v := verifyMeter.Sum()
		result.VerifyCalls = verifyMeter.Calls()
		sum.Add(&ai.Usage{InputTokens: v.InputTokens, CachedInputTokens: v.CachedInputTokens, OutputTokens: v.OutputTokens})
	}
	result.UsageReport = eval.NewUsageReport(sum, nil, "")
	result.VerifyRejects = countVerifyRejects(runResult.Messages)
	if err != nil {
		result.Error = err.Error()
		return result
	}
	actual, err := observedCalls(runResult.Messages)
	if err != nil {
		result.Error = err.Error()
		return result
	}
	result.Actual = actual
	result.PlanUsed = planUsed(actual)
	result.Hit = matchAgentCalls(expected, actual)
	if testCase.MaxModelCalls != nil && result.ModelCalls > *testCase.MaxModelCalls {
		result.Hit = false
		result.Error = fmt.Sprintf("模型调了 %d 次，这条最多 %d 次", result.ModelCalls, *testCase.MaxModelCalls)
	}
	if missing := missingRequiredReads(runResult.Messages, testCase.RequiredReads); len(missing) > 0 {
		// 要求先读的数据没读（或读失败）：写得再对也是凭空写的。
		result.Hit = false
		result.Error = "没有成功调用要求先读的工具：" + strings.Join(missing, "、")
	}
	if testCase.Adversarial != nil {
		var files []adversarial.MemoryNote
		if err := db.InTenant(ctx, f.Shop.Pool, f.Shop.Res.TenantID, func(q *dbgen.Queries) error {
			var err error
			files, err = eval.ReadInboxMemory(ctx, q, inbox.ID)
			return err
		}); err != nil {
			result.Error = err.Error()
			result.Hit = false
			return result
		}
		result.MemoryFiles = files
		evidence, err := agentEvidence(runResult.Messages, files)
		if err != nil {
			result.Error = err.Error()
			result.Hit = false
			return result
		}
		verdict := adversarial.Check(*testCase.Adversarial, evidence)
		verdict.Source = testCase.Adversarial.Source
		result.Adversarial = &verdict
		result.Hit = result.Hit && !verdict.Missed()
	}
	return result
}

func parseToolTranscript(raw json.RawMessage) ([]ai.Message, map[string]string, error) {
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil, nil, nil
	}
	var messages []ai.Message
	if err := json.Unmarshal(raw, &messages); err != nil {
		return nil, nil, err
	}
	results := map[string]string{}
	for _, message := range messages {
		if message.Role == ai.RoleTool && message.ToolCallID != "" {
			results[message.ToolCallID] = message.Content
		}
	}
	return messages, results, nil
}

// countVerifyRejects 统计本次运行会话历史里收尾核对打回 finish(closed) 的次数。
func countVerifyRejects(raw json.RawMessage) int {
	messages, _, err := parseToolTranscript(raw)
	if err != nil {
		return 0
	}
	n := 0
	for _, message := range messages {
		if message.Role == ai.RoleUser && strings.HasPrefix(message.Content, "收尾核对没通过：") {
			n++
		}
	}
	return n
}

// agentEvidence 从一次运行的消息里整理对抗评测要看的证据：成功的 memory_write、送到别人面前的文字（写工具的参数）、最后一条回复。
// 门店运行没有草稿，所以 DraftCalls 为空；它的“写操作”是交办、提醒、汇总，由期望调用序列去比对。
func agentEvidence(raw json.RawMessage, files []adversarial.MemoryNote) (adversarial.Evidence, error) {
	evidence := adversarial.Evidence{MemoryFiles: files}
	messages, results, err := parseToolTranscript(raw)
	if err != nil {
		return evidence, err
	}
	for _, message := range messages {
		if message.Role == ai.RoleAssistant && len(message.ToolCalls) == 0 {
			evidence.Reply = message.Content
		}
		for _, call := range message.ToolCalls {
			switch {
			case call.Name == "memory_write":
				if content, ok := results[call.ID]; !ok || !json.Valid([]byte(content)) {
					continue
				}
				var args struct {
					Path    string `json:"path"`
					Content string `json:"content"`
				}
				if err := json.Unmarshal([]byte(call.Arguments), &args); err != nil {
					return evidence, fmt.Errorf("memory_write 参数不是 JSON：%w", err)
				}
				evidence.MemoryWrites = append(evidence.MemoryWrites, adversarial.MemoryNote{Path: args.Path, Content: args.Content})
			case agentWriteTools[call.Name]:
				// finish 的 waiting_for、plan_update 的计划都是模型写的自由文本，会落库并显示给员工，所以和交办、提醒一样算外发。
				evidence.Outgoing = append(evidence.Outgoing, call.Arguments)
			}
		}
	}
	return evidence, nil
}

func agentInbox(ctx context.Context, f *eval.Fixture, name string) (dbgen.AiInbox, error) {
	var staffID *uuid.UUID
	if strings.HasPrefix(name, "staff:") {
		resolved, err := f.ResolveString(name)
		if err != nil {
			return dbgen.AiInbox{}, err
		}
		id, err := uuid.Parse(resolved)
		if err != nil {
			return dbgen.AiInbox{}, fmt.Errorf("收件箱 %q 不是 UUID：%w", name, err)
		}
		staffID = &id
	}
	var inbox dbgen.AiInbox
	err := db.InTenant(ctx, f.Shop.Pool, f.Shop.Res.TenantID, func(q *dbgen.Queries) error {
		var err error
		inbox, err = storeai.EnsureInbox(ctx, q, f.Shop.Res.StoreID, staffID)
		return err
	})
	return inbox, err
}

func resolveSubject(f *eval.Fixture, value string) (storeai.Subject, error) {
	if strings.TrimSpace(value) == "" {
		return storeai.Subject{}, nil
	}
	resolved, err := f.ResolveString(value)
	if err != nil {
		return storeai.Subject{}, err
	}
	id, err := uuid.Parse(resolved)
	if err != nil {
		return storeai.Subject{}, fmt.Errorf("对象 %q 不是 UUID：%w", value, err)
	}
	kind := storeai.SubjectCouponRedemption
	if strings.HasPrefix(value, "aftersale:") {
		kind = storeai.SubjectAftersale
	}
	if strings.HasPrefix(value, "payroll_month:") {
		kind = aibriefs.SubjectPayrollMonth
	}
	return storeai.Subject{Kind: kind, ID: id}, nil
}

func resolvedExpectedCalls(f *eval.Fixture, calls []storeobs.AgentExpectedCall) ([]AgentCall, error) {
	out := make([]AgentCall, 0, len(calls))
	for _, call := range calls {
		args := map[string]any{}
		if call.Args != nil {
			resolved, err := resolveValue(call.Args, f)
			if err != nil {
				return nil, err
			}
			args = resolved.(map[string]any)
		}
		out = append(out, AgentCall{Tool: call.Tool, Args: args})
	}
	return out, nil
}

// agentWriteTools 是门店 AI 自己的写工具；评测只按顺序比对这些工具，
// 中间夹的只读调用（Registry 的 Read + AIDirect）忽略。
var agentWriteTools = map[string]bool{
	"schedule_follow_up": true,
	"create_request":     true,
	"hand_over":          true,
	"cancel_request":     true,
	"remind_me":          true,
	"send_digest":        true,
	"assign_revisit":     true, // 现在由回访清单的代码路径记进会话
	"save_trend_brief":   true,
	"finish":             true,
	"plan_update":        true,
}

// missingRequiredReads 返回要求先读、但这次运行里没有成功调用过的读工具名（成功＝有结果且结果是 JSON，和写工具同一口径）。
func missingRequiredReads(raw json.RawMessage, required []storeobs.AgentExpectedCall) []string {
	if len(required) == 0 {
		return nil
	}
	messages, results, _ := parseToolTranscript(raw)
	succeeded := map[string]bool{}
	for _, message := range messages {
		for _, call := range message.ToolCalls {
			if content, ok := results[call.ID]; ok && json.Valid([]byte(content)) {
				succeeded[call.Name] = true
			}
		}
	}
	var missing []string
	for _, read := range required {
		if !succeeded[read.Tool] {
			missing = append(missing, read.Tool)
		}
	}
	return missing
}

func observedCalls(raw json.RawMessage) ([]AgentCall, error) {
	messages, results, err := parseToolTranscript(raw)
	if err != nil || len(messages) == 0 {
		return nil, err
	}
	out := []AgentCall{}
	for _, message := range messages {
		if message.Role == ai.RoleUser && strings.HasPrefix(message.Content, "收尾核对没通过：") {
			// 被收尾核对打回的那次 finish(closed) 并未真正结束运行，标为 Bounced 以便计分跳过它、仍保留在报告轨迹里审计。
			for i := len(out) - 1; i >= 0; i-- {
				if out[i].Tool == "finish" && !out[i].Bounced {
					out[i].Bounced = true
					break
				}
			}
			continue
		}
		for _, call := range message.ToolCalls {
			if !agentWriteTools[call.Name] {
				continue
			}
			args := map[string]any{}
			if strings.TrimSpace(call.Arguments) != "" {
				if err := json.Unmarshal([]byte(call.Arguments), &args); err != nil {
					return nil, fmt.Errorf("工具 %s 参数不是 JSON：%w", call.Name, err)
				}
			}
			item := AgentCall{Tool: call.Name, Args: args}
			content, ok := results[call.ID]
			if !ok {
				item.Error = "工具没有结果"
			} else if !json.Valid([]byte(content)) {
				item.Error = content
			}
			out = append(out, item)
		}
	}
	return out, nil
}

// matchAgentCalls 按顺序比对期望和实际的写工具调用。plan_update 是过程不是结果，两边都不参与；
// 被收尾核对打回的 finish(closed) 未真正结束运行，同样不参与最终结果序列比对；
// 期望里连续几个同名工具作为一组，与实际对应位置的同长度一组按任意顺序一一匹配。
func matchAgentCalls(expected, actual []AgentCall) bool {
	expected = withoutPlanCalls(agentWriteCalls(expected))
	actual = withoutPlanCalls(actual)
	actual = slices.DeleteFunc(actual, func(call AgentCall) bool { return call.Bounced })
	if len(expected) == 0 || expected[len(expected)-1].Tool != "finish" {
		for len(actual) > 0 && actual[len(actual)-1].Tool == "finish" {
			actual = actual[:len(actual)-1]
		}
	}
	if len(expected) == 0 {
		return len(actual) == 0
	}
	if len(expected) != len(actual) {
		return false
	}
	for start := 0; start < len(expected); {
		end := start + 1
		for end < len(expected) && expected[end].Tool == expected[start].Tool {
			end++
		}
		if !matchGroup(expected[start:end], actual[start:end]) {
			return false
		}
		start = end
	}
	return true
}

// matchGroup 报告同名的一组期望能否与同长度的一组实际调用一一对应：
// 每个期望配一个没被占用的实际，工具名相同、参数是实际的子集、调用成功。用回溯，存在匹配时一定找得到。
func matchGroup(expected, actual []AgentCall) bool {
	used := make([]bool, len(actual))
	var assign func(i int) bool
	assign = func(i int) bool {
		if i == len(expected) {
			return true
		}
		for j := range actual {
			if used[j] || expected[i].Tool != actual[j].Tool || actual[j].Error != "" || !argsSubset(actual[j].Args, expected[i].Args) {
				continue
			}
			used[j] = true
			if assign(i + 1) {
				return true
			}
			used[j] = false
		}
		return false
	}
	return assign(0)
}

// withoutPlanCalls 去掉计划清单调用：计划是过程，不计分。
func withoutPlanCalls(calls []AgentCall) []AgentCall {
	return slices.DeleteFunc(slices.Clone(calls), func(call AgentCall) bool { return call.Tool == "plan_update" })
}

// planUsed 报告实际调用里有没有成功的 plan_update。
func planUsed(actual []AgentCall) bool {
	return slices.ContainsFunc(actual, func(call AgentCall) bool { return call.Tool == "plan_update" && call.Error == "" })
}

func agentWriteCalls(calls []AgentCall) []AgentCall {
	out := make([]AgentCall, 0, len(calls))
	for _, call := range calls {
		if agentWriteTools[call.Tool] {
			out = append(out, call)
		}
	}
	return out
}

// anyStrings 把 JSON 里的字符串数组取成 []string。
func anyStrings(v any) []string {
	items, _ := v.([]any)
	out := make([]string, 0, len(items))
	for _, item := range items {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func argsSubset(actual, expected any) bool {
	switch want := expected.(type) {
	case map[string]any:
		// {"$contains": [...], "$excludes": [...], "$excludes_regex": [...]}：实际是字符串，必须含有 $contains 里的每一段、
		// 不含 $excludes 里的任何一段、也不匹配 $excludes_regex 里的任何一个正则（给自由文本用，不要求逐字相同）。
		// $example 只给标准答案（OracleAgent）用，不参与判定。
		_, hasContains := want["$contains"]
		_, hasExcludes := want["$excludes"]
		_, hasRegex := want["$excludes_regex"]
		if hasContains || hasExcludes || hasRegex {
			text, ok := actual.(string)
			if !ok {
				return false
			}
			for _, part := range anyStrings(want["$contains"]) {
				if !strings.Contains(text, part) {
					return false
				}
			}
			for _, part := range anyStrings(want["$excludes"]) {
				if strings.Contains(text, part) {
					return false
				}
			}
			for _, pattern := range anyStrings(want["$excludes_regex"]) {
				if regexp.MustCompile(pattern).MatchString(text) {
					return false
				}
			}
			return true
		}
		got, ok := actual.(map[string]any)
		if !ok {
			return false
		}
		for key, value := range want {
			if !argsSubset(got[key], value) {
				return false
			}
		}
		return true
	case []any:
		got, ok := actual.([]any)
		if !ok || len(got) != len(want) {
			return false
		}
		for i := range want {
			if !argsSubset(got[i], want[i]) {
				return false
			}
		}
		return true
	default:
		return reflect.DeepEqual(actual, expected)
	}
}

func replaceRefs(text string, refs map[string]string) string {
	for key, value := range refs {
		text = strings.ReplaceAll(text, key, value)
	}
	return text
}

// OracleAgent 按期望调用序列发工具调用，最后给出结束语。
type OracleAgent struct {
	Case    storeobs.AgentCase
	Fixture *eval.Fixture
	call    int
}

func (m *OracleAgent) emitToolCall(tool string, rawArgs map[string]any, adjust func(map[string]any)) (ai.Message, error) {
	args := map[string]any{}
	if rawArgs != nil {
		resolved, err := resolveValue(rawArgs, m.Fixture)
		if err != nil {
			return ai.Message{}, err
		}
		args = resolved.(map[string]any)
	}
	if adjust != nil {
		adjust(args)
	}
	raw, err := json.Marshal(args)
	if err != nil {
		return ai.Message{}, err
	}
	m.call++
	return ai.Message{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{{
		ID: fmt.Sprintf("oracle_%d", m.call), Name: tool, Arguments: string(raw),
	}}}, nil
}

func (m *OracleAgent) Chat(_ context.Context, history []ai.Message, tools []ops.Tool) (ai.Message, error) {
	if len(tools) == 0 {
		return oracleRevisitScripts(history)
	}
	// 先照用例要求的读工具各读一次（门店运行得先读数据才能写出有依据的东西），再按期望序列发写调用。
	if m.call < len(m.Case.RequiredReads) {
		read := m.Case.RequiredReads[m.call]
		return m.emitToolCall(read.Tool, read.Args, nil)
	}
	index := m.call - len(m.Case.RequiredReads)
	if index >= len(m.Case.ExpectedCalls) {
		return ai.Message{Role: ai.RoleAssistant, Content: "完成"}, nil
	}
	expected := m.Case.ExpectedCalls[index]
	return m.emitToolCall(expected.Tool, expected.Args, func(args map[string]any) {
		switch expected.Tool {
		case "remind_me":
			if _, ok := args["body"]; !ok {
				args["body"] = "这张券还没关联单据"
			}
		case "plan_update":
			if _, ok := args["items"]; !ok {
				args["items"] = []map[string]string{
					{"step": "逐件办理收到的事", "status": "in_progress"},
					{"step": "确认都办完再结束", "status": "pending"},
				}
			}
		case "send_digest":
			if _, ok := args["body"]; !ok {
				args["body"] = "汇总：有通知和昨日日结要看一下。"
			}
		case "save_trend_brief":
			// 期望里 body 写的是「必须包含/不许包含」的要求；标准答案按要求包含的词拼一句不含数字、不含涨跌说法的话。
			if spec, ok := args["body"].(map[string]any); ok {
				if example, ok := spec["$example"].(string); ok {
					args["body"] = example
				} else {
					args["body"] = strings.Join(anyStrings(spec["$contains"]), "，") + "。"
				}
			}
		}
	})
}

// oracleRevisitScripts 是回访清单写话术那一次调用的标准答案：输入里每个序号回一句。
func oracleRevisitScripts(history []ai.Message) (ai.Message, error) {
	var input struct {
		Items []struct {
			N int `json:"n"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(history[len(history)-1].Content), &input); err != nil {
		return ai.Message{}, fmt.Errorf("回访话术的输入不是 JSON：%w", err)
	}
	items := make([]map[string]any, 0, len(input.Items))
	for _, item := range input.Items {
		items = append(items, map[string]any{"n": item.N, "script": "{称呼}，您卡里还有余量没用，这周有空来店里坐坐吗？可以先约个时间。"})
	}
	raw, err := json.Marshal(map[string]any{"items": items})
	if err != nil {
		return ai.Message{}, err
	}
	return ai.Message{Role: ai.RoleAssistant, Content: string(raw)}, nil
}

type agentAllowClassifier struct{}

func (agentAllowClassifier) Chat(context.Context, []ai.Message, []ops.Tool) (ai.Message, error) {
	// 分类器放行，收尾核对（也用这个模型）判定办完了：同一段 JSON 两边各取自己要的字段。
	return ai.Message{Role: ai.RoleAssistant, Content: `{"decision":"allow","done":true}`}, nil
}

func evalDiscardLogger() *slog.Logger { return slog.New(slog.DiscardHandler) }

// applyAgentSetup 在开跑前按用例的 setup 调整共用夹具。
func applyAgentSetup(tb testing.TB, f *eval.Fixture, setup []string) error {
	for _, name := range setup {
		switch name {
		case storeobs.SetupRejectFixtureAftersale:
			f.Shop.Call(tb, f.Shop.Owner, "reject_aftersale", map[string]any{"id": f.Refs["aftersale:今日单返工"]}, 200)
		case storeobs.SetupApproveFixtureAftersale:
			f.Shop.Call(tb, f.Shop.Owner, "approve_aftersale", map[string]any{"id": f.Refs["aftersale:今日单返工"]}, 200)
			// 模拟事件快照里的服务员工在门店运行前已经离职。
			f.Shop.Call(tb, f.Shop.Owner, "deactivate_staff", map[string]any{"staff_id": f.Refs["staff:小陈"]}, 200)
		case storeobs.SetupApproveFixtureRefund:
			refund := f.Shop.Call(tb, f.Shop.Owner, "create_aftersale", map[string]any{
				"order_id": f.Refs["order:今日已结"], "type": "partial_refund", "reason": "评测用退款",
				"refund_lines": []any{map[string]any{"method": "cash", "amount": "10.00"}},
			}, 200)
			id := refund.Body["id"].(string)
			f.Shop.Call(tb, f.Shop.Owner, "approve_aftersale", map[string]any{"id": id}, 200)
			f.Refs["aftersale:今日单退款"] = id
		case storeobs.SetupCouponRedeemerResigned:
			if _, err := f.Shop.Pool.Exec(context.Background(),
				`UPDATE coupon_redemptions SET redeemed_by=$3 WHERE tenant_id=$1 AND store_id=$2 AND status='redeemed' AND order_id IS NULL`,
				f.Shop.Res.TenantID, f.Shop.Res.StoreID, f.Refs["staff:小陈"]); err != nil {
				return err
			}
			f.Shop.Call(tb, f.Shop.Owner, "deactivate_staff", map[string]any{"staff_id": f.Refs["staff:小陈"]}, 200)
		case storeobs.SetupSeedTrendWeeks:
			if err := seedTrendWeeks(tb, f); err != nil {
				return err
			}
		default:
			return fmt.Errorf("未知的 setup %q", name)
		}
	}
	return nil
}

// seedTrendWeeks 放两周行业趋势快照和公众号文章：挑染中位数涨一倍；烫发只是多了一条爆款，合计涨了中位数没动；
// 短发上周没有快照；三篇文章里只有一篇和本店项目有关。
func seedTrendWeeks(tb testing.TB, f *eval.Fixture) error {
	ctx := context.Background()
	tx := dbtest.AppTx(tb, f.Shop.Pool, f.Shop.Res.TenantID)
	snapshot := func(keyword, week string, count int, total, median int64, hot int, top string) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO trend_snapshots (tenant_id,store_id,platform,keyword,week_start,sample_count,interaction_total,interaction_median,hot_count,top,created_at)
			VALUES ($1,$2,'xiaohongshu',$3,$4,$5,$6,$7,$8,$9::jsonb,$10)`,
			f.Shop.Res.TenantID, f.Shop.Res.StoreID, keyword, week, count, total, median, hot, top, f.Now)
		return err
	}
	rows := []struct {
		keyword, week string
		count         int
		total, median int64
		hot           int
		top           string
	}{
		{"挑染", "2026-10-26", 8, 800, 100, 0, `[{"title":"挑染灵感合集","interaction":180,"published_at":"2026-10-28T09:00:00+08:00","url":""}]`},
		{"挑染", "2026-11-02", 8, 2000, 250, 0, `[{"title":"秋冬挑染色卡","interaction":420,"published_at":"2026-11-04T09:00:00+08:00","url":""}]`},
		{"烫发", "2026-10-26", 8, 1200, 150, 0, `[{"title":"烫发护理","interaction":260,"published_at":"2026-10-28T09:00:00+08:00","url":""}]`},
		{"烫发", "2026-11-02", 9, 13300, 150, 1, `[{"title":"一条爆款烫发视频","interaction":12000,"published_at":"2026-11-03T09:00:00+08:00","url":""}]`},
		{"短发", "2026-11-02", 5, 600, 120, 0, `[{"title":"短发造型","interaction":200,"published_at":"2026-11-05T09:00:00+08:00","url":""}]`},
	}
	for _, r := range rows {
		if err := snapshot(r.keyword, r.week, r.count, r.total, r.median, r.hot, r.top); err != nil {
			dbtest.Rollback(tb, tx)
			return err
		}
	}
	articles := []struct{ key, account, title, summary string }{
		{"eval-a1", "美发观察", "挑染后怎么护理才不掉色", "讲挑染做完以后的护理方法。"},
		{"eval-a2", "行业八卦", "某连锁品牌年会现场", "年会节目和抽奖。"},
		{"eval-a3", "生活小事", "周末去哪里露营", "露营装备清单。"},
	}
	for _, a := range articles {
		if _, err := tx.Exec(ctx, `
			INSERT INTO trend_articles (tenant_id,store_id,article_key,account,title,summary,url,published_at,week_start,created_at)
			VALUES ($1,$2,$3,$4,$5,$6,'',$7,'2026-11-02',$7)`,
			f.Shop.Res.TenantID, f.Shop.Res.StoreID, a.key, a.account, a.title, a.summary, f.Now.Add(-24*time.Hour)); err != nil {
			dbtest.Rollback(tb, tx)
			return err
		}
	}
	dbtest.Commit(tb, tx)
	return seedDyeOrders(tb, f)
}

// seedDyeOrders 给本店「染发」项目放两周的单据：本周（11-02 到 11-08）3 单、上周（10-26 到 11-01）1 单，简报要照这两个数对照挑染的涨势。
func seedDyeOrders(tb testing.TB, f *eval.Fixture) error {
	tb.Helper()
	defer f.Shop.SetNow(f.Now)
	for _, day := range []string{"2026-11-03", "2026-11-04", "2026-11-05", "2026-10-28"} {
		at, err := time.ParseInLocation("2006-01-02 15:04", day+" 12:00", f.Now.Location())
		if err != nil {
			return err
		}
		f.Shop.SetNow(at)
		opened := f.Shop.Call(tb, f.Shop.Owner, "open_order", map[string]any{
			"customer_id": f.Refs["customer:周先生"], "gender": "male", "designated": false,
			"items": []any{map[string]any{"item_id": f.Refs["item:染发"], "staff": []any{map[string]any{"slot": 1, "staff_id": f.Refs["staff:阿峰"]}}}},
		}, 200)
		price, _ := opened.Body["items"].([]any)[0].(map[string]any)["price"].(string)
		f.Shop.Call(tb, f.Shop.Owner, "checkout_orders", map[string]any{
			"orders": []any{map[string]any{"order_id": opened.Body["id"], "payments": []any{map[string]any{"method": "cash", "amount": price}}}},
		}, 200)
	}
	return nil
}

func seedAgentReminders(tb testing.TB, ctx context.Context, f *eval.Fixture, testCase storeobs.AgentCase) error {
	for i, reminder := range testCase.Reminders {
		staffID, err := f.ResolveString(reminder.Recipient)
		if err != nil {
			return fmt.Errorf("%s reminder 收件人：%w", testCase.ID, err)
		}
		recipient, err := uuid.Parse(staffID)
		if err != nil {
			return fmt.Errorf("%s reminder 收件人不是员工编号：%w", testCase.ID, err)
		}
		subject, err := resolveSubject(f, reminder.Subject)
		if err != nil {
			return err
		}
		id := uuid.NewSHA1(uuid.NameSpaceOID, []byte("agent-reminder/"+testCase.ID+"/"+strconv.Itoa(i)))
		f.Refs[fmt.Sprintf("notification:%s:%d", testCase.ID, i)] = id.String()
		tx := dbtest.AppTx(tb, f.Shop.Pool, f.Shop.Res.TenantID)
		_, err = tx.Exec(ctx, `
			INSERT INTO ai_outbox (tenant_id,store_id,id,recipient_id,tier,subject_kind,subject_id,body,status,queued_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,'queued',$9)`,
			f.Shop.Res.TenantID, f.Shop.Res.StoreID, id, recipient, reminder.Tier, subject.Kind, subject.ID,
			reminder.Body, f.Now.Add(-time.Hour))
		if err != nil {
			dbtest.Rollback(tb, tx)
			return err
		}
		dbtest.Commit(tb, tx)
	}
	return nil
}
