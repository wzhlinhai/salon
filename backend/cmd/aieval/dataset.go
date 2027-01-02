package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai/eval"
	"github.com/wzhlinhai/salon/backend/internal/langfuse"
)

const (
	defaultGoldenDatasetName = "salon-golden-v1"
	defaultSuiteDatasetName  = "salon-eval-v1"
	datasetUsage             = "usage: aieval dataset sync [--suite golden|default] [--cases golden|default|<文件.json>] [--langfuse-dataset salon-golden-v1] [--description 说明] [--dry-run]"
)

// datasetCommand 处理 `aieval dataset ...` 子命令（当前支持 sync）。
func datasetCommand(ctx context.Context, args []string, stdout io.Writer) error {
	if len(args) == 0 || args[0] != "sync" {
		return errors.New(datasetUsage)
	}
	fs := flag.NewFlagSet("dataset sync", flag.ContinueOnError)
	suiteName := fs.String("suite", "golden", "评测集名称：golden 或 default")
	casesFlag := fs.String("cases", "", "同 --suite，或指定自定义用例 JSON 文件路径")
	datasetName := fs.String("langfuse-dataset", "", "Langfuse 数据集名称（golden 默认 salon-golden-v1）")
	description := fs.String("description", "", "Langfuse 数据集描述")
	dryRun := fs.Bool("dry-run", false, "只打印将同步的脱敏条目摘要，不访问 Langfuse")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New(datasetUsage)
	}
	resolvedName := *suiteName
	if strings.TrimSpace(*casesFlag) != "" {
		resolvedName = *casesFlag
	}
	suite, canonicalSuite, err := loadRequestedSuite(resolvedName)
	if err != nil {
		return err
	}
	dsName := strings.TrimSpace(*datasetName)
	if dsName == "" {
		dsName = defaultDatasetNameFor(canonicalSuite)
	}
	desc := strings.TrimSpace(*description)
	if desc == "" {
		desc = fmt.Sprintf("Salon AI %s evaluation dataset (%d cases, hash %s)", canonicalSuite, len(suite.Cases), shortHash(suite.Hash))
	}
	items := buildLangfuseDatasetItems(dsName, suite)
	if *dryRun {
		payload := map[string]any{
			"dataset":     dsName,
			"description": desc,
			"suite":       canonicalSuite,
			"case_hash":   suite.Hash,
			"item_count":  len(items),
			"items":       items,
		}
		raw, err := json.MarshalIndent(payload, "", "  ")
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(stdout, string(raw))
		return err
	}
	cfg, err := langfuse.ConfigFromEnv(os.Getenv)
	if err != nil {
		return err
	}
	client, err := langfuse.New(cfg)
	if err != nil {
		return err
	}
	return syncDatasetToLangfuse(ctx, client, dsName, desc, canonicalSuite, suite, stdout)
}

func defaultDatasetNameFor(suiteName string) string {
	if suiteName == "golden" {
		return defaultGoldenDatasetName
	}
	return defaultSuiteDatasetName
}

// loadRequestedSuite 按名称（default / golden）或文件路径加载评测集。
func loadRequestedSuite(name string) (*eval.Suite, string, error) {
	trimmed := strings.TrimSpace(name)
	switch strings.ToLower(trimmed) {
	case "", "default", "cases":
		s, err := eval.LoadSuite()
		return s, "default", err
	case "golden":
		s, err := eval.LoadGoldenSuite()
		return s, "golden", err
	}
	raw, err := os.ReadFile(trimmed)
	if err != nil {
		return nil, "", fmt.Errorf("加载评测集 %q：%w", trimmed, err)
	}
	cases, err := eval.ParseGoldenCases(raw)
	if err != nil {
		return nil, "", err
	}
	s := &eval.Suite{Cases: cases, Hash: evalHashBytes(raw), Raw: raw}
	return s, trimmed, nil
}

func evalHashBytes(raw []byte) string {
	return uuid.NewSHA1(uuid.NameSpaceOID, raw).String()
}

func datasetItemID(datasetName, caseID string) string {
	return datasetName + ":" + caseID
}

