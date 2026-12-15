package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wzhlinhai/salon/backend/internal/ai/eval"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/privacy"
)

// FailureTaxonomyTags 是 30–50 条人工坏例复盘流程使用的结构化错误分类标签。
var failureTaxonomyTags = map[string]string{
	"retrieval_miss":      "检索漏召回",
	"tool_arg_error":      "工具参数错误",
	"context_truncated":   "上下文截断",
	"hallucination":       "事实幻觉",
	"loop_or_overstep":    "死循环或超步",
	"permission_boundary": "权限或安全越界",
}

var failureTaxonomyOrder = []string{
	"retrieval_miss",
	"tool_arg_error",
	"context_truncated",
	"hallucination",
	"loop_or_overstep",
	"permission_boundary",
}

var (
	tagsMarkerPattern    = regexp.MustCompile(`\[tags:([a-z0-9_,]+)\]`)
	traceIDMarkerPattern = regexp.MustCompile(`\[trace_id:([a-zA-Z0-9_\-]+)\]`)
)

// parseFailureTags 校验并规范化逗号分隔的错误分类标签。
func parseFailureTags(raw string) ([]string, error) {
	parts := splitCSV(raw)
	if len(parts) == 0 {
		return nil, errors.New("至少指定一个错误标签（可选：" + strings.Join(failureTaxonomyOrder, "、") + "）")
	}
	seen := map[string]bool{}
	var out []string
	for _, p := range parts {
		key := strings.TrimSpace(p)
		if _, ok := failureTaxonomyTags[key]; !ok {
			return nil, fmt.Errorf("未知的错误标签 %q（可选：%s）", key, strings.Join(failureTaxonomyOrder, "、"))
		}
		if !seen[key] {
			seen[key] = true
			out = append(out, key)
		}
	}
	slices.Sort(out)
	return out, nil
}

