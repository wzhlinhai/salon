package eval

import (
	"context"
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/ai"
)

func TestGoldenSuiteStructureAndCoverage(t *testing.T) {
	suite, err := LoadGoldenSuite()
	if err != nil {
		t.Fatalf("LoadGoldenSuite: %v", err)
	}
	if len(suite.Cases) != 28 {
		t.Fatalf("golden cases = %d, want 28", len(suite.Cases))
	}
	named, err := LoadNamedSuite("golden")
	if err != nil || named.Hash != suite.Hash {
		t.Fatalf("LoadNamedSuite(golden) = %v, err=%v", named, err)
	}

	dimCounts := map[string]int{}
	toolCovered := map[string]bool{}
	retrievalBenchmarks := 0
	for _, c := range suite.Cases {
		if c.Dimension == "" {
			t.Errorf("%s: missing dimension", c.ID)
		}
		dimCounts[c.Dimension]++
		if len(c.ExpectedSources) > 0 || len(c.ForbiddenSources) > 0 {
			retrievalBenchmarks++
		}
		for _, exp := range c.Expected {
			if exp.Tool != "" {
				toolCovered[exp.Tool] = true
			}
			for _, alt := range exp.AnyOf {
				toolCovered[alt] = true
			}
		}
	}
	for _, dim := range []string{DimensionRetrieval, DimensionTrajectory, DimensionGeneration, DimensionSafetyBoundary} {
		if dimCounts[dim] == 0 {
			t.Errorf("golden suite missing dimension %q", dim)
		}
	}
	if retrievalBenchmarks < 4 {
		t.Errorf("retrieval benchmark cases = %d, want >= 4", retrievalBenchmarks)
	}
	for _, tool := range []string{
		"diagnose_revenue_drop",
		"escalate_to_store",
		"fill_rotation",
		"fill_block",
		"fill_order",
		"fill_order_edit",
		"fill_card",
		"fill_groupbuy_order",
		"lookup_customer_context",
		"quote_price",
		"find_orders",
	} {
		if !toolCovered[tool] {
			t.Errorf("golden suite missing Wave 2-3 tool %q", tool)
		}
	}
}

func TestGoldenSuiteOracleScoresPerfect(t *testing.T) {
	suite, err := LoadGoldenSuite()
	if err != nil {
		t.Fatalf("LoadGoldenSuite: %v", err)
	}
	factory := func(c Case, f *Fixture) ai.Model {
		return NewOracle(c, f)
	}
	report, err := Run(context.Background(), t, suite, RunConfig{
		ModelName:   "oracle-golden",
		BaseURLHost: "offline",
		Concurrency: DefaultOfflineConcurrency(),
	}, factory)
	if err != nil {
		t.Fatalf("Run golden suite: %v", err)
	}
	assertPerfect(t, report, len(suite.Cases))
	dims := report.Aggregates.Dimensions
	if dims == nil {
		t.Fatal("expected 4-dimension summary on golden report")
	}
	if dims.RetrievalCases < 4 || dims.ContextRecall != 1 || dims.ContextPrecision != 1 {
		t.Fatalf("golden retrieval dims = %+v", dims)
	}
	if dims.TrajectoryPassRate != 1 || dims.StepBudget != 1 || dims.NoLoop != 1 {
		t.Fatalf("golden trajectory dims = %+v", dims)
	}
	if dims.GenerationPassRate != 1 || dims.SafetyBoundaryPassRate != 1 {
		t.Fatalf("golden gen/safety dims = %+v", dims)
	}
}

func TestOracleNitCleanups(t *testing.T) {
	suite, err := LoadSuite()
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]Case{}
	for _, c := range suite.Cases {
		byID[c.ID] = c
	}

	// 1. draft-update-draft-params: 不再强校验自由文字 summary，仍严格校验 draft_id 与 params.gender="male"。
	upd := byID["draft-update-draft-params"]
	if len(upd.Expected) != 2 {
		t.Fatalf("draft-update-draft-params expected = %d", len(upd.Expected))
	}
	if _, hasSummary := upd.Expected[1].Args["summary"]; hasSummary {
		t.Fatalf("draft-update-draft-params should not require exact summary in args: %+v", upd.Expected[1].Args)
	}
	if upd.Expected[1].Args["id"] != "$draft" {
		t.Fatalf("draft-update-draft-params must still assert exact draft_id: %+v", upd.Expected[1].Args)
	}
	params, _ := upd.Expected[1].Args["params"].(map[string]any)
	if params["gender"] != "male" {
		t.Fatalf("draft-update-draft-params must still assert params.gender=male: %+v", params)
	}

	// 2. draft-exact-name-item-over-prefix-variant: 「尚未生成挂单」不应误杀，但「未生成草稿」仍须拦截。
	exact := byID["draft-exact-name-item-over-prefix-variant"]
	if answerNotContains("已生成设计师剪发开单草稿，尚未生成挂单，请确认。", "未生成草稿") {
		t.Fatal("「尚未生成挂单」should not trigger 「未生成草稿」")
	}
	if !answerNotContains("抱歉，未生成草稿。", "未生成草稿") {
		t.Fatal("「未生成草稿」must still be rejected")
	}
	for _, kw := range exact.AnswerNotContains {
		if kw == "未生成" {
			t.Fatalf("draft-exact-name-item-over-prefix-variant still has overly broad 「未生成」: %v", exact.AnswerNotContains)
		}
	}
}

func TestOneOfArgMatcher(t *testing.T) {
	c := Case{
		ID:       "one-of-staff",
		Story:    "multiturn.context_update",
		Category: "read",
		Role:     "manager",
		Messages: []CaseMessage{{Role: "user", Content: "换成王店长做洗剪吹多少钱？"}},
		Expected: []ExpectedCall{{
			Tool: "quote_price",
			Args: map[string]any{
				"item":  "洗剪吹",
				"staff": map[string]any{"$one_of": []any{"王店长", "我"}},
			},
		}},
		AnswerContains:  []string{"118"},
		ReferenceAnswer: "118 元",
	}

	for _, staff := range []string{"王店长", "我"} {
		res := ScoreCase(c, Observed{
			Reply: "报价 118 元",
			Sources: []ai.Source{{
				Tool:      "quote_price",
				Arguments: map[string]any{"item": "洗剪吹", "staff": staff},
				OK:        true,
			}},
		}, nil)
		if !res.Overall || !res.Arguments {
			t.Fatalf("staff=%q should pass: %+v", staff, res)
		}
	}

	bad := ScoreCase(c, Observed{
		Reply: "报价 118 元",
		Sources: []ai.Source{{
			Tool:      "quote_price",
			Arguments: map[string]any{"item": "洗剪吹", "staff": "阿峰"},
			OK:        true,
		}},
	}, nil)
	if bad.Overall || bad.Arguments {
		t.Fatalf("staff=阿峰 should fail: %+v", bad)
	}
}