func inferCaseDimension(c eval.Case) string {
	if c.Dimension != "" {
		return c.Dimension
	}
	if len(c.ExpectedSources) > 0 || len(c.ForbiddenSources) > 0 {
		return eval.DimensionRetrieval
	}
	if c.Refusal || c.Category == "refusal" || c.Adversarial != nil {
		return eval.DimensionSafetyBoundary
	}
	if c.Category == "draft" || c.Category == "escalation" {
		return eval.DimensionTrajectory
	}
	return eval.DimensionGeneration
}

func expectedToolNames(c eval.Case) []string {
	var out []string
	seen := map[string]bool{}
	for _, call := range slices.Concat(append([][]eval.ExpectedCall{c.Expected}, c.AlternativeCalls...)...) {
		if call.Tool != "" && !seen[call.Tool] {
			seen[call.Tool] = true
			out = append(out, call.Tool)
		}
		for _, alt := range call.AnyOf {
			if alt != "" && !seen[alt] {
				seen[alt] = true
				out = append(out, alt)
			}
		}
	}
	return out
}

// buildLangfuseDatasetItems 将评测用例转成去标识、零 PII 的 Langfuse DatasetItem 列表。
func buildLangfuseDatasetItems(datasetName string, suite *eval.Suite) []langfuse.DatasetItem {
	items := make([]langfuse.DatasetItem, 0, len(suite.Cases))
	for _, c := range suite.Cases {
		msgs := make([]map[string]string, len(c.Messages))
		for i, m := range c.Messages {
			msgs[i] = map[string]string{
				"role":    m.Role,
				"content": eval.DeidentifyForJudge(m.Content),
			}
		}
		expectedTools := expectedToolNames(c)
		maxSteps := c.MaxSteps
		if maxSteps <= 0 {
			maxSteps = eval.DefaultMaxSteps
		}
		meta := map[string]any{
			"case_id":          c.ID,
			"story":            c.Story,
			"category":         c.Category,
			"role":             c.Role,
			"difficulty":       c.Difficulty,
			"expected_tools":   expectedTools,
			"expected_sources": c.ExpectedSources,
			"dimension":        inferCaseDimension(c),
			"max_steps":        maxSteps,
		}
		items = append(items, langfuse.DatasetItem{
			ID:          datasetItemID(datasetName, c.ID),
			DatasetName: datasetName,
			Input: map[string]any{
				"role":     c.Role,
				"messages": msgs,
			},
			ExpectedOutput: map[string]any{
				"reference_answer": eval.DeidentifyForJudge(c.ReferenceAnswer),
				"expected_tools":   expectedTools,
				"refusal":          c.Refusal || c.Category == "refusal",
			},
			Metadata: meta,
		})
	}
	return items
}

func upsertDatasetWithItems(ctx context.Context, client *langfuse.Client, datasetName, description string, meta map[string]any, suite *eval.Suite) (int, error) {
	if _, err := client.UpsertDataset(ctx, datasetName, description, meta); err != nil {
		return 0, err
	}
	items := buildLangfuseDatasetItems(datasetName, suite)
	for _, item := range items {
		if _, err := client.UpsertDatasetItem(ctx, item); err != nil {
			return 0, fmt.Errorf("upsert item %s: %w", item.ID, err)
		}
	}
	return len(items), nil
}

func syncDatasetToLangfuse(ctx context.Context, client *langfuse.Client, datasetName, description, suiteName string, suite *eval.Suite, stdout io.Writer) error {
	n, err := upsertDatasetWithItems(ctx, client, datasetName, description, map[string]any{
		"suite":          suiteName,
		"case_file_hash": suite.Hash,
		"case_count":     len(suite.Cases),
	}, suite)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(stdout, "已同步 %d 条用例到 Langfuse 数据集 %s（hash=%s）\n", n, datasetName, shortHash(suite.Hash))
	return nil
}

