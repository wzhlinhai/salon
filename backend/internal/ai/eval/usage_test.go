package eval

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/aiusage"
)

func replayReport(t *testing.T, cassette *Cassette, cfg RunConfig) Report {
	t.Helper()
	suite := mustSuite(t)
	replay := NewReplay(cassette)
	factory := func(c Case, f *Fixture) ai.Model { return replay.Model(c, f) }
	cfg.ModelName, cfg.BaseURLHost = "replay", "offline"
	report, err := Run(context.Background(), t, suite, cfg, factory)
	if err != nil {
		t.Fatal(err)
	}
	return report
}

func TestEvalOldCassetteReplaysWithUnknownUsage(t *testing.T) {
	cassette, err := LoadCassette(baselinePath)
	if err != nil {
		t.Fatal(err)
	}
	for id, recording := range cassette.Cases {
		for _, call := range recording.Calls {
			if call.Usage != nil {
				t.Fatalf("baseline cassette must stay an old-format cassette, %s has usage", id)
			}
		}
	}
	prices := aiusage.Prices{"any": {Input: 10000, CachedInput: 200, Output: 20000}}
	report := replayReport(t, cassette, RunConfig{Prices: prices, PriceModel: "any"})
	assertPerfect(t, report, len(mustSuite(t).Cases))
	for _, result := range report.Cases {
		if result.InputTokens != nil || result.CachedInputTokens != nil || result.OutputTokens != nil || result.EstimatedCost != nil {
			t.Fatalf("%s: old cassette must give unknown usage, got %+v", result.ID, result.UsageReport)
		}
	}
	if usage := report.Aggregates.Usage; usage.InputTokens != nil || usage.CacheHitRate != nil || usage.EstimatedCost != nil {
		t.Fatalf("aggregate usage = %+v", usage)
	}
	raw, err := json.Marshal(report.Cases[0])
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	_ = json.Unmarshal(raw, &fields)
	if _, ok := fields["input_tokens"]; ok {
		t.Fatalf("unknown usage must not be written as a field: %s", raw)
	}
}

func TestEvalCassetteUsageFeedsReport(t *testing.T) {
	cassette, err := LoadCassette(baselinePath)
	if err != nil {
		t.Fatal(err)
	}
	// 给每条用例的每次调用记 100 输入（40 命中缓存）和 10 输出。
	wantCalls := map[string]int{}
	for id, recording := range cassette.Cases {
		for i := range recording.Calls {
			input, cached, output := int64(100), int64(40), int64(10)
			recording.Calls[i].Usage = &ai.Usage{InputTokens: &input, CachedInputTokens: &cached, OutputTokens: &output}
		}
		wantCalls[id] = len(recording.Calls)
		cassette.Cases[id] = recording
	}
	cassette.Model = "deepseek-flash"
	prices, err := aiusage.ParsePrices("deepseek-flash=1,0.5,2")
	if err != nil {
		t.Fatal(err)
	}
	report := replayReport(t, cassette, RunConfig{Prices: prices, PriceModel: cassette.Model})
	assertPerfect(t, report, len(mustSuite(t).Cases))

	var gapInput, mainInput int64
	for _, result := range report.Cases {
		calls := int64(wantCalls[result.ID])
		if result.InputTokens == nil || *result.InputTokens != 100*calls || *result.CachedInputTokens != 40*calls || *result.OutputTokens != 10*calls {
			t.Fatalf("%s: usage = %+v, calls = %d", result.ID, result.UsageReport, calls)
		}
		if result.KnownGap {
			gapInput += *result.InputTokens
		} else {
			mainInput += *result.InputTokens
		}
	}
	usage := report.Aggregates.Usage
	if usage.InputTokens == nil || *usage.InputTokens != mainInput || mainInput == 0 {
		t.Fatalf("aggregate input = %v, want %d", usage.InputTokens, mainInput)
	}
	if usage.CacheHitRate == nil || *usage.CacheHitRate != 0.4 {
		t.Fatalf("cache hit rate = %v", usage.CacheHitRate)
	}
	// 每 100 输入：60*1 + 40*0.5 = 80 万分之元×…；整套花费与逐条花费加总一致。
	if usage.EstimatedCost == nil {
		t.Fatal("a configured price must give a cost")
	}
	want, _ := prices.Cost("deepseek-flash", aiusage.Tokens{Input: mainInput, Cached: mainInput * 40 / 100, Output: mainInput / 10})
	if *usage.EstimatedCost != aiusage.FormatYuan(want) {
		t.Fatalf("cost = %s, want %s", *usage.EstimatedCost, aiusage.FormatYuan(want))
	}
	if gapInput > 0 && report.KnownGaps.Usage.InputTokens == nil || *report.KnownGaps.Usage.InputTokens != gapInput && gapInput > 0 {
		t.Fatalf("known gap usage = %+v", report.KnownGaps.Usage)
	}

	// 没配单价时只报 token，不报花费。
	noPrice := replayReport(t, cassette, RunConfig{})
	if noPrice.Aggregates.Usage.InputTokens == nil || noPrice.Aggregates.Usage.EstimatedCost != nil {
		t.Fatalf("no price: %+v", noPrice.Aggregates.Usage)
	}
}
