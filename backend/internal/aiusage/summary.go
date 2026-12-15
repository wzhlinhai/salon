package aiusage

import (
	"context"
	"sort"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/perm"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// summaryDays 是用量汇总覆盖的营业日数，含今天。
const summaryDays = 7

// Register 声明 AI 用量汇总操作。prices 是按模型配的单价，没配的模型不估算花费。
func Register(r *ops.Registry, prices Prices) {
	ops.Register(r, ops.Operation[struct{}, UsageSummary]{
		Name: "ai_usage_summary", Summary: "按营业日汇总本店近 7 个营业日的 AI 模型调用次数、token、缓存命中率和估算花费",
		Kind: ops.Read, Permission: perm.SettingsManage, AI: ops.AINone,
		Handle: func(ctx context.Context, env ops.Env, _ *struct{}) (*UsageSummary, error) {
			return summarize(ctx, env, prices)
		},
	})
}

// UsageFigures 是一组模型调用的用量。token 合计只含服务商返回了用量的调用，次数含全部调用。
type UsageFigures struct {
	Calls             int64 `json:"calls" doc:"调用次数，含失败和没返回用量的调用"`
	Failures          int64 `json:"failures" doc:"失败的调用次数"`
	InputTokens       int64 `json:"input_tokens" doc:"输入 token 合计，含缓存命中的部分；没返回用量的调用不计入"`
	CachedInputTokens int64 `json:"cached_input_tokens" doc:"缓存命中的输入 token 合计"`
	OutputTokens      int64 `json:"output_tokens" doc:"输出 token 合计"`
	// CacheHitRate 是缓存命中输入除以输入，输入为 0 或未知时为空。
	CacheHitRate *float64 `json:"cache_hit_rate" nullable:"true" doc:"缓存命中率，0 到 1；没有已知输入时为空"`
	// EstimatedCost 是估算花费（元，4 位小数）；用到的模型没配单价、或没有已知 token 时为空，不是 0。
	EstimatedCost *string `json:"estimated_cost" nullable:"true" doc:"估算花费，单位元；用到的模型没配单价或没有已知 token 时为空"`
}

// UsageKindFigures 是一种运行的用量。
type UsageKindFigures struct {
	RunKind string `json:"run_kind" enum:"chat,store,staff,digest,classifier,compaction,memory,delegate,online_eval"`
	UsageFigures
}

// UsageDayFigures 是一个营业日的用量。
type UsageDayFigures struct {
	Day string `json:"day" format:"date"`
	UsageFigures
	ByRunKind []UsageKindFigures `json:"by_run_kind"`
}

// UsageSummary 是本店近 7 个营业日的 AI 用量：days 从今天往前排，total 是 7 天合计，by_run_kind 是 7 天按运行种类的分项。
type UsageSummary struct {
	Days      []UsageDayFigures  `json:"days"`
	Total     UsageFigures       `json:"total"`
	ByRunKind []UsageKindFigures `json:"by_run_kind"`
}

// accumulator 累计一组分组行，最后给出 UsageFigures。
type accumulator struct {
	calls, failures int64
	tokens          Tokens
	cost            int64
	costKnown       bool // 至少有一个有已知 token 的分组
	unpriced        bool // 有已知 token 的分组用了没配单价的模型
}

func (a *accumulator) add(row dbgen.AIUsageByDayRow, prices Prices) {
	a.addGroup(row.Model, row.Calls, row.Failures, row.InputKnownCalls+row.OutputKnownCalls, Tokens{Input: row.InputTokens, Cached: row.CachedInputTokens, Output: row.OutputTokens}, prices)
}

// addGroup 累计一个按模型分组的行：knownCalls 是返回了用量的调用数，为 0 时这一组没有花费可算。
func (a *accumulator) addGroup(model string, calls, failures, knownCalls int64, tokens Tokens, prices Prices) {
	a.calls += calls
	a.failures += failures
	a.tokens.Input += tokens.Input
	a.tokens.Cached += tokens.Cached
	a.tokens.Output += tokens.Output
	if knownCalls == 0 {
		return
	}
	a.costKnown = true
	cost, ok := prices.Cost(model, tokens)
	if !ok {
		a.unpriced = true
		return
	}
	a.cost += cost
}

func (a *accumulator) figures() UsageFigures {
	out := UsageFigures{
		Calls: a.calls, Failures: a.failures,
		InputTokens: a.tokens.Input, CachedInputTokens: a.tokens.Cached, OutputTokens: a.tokens.Output,
	}
	if a.tokens.Input > 0 {
		rate := float64(a.tokens.Cached) / float64(a.tokens.Input)
		out.CacheHitRate = &rate
	}
	if a.costKnown && !a.unpriced {
		text := FormatYuan(a.cost)
		out.EstimatedCost = &text
	}
	return out
}

func summarize(ctx context.Context, env ops.Env, prices Prices) (*UsageSummary, error) {
	storeID := env.Caller.StoreID
	today, err := settings.BusinessDate(ctx, env.Q, storeID, env.Now)
	if err != nil {
		return nil, err
	}
	// 第 0 项是 7 天前一天，只为取它的结束时刻作第一天的起点。
	bounds := make([]time.Time, summaryDays+1)
	for i := range bounds {
		bounds[i] = today.AddDate(0, 0, i-summaryDays)
	}
	deadlines, err := settings.BusinessDayDeadlines(ctx, env.Q, storeID, bounds)
	if err != nil {
		return nil, err
	}
	days := make([]pgtype.Date, summaryDays)
	starts := make([]pgtype.Timestamptz, summaryDays)
	ends := make([]pgtype.Timestamptz, summaryDays)
	for i := range summaryDays {
		days[i] = pgtype.Date{Time: bounds[i+1], Valid: true}
		starts[i] = pgtype.Timestamptz{Time: deadlines[i], Valid: true}
		ends[i] = pgtype.Timestamptz{Time: deadlines[i+1], Valid: true}
	}
	rows, err := env.Q.AIUsageByDay(ctx, dbgen.AIUsageByDayParams{StoreID: storeID, Days: days, Starts: starts, Ends: ends})
	if err != nil {
		return nil, err
	}

	perDay := map[string]*accumulator{}
	perDayKind := map[string]map[string]*accumulator{}
	var total accumulator
	totalKind := map[string]*accumulator{}
	for _, row := range rows {
		day := row.Day.Time.Format(settings.DateLayout)
		if perDay[day] == nil {
			perDay[day] = &accumulator{}
			perDayKind[day] = map[string]*accumulator{}
		}
		if perDayKind[day][row.RunKind] == nil {
			perDayKind[day][row.RunKind] = &accumulator{}
		}
		if totalKind[row.RunKind] == nil {
			totalKind[row.RunKind] = &accumulator{}
		}
		perDay[day].add(row, prices)
		perDayKind[day][row.RunKind].add(row, prices)
		total.add(row, prices)
		totalKind[row.RunKind].add(row, prices)
	}

	out := &UsageSummary{Days: make([]UsageDayFigures, 0, summaryDays), Total: total.figures(), ByRunKind: kindFigures(totalKind)}
	for i := summaryDays - 1; i >= 0; i-- {
		day := bounds[i+1].Format(settings.DateLayout)
		acc := perDay[day]
		if acc == nil {
			acc = &accumulator{}
		}
		out.Days = append(out.Days, UsageDayFigures{Day: day, UsageFigures: acc.figures(), ByRunKind: kindFigures(perDayKind[day])})
	}
	return out, nil
}

func kindFigures(byKind map[string]*accumulator) []UsageKindFigures {
	kinds := make([]string, 0, len(byKind))
	for kind := range byKind {
		kinds = append(kinds, kind)
	}
	sort.Strings(kinds)
	out := make([]UsageKindFigures, 0, len(kinds))
	for _, kind := range kinds {
		out = append(out, UsageKindFigures{RunKind: kind, UsageFigures: byKind[kind].figures()})
	}
	return out
}

// SessionFigures 把按会话和模型分组的用量行合成每个会话的 UsageFigures（口径同用量汇总）；没有调用的会话不在结果里。
func SessionFigures(rows []dbgen.AIUsageBySessionsRow, prices Prices) map[uuid.UUID]UsageFigures {
	accs := map[uuid.UUID]*accumulator{}
	for _, row := range rows {
		acc := accs[row.SessionID]
		if acc == nil {
			acc = &accumulator{}
			accs[row.SessionID] = acc
		}
		acc.addGroup(row.Model, row.Calls, row.Failures, row.InputKnownCalls+row.OutputKnownCalls,
			Tokens{Input: row.InputTokens, Cached: row.CachedInputTokens, Output: row.OutputTokens}, prices)
	}
	out := make(map[uuid.UUID]UsageFigures, len(accs))
	for id, acc := range accs {
		out[id] = acc.figures()
	}
	return out
}