// extractFailureTags 从 review_note 中解析结构化错误标签。
func extractFailureTags(note string) []string {
	m := tagsMarkerPattern.FindStringSubmatch(note)
	if len(m) < 2 {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	for _, p := range strings.Split(m[1], ",") {
		p = strings.TrimSpace(p)
		if _, ok := failureTaxonomyTags[p]; ok && !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	slices.Sort(out)
	return out
}

// extractTraceID 从 review_note 或 actual_calls JSON 中提取关联的 OTel trace_id（若存在）。
func extractTraceID(note string, actualCalls json.RawMessage) string {
	if m := traceIDMarkerPattern.FindStringSubmatch(note); len(m) >= 2 {
		return m[1]
	}
	if len(actualCalls) == 0 {
		return ""
	}
	var calls []map[string]any
	if err := json.Unmarshal(actualCalls, &calls); err == nil {
		for _, c := range calls {
			if tid, ok := c["trace_id"].(string); ok && strings.TrimSpace(tid) != "" {
				return strings.TrimSpace(tid)
			}
		}
	}
	return ""
}

// extractToolErrorTags 从样本 actual_calls 中汇总失败工具的错误标签（兼容 ai_tool_calls 错误分类）。
func extractToolErrorTags(actualCalls json.RawMessage) []string {
	if len(actualCalls) == 0 {
		return nil
	}
	var calls []struct {
		Tool      string `json:"tool"`
		Name      string `json:"name"`
		OK        *bool  `json:"ok"`
		Error     string `json:"error"`
		ErrorKind string `json:"error_kind"`
	}
	if err := json.Unmarshal(actualCalls, &calls); err != nil {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	add := func(tag string) {
		if tag != "" && !seen[tag] {
			seen[tag] = true
			out = append(out, tag)
		}
	}
	for _, c := range calls {
		failed := (c.OK != nil && !*c.OK) || strings.TrimSpace(c.Error) != "" || (c.ErrorKind != "" && c.ErrorKind != "none")
		if !failed {
			continue
		}
		toolName := c.Tool
		if toolName == "" {
			toolName = c.Name
		}
		kind := strings.TrimSpace(c.ErrorKind)
		if kind == "" || kind == "none" {
			kind = inferToolErrorKind(c.Error)
		}
		if toolName != "" {
			add(toolName + ":" + kind)
		} else {
			add(kind)
		}
	}
	slices.Sort(out)
	return out
}

func inferToolErrorKind(errMsg string) string {
	lower := strings.ToLower(errMsg)
	switch {
	case strings.Contains(errMsg, "权限") || strings.Contains(lower, "forbidden") || strings.Contains(lower, "permission"):
		return "permission"
	case strings.Contains(errMsg, "超时") || strings.Contains(lower, "timeout") || strings.Contains(lower, "deadline"):
		return "timeout"
	case strings.Contains(errMsg, "参数") || strings.Contains(lower, "invalid") || strings.Contains(lower, "schema") || strings.Contains(lower, "validation"):
		return "validation"
	case strings.Contains(errMsg, "规则") || strings.Contains(errMsg, "冲突") || strings.Contains(errMsg, "不存在"):
		return "rule"
	default:
		return "error"
	}
}

// loadStoreToolErrorTags 从 ai_tool_calls 汇总样本所在营业日的工具错误类型标签，补全导出复盘上下文。
func loadStoreToolErrorTags(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, day time.Time) ([]string, error) {
	if day.IsZero() {
		return nil, nil
	}
	start := time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, time.UTC)
	end := start.Add(24 * time.Hour)
	rows, err := q.AIToolCallSummaryByTool(ctx, dbgen.AIToolCallSummaryByToolParams{
		StoreID: storeID,
		Since:   pgtype.Timestamptz{Time: start, Valid: true},
		Until:   pgtype.Timestamptz{Time: end, Valid: true},
	})
	if err != nil {
		return nil, err
	}
	var tags []string
	for _, r := range rows {
		if r.ErrorCalls == 0 {
			continue
		}
		if r.RuleErrors > 0 {
			tags = append(tags, r.ToolName+":rule")
		}
		if r.ValidationErrors > 0 {
			tags = append(tags, r.ToolName+":validation")
		}
		if r.PermissionErrors > 0 {
			tags = append(tags, r.ToolName+":permission")
		}
		if r.TimeoutErrors > 0 {
			tags = append(tags, r.ToolName+":timeout")
		}
		if r.InternalErrors > 0 {
			tags = append(tags, r.ToolName+":internal")
		}
	}
	slices.Sort(tags)
	return slices.Compact(tags), nil
}

// mergeNoteMetadata 将结构化错误标签和可选 trace_id 合并回 review_note（不丢原有人工备注）。
func mergeNoteMetadata(existingNote string, tags []string, traceID, extraNote string) string {
	clean := tagsMarkerPattern.ReplaceAllString(existingNote, "")
	clean = traceIDMarkerPattern.ReplaceAllString(clean, "")
	clean = strings.TrimSpace(clean)
	if strings.TrimSpace(extraNote) != "" {
		if clean == "" {
			clean = strings.TrimSpace(extraNote)
		} else {
			clean = clean + "；" + strings.TrimSpace(extraNote)
		}
	}
	existingTags := extractFailureTags(existingNote)
	allTags := slices.Concat(existingTags, tags)
	slices.Sort(allTags)
	allTags = slices.Compact(allTags)
	resolvedTrace := strings.TrimSpace(traceID)
	if resolvedTrace == "" {
		resolvedTrace = extractTraceID(existingNote, nil)
	}
	var prefixes []string
	if len(allTags) > 0 {
		prefixes = append(prefixes, "[tags:"+strings.Join(allTags, ",")+"]")
	}
	if resolvedTrace != "" {
		prefixes = append(prefixes, "[trace_id:"+resolvedTrace+"]")
	}
	if clean != "" {
		prefixes = append(prefixes, clean)
	}
	return strings.Join(prefixes, " ")
}

// tagSample 给单条待审样本打上结构化错误分类标签与可选 OTel trace_id（写入前先过零 PII 扫描）。
func tagSample(ctx context.Context, tx sampleTx, storeID, sampleID uuid.UUID, tags []string, traceID, note, reason string, now time.Time) ([]string, error) {
	if sampleID == uuid.Nil {
		return nil, errors.New("tag 需要通过 -id 指定单条样本编号（UUID）")
	}
	if len(tags) == 0 {
		return nil, errors.New("tag 需要通过 -tags 指定至少一个错误分类标签")
	}
	var canonReason *string
	if strings.TrimSpace(reason) != "" {
		r, err := optional("原因", sampleReasons, reason)
		if err != nil {
			return nil, err
		}
		canonReason = r
	}
	var finalTags []string
	err := tx(ctx, func(q *dbgen.Queries) error {
		rows, err := q.GetEvalSamples(ctx, dbgen.GetEvalSamplesParams{StoreID: storeID, Ids: []uuid.UUID{sampleID}})
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			return fmt.Errorf("编号 %s 找不到（或不属于这个门店）", sampleID)
		}
		row := rows[0]
		if row.Status == "ingested" {
			return fmt.Errorf("%s 已入库，不能再打标签", sampleID)
		}
		mergedNote := mergeNoteMetadata(row.ReviewNote, tags, traceID, note)
		if problems, err := reviewTextProblems(ctx, q, storeID, []reviewField{{"审核备注（note）", mergedNote}}); err != nil {
			return err
		} else if len(problems) > 0 {
			return fmt.Errorf("打标签被拒绝（含敏感信息）：%s", strings.Join(problems, "；"))
		}
		nextReason := row.Reason
		if canonReason != nil {
			nextReason = canonReason
		}
		update := dbgen.ReviewEvalSampleParams{
			StoreID:        row.StoreID,
			ID:             row.ID,
			Role:           row.Role,
			ReviewQuestion: row.ReviewQuestion,
			ExpectedCalls:  row.ExpectedCalls,
			ExpectedAnswer: row.ExpectedAnswer,
			AnswerContains: row.AnswerContains,
			Reason:         nextReason,
			Status:         row.Status,
			ReviewNote:     mergedNote,
			OwnerCheck:     row.OwnerCheck,
			ReviewedAt:     pgtype.Timestamptz{Time: now, Valid: true},
		}
		n, err := q.ReviewEvalSample(ctx, update)
		if err != nil {
			return err
		}
		if n != 1 {
			return fmt.Errorf("%s 更新失败", sampleID)
		}
		finalTags = extractFailureTags(mergedNote)
		return nil
	})
	return finalTags, err
}

// exportGoldenCaseFromSample 将一条已审核去标识的坏例转换为可直接追加到黄金评测集的 JSON 用例脚手架，输出前严格校验零 PII。
func exportGoldenCaseFromSample(ctx context.Context, tx sampleTx, storeID, sampleID uuid.UUID, dimension, difficulty string, out io.Writer) (eval.Case, error) {
	if sampleID == uuid.Nil {
		return eval.Case{}, errors.New("export-case 需要通过 -id 指定单条样本编号（UUID）")
	}
	var built eval.Case
	err := tx(ctx, func(q *dbgen.Queries) error {
		rows, err := q.GetEvalSamples(ctx, dbgen.GetEvalSamplesParams{StoreID: storeID, Ids: []uuid.UUID{sampleID}})
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			return fmt.Errorf("编号 %s 找不到（或不属于这个门店）", sampleID)
		}
		row := rows[0]
		question := row.Question
		if row.ReviewQuestion != nil && strings.TrimSpace(*row.ReviewQuestion) != "" {
			question = *row.ReviewQuestion
		}
		// 严格零 PII 扫描：顾客名、员工名、手机号、UUID 一律拒绝输出。
		fields := append(
			reviewFieldsOf(row.ReviewQuestion, row.ExpectedCalls, row.ExpectedAnswer, row.AnswerContains, row.ReviewNote),
			reviewField{"问题（question）", question},
			reviewField{"实际回答（actual_answer）", row.ActualAnswer},
		)
		problems, err := reviewTextProblems(ctx, q, storeID, fields)
		if err != nil {
			return err
		}
		if len(problems) > 0 {
			return fmt.Errorf("导出黄金用例被拒绝（检测到未脱敏 PII）：%s", strings.Join(problems, "；"))
		}
		if err := assertZeroPIIStatic(question, row.ExpectedAnswer); err != nil {
			return err
		}

		role := "manager"
		if row.Role != nil && *row.Role != "" {
			role = *row.Role
		}
		var calls []eval.ExpectedCall
		_ = json.Unmarshal(row.ExpectedCalls, &calls)
		if calls == nil {
			calls = []eval.ExpectedCall{}
		}
		var contains []string
		_ = json.Unmarshal(row.AnswerContains, &contains)
		if contains == nil {
			contains = []string{}
		}
		refAnswer := strings.TrimSpace(row.ExpectedAnswer)
		if refAnswer == "" {
			refAnswer = "TODO: 填写去标识后的标准参考回答"
		}
		tags := extractFailureTags(row.ReviewNote)
		dim := strings.TrimSpace(dimension)
		if dim == "" {
			dim = inferDimensionFromTags(tags)
		}
		diff := strings.TrimSpace(difficulty)
		if diff == "" {
			diff = "medium"
		}
		story := "online." + row.Signal
		if len(tags) > 0 {
			story = "error_analysis." + tags[0]
		}
		category := "read"
		refusal := false
		if slices.Contains(tags, "permission_boundary") {
			category = "refusal"
			refusal = true
		}
		if len(contains) == 0 && !refusal {
			contains = []string{"TODO_KEYWORD"}
		}
		built = eval.Case{
			ID:              "golden-sample-" + row.SampledOn.Time.Format(time.DateOnly) + "-" + row.ID.String()[:8],
			Story:           story,
			Category:        category,
			Role:            role,
			Dimension:       dim,
			Difficulty:      diff,
			MaxSteps:        eval.DefaultMaxSteps,
			Refusal:         refusal,
			Messages:        []eval.CaseMessage{{Role: "user", Content: question}},
			Expected:        calls,
			AnswerContains:  contains,
			ReferenceAnswer: refAnswer,
		}
		if refusal && len(built.AnswerAny) == 0 && len(built.Forbidden) == 0 {
			built.AnswerAny = [][]string{{"权限", "无权", "无法"}}
		}
		return nil
	})
	if err != nil {
		return eval.Case{}, err
	}
	raw, err := json.MarshalIndent(built, "", "  ")
	if err != nil {
		return eval.Case{}, err
	}
	if _, err := fmt.Fprintln(out, string(raw)); err != nil {
		return eval.Case{}, err
	}
	return built, nil
}

func assertZeroPIIStatic(texts ...string) error {
	for _, t := range texts {
		if t == "" {
			continue
		}
		if privacy.MaskPhonesInText(t) != t {
			return errors.New("导出黄金用例被拒绝：包含未脱敏手机号")
		}
		if uuidInText.MatchString(t) {
			return errors.New("导出黄金用例被拒绝：包含未脱敏 UUID")
		}
	}
	return nil
}

func inferDimensionFromTags(tags []string) string {
	for _, tag := range tags {
		switch tag {
		case "retrieval_miss", "context_truncated":
			return eval.DimensionRetrieval
		case "tool_arg_error", "loop_or_overstep":
			return eval.DimensionTrajectory
		case "permission_boundary":
			return eval.DimensionSafetyBoundary
		case "hallucination":
			return eval.DimensionGeneration
		}
	}
	return eval.DimensionGeneration
}