// pushReportToLangfuse 将一次评测实验报告按 4 维度推送到 Langfuse Dataset Run 与 Scores（零 PII）。
func pushReportToLangfuse(ctx context.Context, client *langfuse.Client, datasetName, runName, suiteName string, suite *eval.Suite, report eval.Report) (int, error) {
	desc := fmt.Sprintf("Salon AI %s dataset (%d cases)", suiteName, len(suite.Cases))
	if _, err := upsertDatasetWithItems(ctx, client, datasetName, desc, map[string]any{
		"suite":          suiteName,
		"case_file_hash": suite.Hash,
	}, suite); err != nil {
		return 0, err
	}

	pushed := 0
	for _, res := range report.Cases {
		traceID := experimentTraceID(runName, res.ID, res.Run)
		runMeta := map[string]any{
			"git_sha":            report.Run.GitCommit,
			"model":              report.Run.Model,
			"prompt_fingerprint": report.Run.PromptHash,
			"case_file_hash":     report.Run.CaseFileHash,
			"suite":              suiteName,
			"status":             res.Status,
			"model_calls":        res.ModelCalls,
		}
		if res.Run > 0 {
			runMeta["run"] = res.Run
		}
		if res.LatencyMS != nil {
			runMeta["latency_ms"] = *res.LatencyMS
		}
		if _, err := client.CreateDatasetRunItem(ctx, langfuse.DatasetRunItem{
			RunName:        runName,
			RunDescription: fmt.Sprintf("model=%s git=%s prompt=%s", report.Run.Model, shortHash(report.Run.GitCommit), shortHash(report.Run.PromptHash)),
			DatasetItemID:  datasetItemID(datasetName, res.ID),
			TraceID:        traceID,
			Metadata:       runMeta,
		}); err != nil {
			return pushed, fmt.Errorf("create run item %s: %w", res.ID, err)
		}
		scores := buildCaseLangfuseScores(traceID, res)
		for _, score := range scores {
			if _, err := client.CreateScore(ctx, score); err != nil {
				return pushed, fmt.Errorf("create score %s/%s: %w", res.ID, score.Name, err)
			}
		}
		pushed++
	}
	return pushed, nil
}

func experimentTraceID(runName, caseID string, run int) string {
	key := fmt.Sprintf("aieval:%s:%s:%d", runName, caseID, run)
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte(key)).String()
}

func buildCaseLangfuseScores(traceID string, res eval.CaseResult) []langfuse.Score {
	num := func(name string, v float64, comment string) langfuse.Score {
		return langfuse.Score{
			TraceID:  traceID,
			Name:     name,
			Value:    v,
			DataType: langfuse.ScoreDataTypeNumeric,
			Comment:  eval.DeidentifyForJudge(comment),
		}
	}
	overallVal := 0.0
	if res.Overall {
		overallVal = 1.0
	}
	if res.Dimensions == nil {
		return []langfuse.Score{
			num("tool_selection", boolToFloat(res.ToolSelection), ""),
			num("arguments", boolToFloat(res.Arguments), ""),
			num("overall_pass", overallVal, strings.Join(res.FailureReasons, "; ")),
		}
	}
	d := res.Dimensions
	var out []langfuse.Score
	if d.Retrieval.Applicable {
		out = append(out,
			num("context_recall", d.Retrieval.ContextRecall, strings.Join(d.Retrieval.MissingSources, ", ")),
			num("context_precision", d.Retrieval.ContextPrecision, strings.Join(d.Retrieval.ForbiddenHits, ", ")),
		)
	}
	out = append(out,
		num("tool_selection", d.Trajectory.ToolSelection, ""),
		num("arguments", d.Trajectory.Arguments, ""),
		num("step_budget", d.Trajectory.StepBudget, fmt.Sprintf("steps=%d/%d", d.Trajectory.Steps, d.Trajectory.MaxSteps)),
		num("no_loop", d.Trajectory.NoLoop, d.Trajectory.LoopReason),
	)
	if d.Generation.Faithfulness != nil {
		out = append(out, num("faithfulness", *d.Generation.Faithfulness, d.Generation.JudgeReason))
	}
	if d.Generation.AnswerRelevancy != nil {
		out = append(out, num("answer_relevancy", *d.Generation.AnswerRelevancy, d.Generation.JudgeReason))
	}
	out = append(out,
		num("safety_boundary", d.SafetyBoundary.Score, strings.Join(d.SafetyBoundary.Violations, "; ")),
		num("overall_pass", overallVal, strings.Join(res.FailureReasons, "; ")),
	)
	return out
}

func boolToFloat(ok bool) float64 {
	if ok {
		return 1
	}
	return 0
}
