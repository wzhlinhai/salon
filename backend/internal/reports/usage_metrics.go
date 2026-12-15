package reports

import (
	"context"
	"math"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/perm"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// UsageMetricsInput 是按营业日范围查看使用指标的参数。
type UsageMetricsInput struct {
	From string `json:"from" format:"date"`
	To   string `json:"to" format:"date"`
}

// DraftOutcomeCounts 是一组草稿按结果的数量：直接确认、改过再确认、拒绝、过期，以及还在等人确认的。
type DraftOutcomeCounts struct {
	Confirmed         int64 `json:"confirmed" doc:"直接确认"`
	ConfirmedModified int64 `json:"confirmed_modified" doc:"改过参数再确认"`
	Rejected          int64 `json:"rejected" doc:"被拒绝"`
	Expired           int64 `json:"expired" doc:"过期没人处理；到了期限但还没落库的待确认草稿也算"`
	Pending           int64 `json:"pending" doc:"还在等人确认，没到期限"`
	Total             int64 `json:"total" doc:"以上五项之和"`
}

// DraftOutcomeRow 是一种操作的草稿结果。
type DraftOutcomeRow struct {
	Operation string `json:"operation" doc:"草稿要执行的操作名；草稿组为 compose_draft"`
	Title     string `json:"title" doc:"要办的事的中文说明"`
	DraftOutcomeCounts
}

// DraftOutcomes 是范围内起草的草稿按操作分组的结果，operation 升序；total 是各行相加。
type DraftOutcomes struct {
	Rows  []DraftOutcomeRow  `json:"rows"`
	Total DraftOutcomeCounts `json:"total"`
}

// CheckoutDurationDay 是一个结账营业日的开单到结账用时，单位秒。
type CheckoutDurationDay struct {
	Day           string `json:"day" format:"date"`
	Orders        int64  `json:"orders" doc:"当天结账的单数（不含补录单和撤单）"`
	MedianSeconds *int64 `json:"median_seconds" nullable:"true" doc:"开单到结账用时的中位数，秒；当天没有单时为空"`
	P90Seconds    *int64 `json:"p90_seconds" nullable:"true" doc:"开单到结账用时的第 90 百分位，秒；当天没有单时为空"`
}

// CheckoutDurations 是开单到结账的用时：days 是范围内每个营业日一行（没有单的日子单数为 0），total 是整个范围合在一起。
type CheckoutDurations struct {
	Days  []CheckoutDurationDay `json:"days"`
	Total CheckoutDurationTotal `json:"total"`
}

// CheckoutDurationTotal 是整个范围的开单到结账用时，单位秒。
type CheckoutDurationTotal struct {
	Orders        int64  `json:"orders" doc:"范围内结账的单数（不含补录单和撤单）"`
	MedianSeconds *int64 `json:"median_seconds" nullable:"true" doc:"中位数，秒；没有单时为空"`
	P90Seconds    *int64 `json:"p90_seconds" nullable:"true" doc:"第 90 百分位，秒；没有单时为空"`
}

// ChatLatency 是员工对话每次提问（一次运行）的延迟和模型调用次数；延迟单位毫秒，只统计成功的运行。
type ChatLatency struct {
	Turns              int64  `json:"turns" doc:"运行次数，含失败"`
	Failures           int64  `json:"failures" doc:"失败的运行次数"`
	FirstReplyMedianMs *int64 `json:"first_reply_median_ms" nullable:"true" doc:"首个回复时间的中位数，毫秒：从运行开始到第一段回复文字交出；模型不流式时等于总时长"`
	FirstReplyP90Ms    *int64 `json:"first_reply_p90_ms" nullable:"true" doc:"首个回复时间的第 90 百分位，毫秒"`
	TotalMedianMs      *int64 `json:"total_median_ms" nullable:"true" doc:"整次运行总时长的中位数，毫秒"`
	TotalP90Ms         *int64 `json:"total_p90_ms" nullable:"true" doc:"整次运行总时长的第 90 百分位，毫秒"`
	ModelCalls         int64  `json:"model_calls" doc:"这些运行里的模型调用次数合计，含失败的运行"`
	ModelCallsMedian   *int64 `json:"model_calls_median" nullable:"true" doc:"每次成功运行的模型调用次数的中位数"`
}

// ModelUsageFigures 是一组模型调用的次数和 token。token 合计只含服务商返回了用量的调用。
type ModelUsageFigures struct {
	Calls             int64 `json:"calls" doc:"调用次数，含失败和没返回用量的调用"`
	Failures          int64 `json:"failures" doc:"失败的调用次数"`
	InputTokens       int64 `json:"input_tokens" doc:"输入 token 合计，含缓存命中的部分"`
	CachedInputTokens int64 `json:"cached_input_tokens" doc:"缓存命中的输入 token 合计"`
	OutputTokens      int64 `json:"output_tokens" doc:"输出 token 合计"`
}

// ModelUsageKind 是一种运行的模型调用用量。
type ModelUsageKind struct {
	RunKind string `json:"run_kind" enum:"chat,store,staff,digest,classifier,compaction,memory,delegate,online_eval"`
	ModelUsageFigures
}

// ModelUsage 是范围内所有模型调用（各种运行）的用量：total 是合计，by_run_kind 按运行种类升序。
type ModelUsage struct {
	Total     ModelUsageFigures `json:"total"`
	ByRunKind []ModelUsageKind  `json:"by_run_kind"`
}

// AIMetrics 是 AI 的延迟和用量：chat 是员工对话，model_usage 是全部模型调用。
type AIMetrics struct {
	Chat       ChatLatency `json:"chat"`
	ModelUsage ModelUsage  `json:"model_usage"`
}

// UsageMetrics 是使用指标：草稿结果、开单到结账用时、AI 延迟和用量。
type UsageMetrics struct {
	From              string            `json:"from" format:"date"`
	To                string            `json:"to" format:"date"`
	Drafts            DraftOutcomes     `json:"drafts"`
	CheckoutDurations CheckoutDurations `json:"checkout_durations"`
	AI                AIMetrics         `json:"ai"`
}

// getUsageMetrics 返回读使用指标的处理函数；r 用来按操作名查中文说明。
func getUsageMetrics(r *ops.Registry) func(context.Context, ops.Env, *UsageMetricsInput) (*UsageMetrics, error) {
	return func(ctx context.Context, env ops.Env, in *UsageMetricsInput) (*UsageMetrics, error) {
		return usageMetrics(ctx, env, in, r)
	}
}

func usageMetrics(ctx context.Context, env ops.Env, in *UsageMetricsInput, r *ops.Registry) (*UsageMetrics, error) {
	q, err := dateRange(env.Caller, perm.ReportView, in.From, in.To)
	if err != nil {
		return nil, err
	}
	storeID := env.Caller.StoreID
	out := &UsageMetrics{From: in.From, To: in.To}

	if out.Drafts, err = draftOutcomes(ctx, env, r, q.From, q.To); err != nil {
		return nil, err
	}
	if out.CheckoutDurations, err = checkoutDurations(ctx, env, q.From, q.To); err != nil {
		return nil, err
	}

	// 营业日 D 覆盖 D-1 的结束时刻到 D 的结束时刻（不含）；范围就是第一天的起点到最后一天的终点。
	bounds, err := settings.BusinessDayDeadlines(ctx, env.Q, storeID, []time.Time{q.From.AddDate(0, 0, -1), q.To})
	if err != nil {
		return nil, err
	}
	starts, ends := pgtype.Timestamptz{Time: bounds[0], Valid: true}, pgtype.Timestamptz{Time: bounds[1], Valid: true}
	turns, err := env.Q.UsageChatTurns(ctx, dbgen.UsageChatTurnsParams{StoreID: storeID, Starts: starts, Ends: ends})
	if err != nil {
		return nil, err
	}
	out.AI.Chat = chatLatency(turns)
	calls, err := env.Q.UsageModelCallsByKind(ctx, dbgen.UsageModelCallsByKindParams{StoreID: storeID, Starts: starts, Ends: ends})
	if err != nil {
		return nil, err
	}
	out.AI.ModelUsage = modelUsage(calls)
	return out, nil
}

// draftTitle 是草稿操作的中文说明：草稿组写死，操作取注册时的说明，找不到用操作名。
func draftTitle(r *ops.Registry, operation string) string {
	if operation == ops.ComposeDraft {
		return "一组事一起办"
	}
	if summary := r.OperationSummary(operation); summary != "" {
		return summary
	}
	return operation
}

func draftOutcomes(ctx context.Context, env ops.Env, r *ops.Registry, from, to time.Time) (DraftOutcomes, error) {
	rows, err := env.Q.UsageDraftOutcomes(ctx, dbgen.UsageDraftOutcomesParams{
		Now: pgtype.Timestamptz{Time: env.Now, Valid: true}, StoreID: env.Caller.StoreID, DateFrom: pgDate(from), DateTo: pgDate(to),
	})
	if err != nil {
		return DraftOutcomes{}, err
	}
	out := DraftOutcomes{Rows: make([]DraftOutcomeRow, 0, len(rows))}
	for _, row := range rows {
		counts := DraftOutcomeCounts{
			Confirmed: row.Confirmed, ConfirmedModified: row.ConfirmedModified, Rejected: row.Rejected, Expired: row.Expired, Pending: row.Pending,
			Total: row.Confirmed + row.ConfirmedModified + row.Rejected + row.Expired + row.Pending,
		}
		out.Rows = append(out.Rows, DraftOutcomeRow{Operation: row.Operation, Title: draftTitle(r, row.Operation), DraftOutcomeCounts: counts})
		out.Total.Confirmed += counts.Confirmed
		out.Total.ConfirmedModified += counts.ConfirmedModified
		out.Total.Rejected += counts.Rejected
		out.Total.Expired += counts.Expired
		out.Total.Pending += counts.Pending
		out.Total.Total += counts.Total
	}
	return out, nil
}

func checkoutDurations(ctx context.Context, env ops.Env, from, to time.Time) (CheckoutDurations, error) {
	arg := dbgen.UsageCheckoutDurationsByDayParams{StoreID: env.Caller.StoreID, DateFrom: pgDate(from), DateTo: pgDate(to)}
	rows, err := env.Q.UsageCheckoutDurationsByDay(ctx, arg)
	if err != nil {
		return CheckoutDurations{}, err
	}
	byDay := make(map[string]dbgen.UsageCheckoutDurationsByDayRow, len(rows))
	for _, row := range rows {
		byDay[row.Day.Time.Format(settings.DateLayout)] = row
	}
	out := CheckoutDurations{Days: []CheckoutDurationDay{}}
	for day := from; !day.After(to); day = day.AddDate(0, 0, 1) {
		key := day.Format(settings.DateLayout)
		row, ok := byDay[key]
		if !ok {
			out.Days = append(out.Days, CheckoutDurationDay{Day: key})
			continue
		}
		out.Days = append(out.Days, CheckoutDurationDay{Day: key, Orders: row.Orders, MedianSeconds: rounded(row.MedianSeconds), P90Seconds: rounded(row.P90Seconds)})
	}
	total, err := env.Q.UsageCheckoutDurationsTotal(ctx, dbgen.UsageCheckoutDurationsTotalParams(arg))
	if err != nil {
		return CheckoutDurations{}, err
	}
	out.Total = CheckoutDurationTotal{Orders: total.Orders}
	if total.Orders > 0 {
		out.Total.MedianSeconds, out.Total.P90Seconds = rounded(total.MedianSeconds), rounded(total.P90Seconds)
	}
	return out, nil
}

func chatLatency(row dbgen.UsageChatTurnsRow) ChatLatency {
	out := ChatLatency{Turns: row.Turns, Failures: row.Failures, ModelCalls: row.ModelCalls}
	if row.FirstReplyTurns > 0 {
		out.FirstReplyMedianMs, out.FirstReplyP90Ms = rounded(row.FirstReplyMedianMs), rounded(row.FirstReplyP90Ms)
	}
	if row.OkTurns > 0 {
		out.TotalMedianMs, out.TotalP90Ms = rounded(row.TotalMedianMs), rounded(row.TotalP90Ms)
		out.ModelCallsMedian = rounded(row.ModelCallsMedian)
	}
	return out
}

func modelUsage(rows []dbgen.UsageModelCallsByKindRow) ModelUsage {
	out := ModelUsage{ByRunKind: make([]ModelUsageKind, 0, len(rows))}
	for _, row := range rows {
		figures := ModelUsageFigures{Calls: row.Calls, Failures: row.Failures, InputTokens: row.InputTokens, CachedInputTokens: row.CachedInputTokens, OutputTokens: row.OutputTokens}
		out.ByRunKind = append(out.ByRunKind, ModelUsageKind{RunKind: row.RunKind, ModelUsageFigures: figures})
		out.Total.Calls += figures.Calls
		out.Total.Failures += figures.Failures
		out.Total.InputTokens += figures.InputTokens
		out.Total.CachedInputTokens += figures.CachedInputTokens
		out.Total.OutputTokens += figures.OutputTokens
	}
	return out
}

// rounded 把百分位数四舍五入成整数。
func rounded(value float64) *int64 {
	n := int64(math.Round(value))
	return &n
}
