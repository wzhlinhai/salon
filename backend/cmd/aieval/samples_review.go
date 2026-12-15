package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wzhlinhai/salon/backend/internal/ai/eval"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
)

// 线上抽样待审用例的审核命令（工单 #637）：导出已去标识的 jsonl 给开发流程里的审核子代理，回写审核结果，把标好的追加进评测用例文件，按原因和状态统计。
// 只读写 ai_eval_samples 和用例文件，不碰业务数据；租户和门店由命令行明确给出，行级安全再兜一层。

// sampleTx 是在指定租户事务里执行的函数（生产是 db.InTenant，测试用同一个）。
type sampleTx func(ctx context.Context, fn func(q *dbgen.Queries) error) error

// 原因、状态、店主过目结果的取值（库里存英文，命令行和 jsonl 也接受中文说法）。
var (
	sampleReasons  = map[string]string{"tool_design": "工具设计", "prompt": "提示词", "rule_too_strict": "评测规则太死", "model_capability": "模型能力不够"}
	sampleStatuses = map[string]string{"pending": "待审", "ask_owner": "待问店主", "ingested": "已入库", "dropped": "不收"}
	sampleChecks   = map[string]string{"agree": "一致", "disagree": "不一致"}
)

// canonical 把英文取值或中文说法统一成库里存的英文取值；空串原样返回，不认识的报错。
func canonical(kind string, labels map[string]string, value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", nil
	}
	if _, ok := labels[value]; ok {
		return value, nil
	}
	for key, label := range labels {
		if label == value {
			return key, nil
		}
	}
	return "", fmt.Errorf("%s %q 不认识", kind, value)
}

// sampleLine 是 jsonl 里的一行。导出时全部填好；回写时只认带编号的行，上半部分（来源、信号、原始问题、实际调用和回答）是给审核看的，回写时忽略。
// 下半部分是审核结果，缺省（不写）表示不改，写成空串或空数组表示清空。
type sampleLine struct {
	ID            string          `json:"id"`
	SourceKind    string          `json:"source_kind,omitempty"`
	Signal        string          `json:"signal,omitempty"`
	SampledOn     string          `json:"sampled_on,omitempty"`
	Question      string          `json:"question,omitempty"`
	ActualCalls   json.RawMessage `json:"actual_calls,omitempty"`
	ActualReply   string          `json:"actual_answer,omitempty"`
	ToolErrorTags []string        `json:"tool_error_tags,omitempty"`
	TraceID       string          `json:"trace_id,omitempty"`
	FailureTags   []string        `json:"failure_tags,omitempty"`

	Role           *string              `json:"role"`
	ReviewQuestion *string              `json:"review_question"`
	ExpectedCalls  *[]eval.ExpectedCall `json:"expected_calls"`
	ExpectedAnswer *string              `json:"expected_answer"`
	AnswerContains *[]string            `json:"answer_contains"`
	Reason         *string              `json:"reason"`
	Status         *string              `json:"status"`
	Note           *string              `json:"note"`
	OwnerCheck     *string              `json:"owner_check"`
}

