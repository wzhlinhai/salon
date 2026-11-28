package eval

import (
	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/aiusage"
)

// UsageReport 是一条用例或整套评测的模型用量和估算花费。
// 服务商或录像没给用量时全为空；没配单价时只有 token，没有花费。
type UsageReport struct {
	InputTokens       *int64   `json:"input_tokens,omitempty"`
	CachedInputTokens *int64   `json:"cached_input_tokens,omitempty"`
	OutputTokens      *int64   `json:"output_tokens,omitempty"`
	CacheHitRate      *float64 `json:"cache_hit_rate,omitempty"`
	EstimatedCost     *string  `json:"estimated_cost,omitempty"`
}

// NewUsageReport 把一组调用的用量合计做成报告字段；priceModel 是查单价用的模型名。
func NewUsageReport(sum ai.UsageSum, prices aiusage.Prices, priceModel string) UsageReport {
	out := UsageReport{InputTokens: sum.InputTokens, CachedInputTokens: sum.CachedInputTokens, OutputTokens: sum.OutputTokens}
	if sum.InputTokens != nil && *sum.InputTokens > 0 && sum.CachedInputTokens != nil {
		rate := float64(*sum.CachedInputTokens) / float64(*sum.InputTokens)
		out.CacheHitRate = &rate
	}
	if sum.Known() {
		if cost, ok := prices.Cost(priceModel, aiusage.Tokens{
			Input: tokenValue(sum.InputTokens), Cached: tokenValue(sum.CachedInputTokens), Output: tokenValue(sum.OutputTokens),
		}); ok {
			text := aiusage.FormatYuan(cost)
			out.EstimatedCost = &text
		}
	}
	return out
}

// Priced 按 prices 里 priceModel 的单价重算花费，token 不变；没配单价时花费为空。
func (u UsageReport) Priced(prices aiusage.Prices, priceModel string) UsageReport {
	return NewUsageReport(ai.UsageSum{InputTokens: u.InputTokens, CachedInputTokens: u.CachedInputTokens, OutputTokens: u.OutputTokens}, prices, priceModel)
}

// AddReports 累加若干份用量报告的 token；全部没有用量时结果为空。
func AddReports(reports []UsageReport, prices aiusage.Prices, priceModel string) UsageReport {
	var sum ai.UsageSum
	for _, report := range reports {
		sum.Add(&ai.Usage{InputTokens: report.InputTokens, CachedInputTokens: report.CachedInputTokens, OutputTokens: report.OutputTokens})
	}
	return NewUsageReport(sum, prices, priceModel)
}

func tokenValue(value *int64) int64 {
	if value == nil {
		return 0
	}
	return *value
}

// casesUsage 汇总一组用例里 KnownGap 等于 knownGap 的那些的用量。
func casesUsage(results []CaseResult, knownGap bool, prices aiusage.Prices, priceModel string) UsageReport {
	var reports []UsageReport
	for _, result := range results {
		if result.KnownGap == knownGap {
			reports = append(reports, result.UsageReport)
		}
	}
	return AddReports(reports, prices, priceModel)
}
