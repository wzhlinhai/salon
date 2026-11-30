package storeai_test

import (
	"context"
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ai/eval"
	"github.com/wzhlinhai/salon/backend/internal/aiusage"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
	storeaieval "github.com/wzhlinhai/salon/backend/internal/storeai/eval"
)

func withEvalUsage(cassette *storeai.EvalCassette) int64 {
	var calls int64
	for id, recording := range cassette.Cases {
		for i := range recording.Calls {
			input, cached, output := int64(100), int64(25), int64(10)
			recording.Calls[i].Usage = &ai.Usage{InputTokens: &input, CachedInputTokens: &cached, OutputTokens: &output}
			calls++
		}
		cassette.Cases[id] = recording
	}
	return calls
}

func TestAgentReplayReportsCassetteUsage(t *testing.T) {
	suite, err := storeai.LoadAgentSuite()
	if err != nil {
		t.Fatal(err)
	}
	run := func(cassette *storeai.EvalCassette) storeaieval.AgentReport {
		replay := storeai.NewEvalReplay(cassette)
		factory := func(c storeai.AgentCase, f *eval.Fixture) ai.Model { return replay.Model(c.ID, f.Refs) }
		report, err := storeaieval.RunAgentSuite(context.Background(), t, suite, "replay", "offline", ai.CompactConfig{}, factory)
		if err != nil {
			t.Fatal(err)
		}
		return report
	}
	old, err := storeai.LoadEvalCassette(agentCassettePath)
	if err != nil {
		t.Fatal(err)
	}
	report := run(old)
	if report.Pass != report.Total || report.Usage.InputTokens != nil {
		t.Fatalf("old cassette must replay with unknown usage: %+v", report.Usage)
	}
	for _, result := range report.Cases {
		if result.InputTokens != nil {
			t.Fatalf("%s: %+v", result.ID, result.UsageReport)
		}
	}

	cassette, err := storeai.LoadEvalCassette(agentCassettePath)
	if err != nil {
		t.Fatal(err)
	}
	calls := withEvalUsage(cassette)
	cassette.Model = "deepseek-flash"
	report = run(cassette)
	if report.Pass != report.Total {
		t.Fatalf("report = %+v", report)
	}
	usage := report.Usage
	if usage.InputTokens == nil || *usage.InputTokens != 100*calls || *usage.CachedInputTokens != 25*calls || *usage.OutputTokens != 10*calls {
		t.Fatalf("usage = %+v, calls = %d", usage, calls)
	}
	if usage.CacheHitRate == nil || *usage.CacheHitRate != 0.25 || usage.EstimatedCost != nil {
		t.Fatalf("hit rate / cost without price: %+v", usage)
	}
	prices, err := aiusage.ParsePrices("deepseek-flash=1,0.5,2")
	if err != nil {
		t.Fatal(err)
	}
	report.ApplyPrices(prices, cassette.Model)
	want, _ := prices.Cost("deepseek-flash", aiusage.Tokens{Input: 100 * calls, Cached: 25 * calls, Output: 10 * calls})
	if report.Usage.EstimatedCost == nil || *report.Usage.EstimatedCost != aiusage.FormatYuan(want) {
		t.Fatalf("cost = %v, want %s", report.Usage.EstimatedCost, aiusage.FormatYuan(want))
	}
}

func TestClassifierReplayReportsCassetteUsage(t *testing.T) {
	suite, err := storeai.LoadClassifierSuite()
	if err != nil {
		t.Fatal(err)
	}
	cassette, err := storeai.LoadEvalCassette(classifierCassettePath)
	if err != nil {
		t.Fatal(err)
	}
	calls := withEvalUsage(cassette)
	replay := storeai.NewEvalReplay(cassette)
	factory := func(c storeai.ClassifierCase, refs map[string]string) ai.Model { return replay.Model(c.ID, refs) }
	report, err := storeaieval.RunClassifierSuite(context.Background(), t, suite, "replay", "offline", factory)
	if err != nil {
		t.Fatal(err)
	}
	if report.Pass != report.Total || report.Usage.InputTokens == nil || *report.Usage.InputTokens != 100*calls || *report.Usage.OutputTokens != 10*calls {
		t.Fatalf("usage = %+v calls = %d pass %d/%d", report.Usage, calls, report.Pass, report.Total)
	}
}

type usageStub struct{}

func (usageStub) Chat(context.Context, []ai.Message, []ops.Tool) (ai.Message, error) {
	input, output := int64(9), int64(3)
	return ai.Message{Role: ai.RoleAssistant, Content: "ok", Usage: &ai.Usage{InputTokens: &input, OutputTokens: &output}}, nil
}

func TestEvalRecorderStoresUsage(t *testing.T) {
	recorder := storeai.NewEvalRecorder()
	model := recorder.Model("case", nil, usageStub{})
	if _, err := model.Chat(context.Background(), []ai.Message{{Role: ai.RoleUser, Content: "hi"}}, nil); err != nil {
		t.Fatal(err)
	}
	calls := recorder.Cassette("hash").Cases["case"].Calls
	if len(calls) != 1 || calls[0].Usage == nil || *calls[0].Usage.InputTokens != 9 || *calls[0].Usage.OutputTokens != 3 {
		t.Fatalf("calls = %+v", calls)
	}
}