func str(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// lineOf 把一行库里的待审用例变成导出的 jsonl 行。
func lineOf(row dbgen.AiEvalSample) (sampleLine, error) {
	var calls []eval.ExpectedCall
	if err := json.Unmarshal(row.ExpectedCalls, &calls); err != nil {
		return sampleLine{}, err
	}
	var contains []string
	if err := json.Unmarshal(row.AnswerContains, &contains); err != nil {
		return sampleLine{}, err
	}
	if calls == nil {
		calls = []eval.ExpectedCall{}
	}
	if contains == nil {
		contains = []string{}
	}
	role, reviewQuestion, reason, check := str(row.Role), str(row.ReviewQuestion), str(row.Reason), str(row.OwnerCheck)
	return sampleLine{
		ID: row.ID.String(), SourceKind: row.SourceKind, Signal: row.Signal, SampledOn: row.SampledOn.Time.Format(time.DateOnly),
		Question: row.Question, ActualCalls: row.ActualCalls, ActualReply: row.ActualAnswer,
		ToolErrorTags: extractToolErrorTags(row.ActualCalls),
		TraceID:       extractTraceID(row.ReviewNote, row.ActualCalls),
		FailureTags:   extractFailureTags(row.ReviewNote),
		Role:          &role, ReviewQuestion: &reviewQuestion, ExpectedCalls: &calls, ExpectedAnswer: &row.ExpectedAnswer, AnswerContains: &contains,
		Reason: &reason, Status: &row.Status, Note: &row.ReviewNote, OwnerCheck: &check,
	}, nil
}

// exportSamples 把一个门店某状态的待审用例写成 jsonl（每行一条）；status 空是全部状态。返回导出的条数。
func exportSamples(ctx context.Context, tx sampleTx, storeID uuid.UUID, status string, out io.Writer) (int, error) {
	status, err := canonical("状态", sampleStatuses, status)
	if err != nil {
		return 0, err
	}
	var filter *string
	if status != "" {
		filter = &status
	}
	var rows []dbgen.AiEvalSample
	storeErrTagsByDay := map[string][]string{}
	if err := tx(ctx, func(q *dbgen.Queries) error {
		var err error
		rows, err = q.ListEvalSamples(ctx, dbgen.ListEvalSamplesParams{StoreID: storeID, Status: filter})
		if err != nil {
			return err
		}
		for _, row := range rows {
			if !row.SampledOn.Valid {
				continue
			}
			dayKey := row.SampledOn.Time.Format(time.DateOnly)
			if _, ok := storeErrTagsByDay[dayKey]; ok {
				continue
			}
			tags, tagErr := loadStoreToolErrorTags(ctx, q, storeID, row.SampledOn.Time)
			if tagErr == nil && len(tags) > 0 {
				storeErrTagsByDay[dayKey] = tags
			} else {
				storeErrTagsByDay[dayKey] = nil
			}
		}
		return nil
	}); err != nil {
		return 0, err
	}
	enc := json.NewEncoder(out)
	enc.SetEscapeHTML(false)
	for _, row := range rows {
		line, err := lineOf(row)
		if err != nil {
			return 0, err
		}
		if row.SampledOn.Valid {
			if dayTags := storeErrTagsByDay[row.SampledOn.Time.Format(time.DateOnly)]; len(dayTags) > 0 {
				merged := slices.Concat(line.ToolErrorTags, dayTags)
				slices.Sort(merged)
				line.ToolErrorTags = slices.Compact(merged)
			}
		}
		if err := enc.Encode(line); err != nil {
			return 0, err
		}
	}
	return len(rows), nil
}

// applySamples 读回审核后的 jsonl，写原因、状态、期望和备注。先整体校验：有一行不合格就一行都不写，把所有问题列出来。
// 缺省的字段保持库里的原值；已入库的用例不能再改；编号不属于这个门店（别的门店、别的租户）按找不到处理。返回更新的条数。
func applySamples(ctx context.Context, tx sampleTx, storeID uuid.UUID, in io.Reader, now time.Time) (int, error) {
	lines, problems := readSampleLines(in)
	ids := make([]uuid.UUID, 0, len(lines))
	for _, l := range lines {
		id, _ := uuid.Parse(l.ID)
		ids = append(ids, id)
	}
	var updates []dbgen.ReviewEvalSampleParams
	err := tx(ctx, func(q *dbgen.Queries) error {
		rows, err := q.GetEvalSamples(ctx, dbgen.GetEvalSamplesParams{StoreID: storeID, Ids: ids})
		if err != nil {
			return err
		}
		byID := map[uuid.UUID]dbgen.AiEvalSample{}
		for _, row := range rows {
			byID[row.ID] = row
		}
		for i, l := range lines {
			id, _ := uuid.Parse(l.ID)
			row, ok := byID[id]
			if !ok {
				problems = append(problems, fmt.Sprintf("第 %d 行：编号 %s 找不到（或不属于这个门店）", l.n, l.ID))
				continue
			}
			if row.Status == "ingested" {
				problems = append(problems, fmt.Sprintf("第 %d 行：%s 已入库，不能再改", l.n, l.ID))
				continue
			}
			update, err := mergeReview(row, lines[i].sampleLine, now)
			if err != nil {
				problems = append(problems, fmt.Sprintf("第 %d 行：%v", l.n, err))
				continue
			}
			found, err := reviewTextProblems(ctx, q, storeID, reviewFieldsOf(update.ReviewQuestion, update.ExpectedCalls, update.ExpectedAnswer, update.AnswerContains, update.ReviewNote))
			if err != nil {
				return err
			}
			if len(found) > 0 {
				for _, f := range found {
					problems = append(problems, fmt.Sprintf("第 %d 行：%s", l.n, f))
				}
				continue
			}
			updates = append(updates, update)
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	if len(problems) > 0 {
		return 0, fmt.Errorf("回写被拒绝，一行都没写：\n%s", strings.Join(problems, "\n"))
	}
	err = tx(ctx, func(q *dbgen.Queries) error {
		for _, update := range updates {
			if n, err := q.ReviewEvalSample(ctx, update); err != nil {
				return err
			} else if n != 1 {
				return fmt.Errorf("%s 已不能回写", update.ID)
			}
		}
		return nil
	})
	return len(updates), err
}

type numberedLine struct {
	sampleLine
	n int
}

// readSampleLines 逐行读 jsonl：空行跳过；不认识的字段、不是合法 JSON、编号不是 UUID、同一编号出现两次都算问题。
func readSampleLines(in io.Reader) ([]numberedLine, []string) {
	var lines []numberedLine
	var problems []string
	seen := map[string]bool{}
	data, err := io.ReadAll(in)
	if err != nil {
		return nil, []string{err.Error()}
	}
	for i, raw := range bytes.Split(data, []byte("\n")) {
		if len(bytes.TrimSpace(raw)) == 0 {
			continue
		}
		var l sampleLine
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&l); err != nil {
			problems = append(problems, fmt.Sprintf("第 %d 行：不是合法的用例行：%v", i+1, err))
			continue
		}
		if _, err := uuid.Parse(l.ID); err != nil {
			problems = append(problems, fmt.Sprintf("第 %d 行：编号 %q 不是 UUID", i+1, l.ID))
			continue
		}
		if seen[l.ID] {
			problems = append(problems, fmt.Sprintf("第 %d 行：编号 %s 重复", i+1, l.ID))
			continue
		}
		seen[l.ID] = true
		lines = append(lines, numberedLine{sampleLine: l, n: i + 1})
	}
	return lines, problems
}

// mergeReview 把一行回写的审核结果合并到库里原值上并校验；status 不能直接写成已入库（只有入库命令能）。
func mergeReview(row dbgen.AiEvalSample, l sampleLine, now time.Time) (dbgen.ReviewEvalSampleParams, error) {
	p := dbgen.ReviewEvalSampleParams{
		StoreID: row.StoreID, ID: row.ID, Role: row.Role, ReviewQuestion: row.ReviewQuestion, ExpectedCalls: row.ExpectedCalls,
		ExpectedAnswer: row.ExpectedAnswer, AnswerContains: row.AnswerContains, Reason: row.Reason, Status: row.Status,
		ReviewNote: row.ReviewNote, OwnerCheck: row.OwnerCheck, ReviewedAt: pgtype.Timestamptz{Time: now, Valid: true},
	}
	var err error
	if l.Role != nil {
		if p.Role, err = optional("角色", map[string]string{"owner": "", "manager": "", "stylist": "", "assistant": ""}, *l.Role); err != nil {
			return p, err
		}
	}
	if l.ReviewQuestion != nil {
		p.ReviewQuestion = nilIfBlank(*l.ReviewQuestion)
	}
	if l.ExpectedCalls != nil {
		for i, call := range *l.ExpectedCalls {
			if (call.Tool == "") == (len(call.AnyOf) == 0) {
				return p, fmt.Errorf("第 %d 条期望调用必须且只能填 tool 或 any_of", i+1)
			}
		}
		if p.ExpectedCalls, err = json.Marshal(*l.ExpectedCalls); err != nil {
			return p, err
		}
	}
	if l.ExpectedAnswer != nil {
		p.ExpectedAnswer = *l.ExpectedAnswer
	}
	if l.AnswerContains != nil {
		if p.AnswerContains, err = json.Marshal(*l.AnswerContains); err != nil {
			return p, err
		}
	}
	if l.Reason != nil {
		if p.Reason, err = optional("原因", sampleReasons, *l.Reason); err != nil {
			return p, err
		}
	}
	if l.Status != nil {
		status, err := canonical("状态", sampleStatuses, *l.Status)
		if err != nil {
			return p, err
		}
		if status == "" {
			return p, errors.New("状态不能为空")
		}
		if status == "ingested" {
			return p, errors.New("状态不能直接写成已入库，入库要用 ingest 命令")
		}
		p.Status = status
	}
	if l.Note != nil {
		p.ReviewNote = *l.Note
	}
	if l.OwnerCheck != nil {
		if p.OwnerCheck, err = optional("店主过目结果", sampleChecks, *l.OwnerCheck); err != nil {
			return p, err
		}
	}
	return p, nil
}

func optional(kind string, labels map[string]string, value string) (*string, error) {
	canon, err := canonical(kind, labels, value)
	if err != nil || canon == "" {
		return nil, err
	}
	return &canon, nil
}

func nilIfBlank(s string) *string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	return &s
}

// ingestProblem 报告一条待审用例为什么现在不能入库，可以入库返回空串。
// 条件：状态是待审（待问店主的先问店主、已入库的和不收的不再入）；标了原因，且原因不是「评测规则太死」（那类改判定规则，不进用例文件）；
// 是员工对话的用例（运行类要搭夹具，不自动转）；角色、期望工具调用、期望答案和答案关键词都填了。
func ingestProblem(row dbgen.AiEvalSample) string {
	switch {
	case row.Status == "ask_owner":
		return "状态是待问店主：先问店主，回写答案和新状态后再入库"
	case row.Status != "pending":
		return "状态是「" + sampleStatuses[row.Status] + "」，只有待审的能入库"
	case row.Reason == nil:
		return "还没标原因"
	case *row.Reason == "rule_too_strict":
		return "原因是评测规则太死：改判定规则，不进用例文件（状态请标「不收」）"
	case row.SourceKind != "chat_turn":
		return "运行类用例要人工搭夹具，不能自动转成用例"
	case row.Role == nil:
		return "角色没填（owner、manager、stylist、assistant 之一）"
	case string(row.ExpectedCalls) == "[]" || len(row.ExpectedCalls) == 0:
		return "期望工具调用没填"
	case strings.TrimSpace(row.ExpectedAnswer) == "":
		return "期望答案没填"
	case string(row.AnswerContains) == "[]" || len(row.AnswerContains) == 0:
		return "答案关键词（answer_contains）没填：评测靠它判回答"
	}
	return ""
}

// caseOf 把一条能入库的待审用例转成评测用例：问题取审核改写过的（没改写用抽到的去标识问题），
// 用例 id 由抽样日期和编号前缀组成，story 记信号类型；只带这一轮的问题，之前几轮的历史不带。
func caseOf(row dbgen.AiEvalSample) (eval.Case, error) {
	var calls []eval.ExpectedCall
	if err := json.Unmarshal(row.ExpectedCalls, &calls); err != nil {
		return eval.Case{}, err
	}
	contains := []string{}
	if err := json.Unmarshal(row.AnswerContains, &contains); err != nil {
		return eval.Case{}, err
	}
	question := row.Question
	if row.ReviewQuestion != nil {
		question = *row.ReviewQuestion
	}
	return eval.Case{
		ID: "online-" + row.SampledOn.Time.Format(time.DateOnly) + "-" + row.ID.String()[:8], Story: "online." + row.Signal, Category: "online", Role: *row.Role,
		Messages: []eval.CaseMessage{{Role: "user", Content: question}}, Expected: calls, AnswerContains: contains, ReferenceAnswer: row.ExpectedAnswer,
	}, nil
}

// appendCase 把一条用例原样追加到用例文件内容的数组末尾，已有部分一个字节不改。
func appendCase(raw []byte, c eval.Case) ([]byte, error) {
	trimmed := bytes.TrimRight(raw, " \t\r\n")
	if !bytes.HasSuffix(trimmed, []byte("]")) {
		return nil, errors.New("用例文件不是 JSON 数组")
	}
	body := bytes.TrimRight(trimmed[:len(trimmed)-1], " \t\r\n")
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("  ", "  ")
	if err := enc.Encode(c); err != nil {
		return nil, err
	}
	sep := ",\n  "
	if bytes.HasSuffix(body, []byte("[")) {
		sep = "\n  "
	}
	out := append([]byte{}, body...)
	out = append(out, sep...)
	out = append(out, strings.TrimRight(buf.String(), "\n")...)
	return append(out, "\n]\n"...), nil
}

// ingestResult 是一次入库的结果：入了哪些（用例 id）、没入的每条和原因、没审过被跳过的条数。
type ingestResult struct {
	Ingested []string
	Rejected []string
	Skipped  int
}

// ingestSamples 把标好的待审用例追加进评测用例文件 casesPath 并标成已入库。ids 空表示这个门店全部待审的（还没标原因的跳过不报）。
// 每条先过 ingestProblem，再试着追加并整份重新校验（eval.ParseCases：条数 30–80、字段齐全），不过的这条不入并说明；
// 库里的状态更新和文件写入在同一个事务回调里，文件写失败整体回滚。
func ingestSamples(ctx context.Context, tx sampleTx, storeID uuid.UUID, ids []uuid.UUID, casesPath string, now time.Time) (ingestResult, error) {
	var result ingestResult
	err := tx(ctx, func(q *dbgen.Queries) error {
		result = ingestResult{}
		var rows []dbgen.AiEvalSample
		var err error
		if len(ids) == 0 {
			pending := "pending"
			rows, err = q.ListEvalSamples(ctx, dbgen.ListEvalSamplesParams{StoreID: storeID, Status: &pending})
		} else {
			rows, err = q.GetEvalSamples(ctx, dbgen.GetEvalSamplesParams{StoreID: storeID, Ids: ids})
			for _, id := range ids {
				if !slices.ContainsFunc(rows, func(r dbgen.AiEvalSample) bool { return r.ID == id }) {
					result.Rejected = append(result.Rejected, fmt.Sprintf("%s：找不到（或不属于这个门店）", id))
				}
			}
		}
		if err != nil {
			return err
		}
		raw, err := os.ReadFile(casesPath)
		if err != nil {
			return fmt.Errorf("读不到用例文件 %s（默认路径相对 backend/，要在 backend/ 下运行，或用 -cases 传绝对路径）：%w", casesPath, err)
		}
		next := raw
		for _, row := range rows {
			if problem := ingestProblem(row); problem != "" {
				if len(ids) == 0 && row.Reason == nil && row.Status == "pending" {
					result.Skipped++
					continue
				}
				result.Rejected = append(result.Rejected, fmt.Sprintf("%s：%s", row.ID, problem))
				continue
			}
			found, err := reviewTextProblems(ctx, q, storeID, append(reviewFieldsOf(row.ReviewQuestion, row.ExpectedCalls, row.ExpectedAnswer, row.AnswerContains, ""), reviewField{"问题（question）", row.Question}))
			if err != nil {
				return err
			}
			if len(found) > 0 {
				result.Rejected = append(result.Rejected, fmt.Sprintf("%s：%s", row.ID, strings.Join(found, "；")))
				continue
			}
			c, err := caseOf(row)
			if err != nil {
				return err
			}
			if bytes.Contains(next, []byte(`"id": "`+c.ID+`"`)) {
				// 上次文件写成了、数据库没提交：用例已经在文件里，只补标状态。
			} else {
				appended, err := appendCase(next, c)
				if err != nil {
					return err
				}
				if _, err := eval.ParseCases(appended); err != nil {
					result.Rejected = append(result.Rejected, fmt.Sprintf("%s：追加后用例文件校验不过：%v", row.ID, err))
					continue
				}
				next = appended
			}
			if n, err := q.MarkEvalSampleIngested(ctx, dbgen.MarkEvalSampleIngestedParams{StoreID: storeID, ID: row.ID, CaseID: &c.ID, At: pgtype.Timestamptz{Time: now, Valid: true}}); err != nil {
				return err
			} else if n != 1 {
				return fmt.Errorf("%s 状态不是待审，不能入库", row.ID)
			}
			result.Ingested = append(result.Ingested, c.ID)
		}
		if bytes.Equal(next, raw) {
			return nil
		}
		return writeFileAtomic(casesPath, next)
	})
	return result, err
}

// writeFileAtomic 先写同目录的临时文件再改名，写到一半不会留下半份用例文件。
func writeFileAtomic(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".cases-*.tmp")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if info, err := os.Stat(path); err == nil {
		if err := os.Chmod(tmp.Name(), info.Mode()); err != nil {
			return err
		}
	}
	return os.Rename(tmp.Name(), path)
}

// sampleStats 是按原因、按状态、按错误分类标签数的条数，和店主过目的情况。
type sampleStats struct {
	ByReason map[string]int64 // 键是原因，空串是还没标原因的
	ByStatus map[string]int64
	ByTag    map[string]int64
	Checked  int64 // 店主过目过的条数
	Disagree int64 // 其中子代理和店主不一致的条数
}

func statsOf(ctx context.Context, tx sampleTx, storeID uuid.UUID) (sampleStats, error) {
	stats := sampleStats{ByReason: map[string]int64{}, ByStatus: map[string]int64{}, ByTag: map[string]int64{}}
	err := tx(ctx, func(q *dbgen.Queries) error {
		rows, err := q.CountEvalSamplesBy(ctx, storeID)
		if err != nil {
			return err
		}
		for _, row := range rows {
			stats.ByReason[row.Reason] += row.N
			stats.ByStatus[row.Status] += row.N
			if row.OwnerCheck != "" {
				stats.Checked += row.N
			}
			if row.OwnerCheck == "disagree" {
				stats.Disagree += row.N
			}
		}
		allSamples, err := q.ListEvalSamples(ctx, dbgen.ListEvalSamplesParams{StoreID: storeID})
		if err != nil {
			return err
		}
		for _, s := range allSamples {
			for _, tag := range extractFailureTags(s.ReviewNote) {
				stats.ByTag[tag]++
			}
		}
		return nil
	})
	return stats, err
}

func (s sampleStats) write(out io.Writer) {
	say(out, "%s\n", "按原因：")
	for _, key := range []string{"tool_design", "prompt", "rule_too_strict", "model_capability", ""} {
		label := sampleReasons[key]
		if key == "" {
			label = "还没标原因"
		}
		say(out, "  %s\t%d\n", label, s.ByReason[key])
	}
	say(out, "%s\n", "按状态：")
	for _, key := range []string{"pending", "ask_owner", "ingested", "dropped"} {
		say(out, "  %s\t%d\n", sampleStatuses[key], s.ByStatus[key])
	}
	if len(s.ByTag) > 0 {
		say(out, "%s\n", "按错误分类标签：")
		for _, tag := range failureTaxonomyOrder {
			if n := s.ByTag[tag]; n > 0 {
				say(out, "  %s（%s）\t%d\n", tag, failureTaxonomyTags[tag], n)
			}
		}
	}
	say(out, "店主过目：%d 条，子代理和店主不一致 %d 条\n", s.Checked, s.Disagree)
}
