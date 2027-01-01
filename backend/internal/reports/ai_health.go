package reports

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wzhlinhai/salon/backend/internal/aiusage"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

const (
	defaultAIHealthDays = 7
	minAIHealthDays     = 1
	maxAIHealthDays     = 90
	maxAIHealthTools    = 20
)

var (
	safeAlertToolName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.:-]{0,63}$`)
	alertDigitRun     = regexp.MustCompile(`\d{7,}`)
)

// AIHealthMetricsInput 是查看门店 AI 健康指标的查询参数。
type AIHealthMetricsInput struct {
	Days *int `json:"days,omitempty" doc:"统计最近多少个营业日（默认 7，范围 1 到 90）"`
}

// AIHealthExecution 是统计期内的对话、草稿结果和低风险直接执行指标。
type AIHealthExecution struct {
	ChatTurns               int64 `json:"chat_turns" doc:"员工对话运行轮数"`
	DraftsTotal             int64 `json:"drafts_total" doc:"起草草稿总数"`
	DraftsConfirmed         int64 `json:"drafts_confirmed" doc:"直接确认草稿数"`
	DraftsConfirmedModified int64 `json:"drafts_confirmed_modified" doc:"修改参数后确认草稿数"`
	DraftsRejected          int64 `json:"drafts_rejected" doc:"被拒绝草稿数"`
	DraftsExpired           int64 `json:"drafts_expired" doc:"已过期草稿数"`
	DirectActions           int64 `json:"direct_actions" doc:"低风险直接执行次数"`
	DirectUndone            int64 `json:"direct_undone" doc:"低风险直接执行后被撤回次数"`

	ByOperation []AIHealthOperation `json:"by_operation" nullable:"false" doc:"按操作分列的草稿结果与直接执行次数，只列有数的操作，按总次数从多到少、同数按操作名排；各列合计等于上面的总数"`
}

// AIHealthOperation 是一个操作在统计期内的草稿结果与直接执行次数，口径同 AIHealthExecution 的总数。
type AIHealthOperation struct {
	Operation         string `json:"operation" doc:"操作名"`
	Confirmed         int64  `json:"confirmed" doc:"直接确认草稿数"`
	ConfirmedModified int64  `json:"confirmed_modified" doc:"修改参数后确认草稿数"`
	Rejected          int64  `json:"rejected" doc:"被拒绝草稿数"`
	Expired           int64  `json:"expired" doc:"已过期草稿数"`
	Pending           int64  `json:"pending" doc:"待处理草稿数"`
	Direct            int64  `json:"direct" doc:"低风险直接执行次数"`
	Undone            int64  `json:"undone" doc:"直接执行后被撤回次数（包含在 direct 里）"`
}

// total 是这个操作的总次数（草稿加直接执行；撤回的已算在直接执行里）。
func (o AIHealthOperation) total() int64 {
	return o.Confirmed + o.ConfirmedModified + o.Rejected + o.Expired + o.Pending + o.Direct
}

// AIHealthSlotfill 是统计期内填槽位工具的结果分布与一次命中率。
// 只数 AI 自己调的 fill_*，不数员工点选卡片后提交的 submit_fill（口径见查询 AISlotfillOutcomeSummary，告警同一口径）。
type AIHealthSlotfill struct {
	Total       int64   `json:"total" doc:"AI 调用 fill_* 填槽位工具的次数（不含员工点选卡片后提交的 submit_fill，本组其余各项同此口径）"`
	Direct      int64   `json:"direct" doc:"直接执行次数"`
	Draft       int64   `json:"draft" doc:"一次生成草稿次数"`
	Choice      int64   `json:"choice" doc:"返回点选卡片次数"`
	Missing     int64   `json:"missing" doc:"缺必填槽位次数"`
	Conflict    int64   `json:"conflict" doc:"冲突次数"`
	Error       int64   `json:"error" doc:"出错次数"`
	OneShotRate float64 `json:"one_shot_rate" doc:"一次命中率（(direct + draft) / total，total 为 0 时为 0）"`
}

// AIHealthTool 是一种 AI 工具在统计期内的调用、成功/错误数、延迟分位与错误分布。
type AIHealthTool struct {
	ToolName   string           `json:"tool_name" doc:"工具名称"`
	Calls      int64            `json:"calls" doc:"总调用次数"`
	OKCount    int64            `json:"ok_count" doc:"成功次数"`
	ErrorCount int64            `json:"error_count" doc:"失败次数"`
	P50Ms      int64            `json:"p50_ms" doc:"耗时中位数（毫秒）"`
	P95Ms      int64            `json:"p95_ms" doc:"耗时 p95（毫秒）"`
	ErrorKinds map[string]int64 `json:"error_kinds" doc:"按错误类型分组的失败次数"`
}

// AIHealthProactive 是门店主动引擎（storeai）在统计期内的事件、运行、提醒与积压指标。
type AIHealthProactive struct {
	EventsTotal      int64 `json:"events_total" doc:"统计期内非对话主动事件总数"`
	RunsSucceeded    int64 `json:"runs_succeeded" doc:"主动运行成功次数"`
	RunsFailed       int64 `json:"runs_failed" doc:"主动运行失败或超时次数"`
	RemindersSent    int64 `json:"reminders_sent" doc:"已发出提醒数"`
	RemindersActed   int64 `json:"reminders_acted" doc:"已读提醒数"`
	BacklogPending   int64 `json:"backlog_pending" doc:"当前积压的待处理事件数"`
	DeadLetterFailed int64 `json:"dead_letter_failed" doc:"统计期内终态失败（死信）事件数"`
}

// AIHealthLatencyAndCost 是统计期内的对话延迟分位、模型 token、缓存命中率、估算费用与今日预算占比。
type AIHealthLatencyAndCost struct {
	FirstReplyP50Ms    int64   `json:"first_reply_p50_ms" doc:"首字回复耗时 p50（毫秒）"`
	FirstReplyP90Ms    int64   `json:"first_reply_p90_ms" doc:"首字回复耗时 p90（毫秒）"`
	FirstReplyP95Ms    int64   `json:"first_reply_p95_ms" doc:"首字回复耗时 p95（毫秒）"`
	TotalP50Ms         int64   `json:"total_p50_ms" doc:"整轮回复耗时 p50（毫秒）"`
	TotalP95Ms         int64   `json:"total_p95_ms" doc:"整轮回复耗时 p95（毫秒）"`
	InputTokens        int64   `json:"input_tokens" doc:"输入 token 总量（含缓存命中）"`
	CacheHitTokens     int64   `json:"cache_hit_tokens" doc:"缓存命中 token 总量"`
	OutputTokens       int64   `json:"output_tokens" doc:"输出 token 总量"`
	CacheHitRate       float64 `json:"cache_hit_rate" doc:"缓存命中率（cache_hit_tokens / input_tokens）"`
	EstimatedCostYuan  float64 `json:"estimated_cost_yuan" doc:"统计期内估算模型费用（元）"`
	DailyBudgetUsedPct float64 `json:"daily_budget_used_pct" doc:"当前营业日已用预算百分比（未设上限时为 0）"`
}

// AIHealthAlert 是当前仍处于触发状态的零隐私 AI 指标告警。
type AIHealthAlert struct {
	Kind        string    `json:"kind" doc:"告警指标类型"`
	TriggeredAt time.Time `json:"triggered_at" doc:"触发时刻"`
	Detail      string    `json:"detail" doc:"零隐私中文说明"`
}

// AIHealthOnlineQualityDay 是单个营业日的在线抽样质量与上下文健康趋势。
type AIHealthOnlineQualityDay struct {
	Date                     string   `json:"date" format:"date" doc:"营业日"`
	SampledTurns             int64    `json:"sampled_turns" doc:"抽样轮次数"`
	JudgedTurns              int64    `json:"judged_turns" doc:"完成质量评分轮次数"`
	AvgFaithfulness          *float64 `json:"avg_faithfulness" doc:"平均忠实度（0 到 1，无评分时为空）"`
	AvgRelevancy             *float64 `json:"avg_relevancy" doc:"平均相关性（0 到 1，无评分时为空）"`
	LoopRate                 float64  `json:"loop_rate" doc:"工具重复循环率（0 到 1）"`
	AvgContextUtilizationPct float64  `json:"avg_context_utilization_pct" doc:"平均上下文占用率（0 到 100）"`
}

// AIHealthOnlineQuality 是统计期内的在线抽样质量评分、循环检测与上下文占用汇总。
type AIHealthOnlineQuality struct {
	SampledTurns             int64                      `json:"sampled_turns" doc:"统计期内抽样轮次数"`
	JudgedTurns              int64                      `json:"judged_turns" doc:"统计期内完成质量评分轮次数"`
	AvgFaithfulness          *float64                   `json:"avg_faithfulness" doc:"统计期内平均忠实度（0 到 1，无评分时为空）"`
	AvgRelevancy             *float64                   `json:"avg_relevancy" doc:"统计期内平均相关性（0 到 1，无评分时为空）"`
	LoopRate                 float64                    `json:"loop_rate" doc:"统计期内工具重复循环率（0 到 1）"`
	AvgContextUtilizationPct float64                    `json:"avg_context_utilization_pct" doc:"统计期内平均上下文占用率（0 到 100）"`
	DailyTrend               []AIHealthOnlineQualityDay `json:"daily_trend" doc:"按营业日升序汇总的在线质量趋势"`
}

// AIHealthMetrics 是门店 AI 健康看板的完整 KPI 汇总。
type AIHealthMetrics struct {
	Days           int                    `json:"days" doc:"统计营业日数"`
	From           string                 `json:"from" format:"date" doc:"开始营业日"`
	To             string                 `json:"to" format:"date" doc:"结束营业日"`
	Execution      AIHealthExecution      `json:"execution"`
	Slotfill       AIHealthSlotfill       `json:"slotfill"`
	Tools          []AIHealthTool         `json:"tools"`
	Proactive      AIHealthProactive      `json:"proactive"`
	LatencyAndCost AIHealthLatencyAndCost `json:"latency_and_cost"`
	OnlineQuality  AIHealthOnlineQuality  `json:"online_quality"`
	ActiveAlerts   []AIHealthAlert        `json:"active_alerts"`
}

// getAIHealthMetrics 返回读取门店 AI 健康指标的处理函数。
func getAIHealthMetrics(pool *pgxpool.Pool, prices aiusage.Prices) func(context.Context, ops.Env, *AIHealthMetricsInput) (*AIHealthMetrics, error) {
	return func(ctx context.Context, env ops.Env, in *AIHealthMetricsInput) (*AIHealthMetrics, error) {
		return aiHealthMetrics(ctx, env, in, pool, prices)
	}
}

func aiHealthMetrics(ctx context.Context, env ops.Env, in *AIHealthMetricsInput, pool *pgxpool.Pool, prices aiusage.Prices) (*AIHealthMetrics, error) {
	days := defaultAIHealthDays
	if in != nil && in.Days != nil {
		days = *in.Days
	}
	if days < minAIHealthDays || days > maxAIHealthDays {
		return nil, ops.Rule("统计天数必须在 1 到 90 天之间")
	}

	storeID := env.Caller.StoreID
	today, rules, err := settings.CurrentRules(ctx, env.Q, storeID, env.Now)
	if err != nil {
		return nil, err
	}
	fromDay := today.AddDate(0, 0, -(days - 1))

	deadlines, err := settings.BusinessDayDeadlines(ctx, env.Q, storeID, []time.Time{
		fromDay.AddDate(0, 0, -1),
		today.AddDate(0, 0, -1),
		today,
	})
	if err != nil {
		return nil, err
	}
	rangeStart, todayStart, rangeEnd := deadlines[0], deadlines[1], deadlines[2]
	startsTS := pgtype.Timestamptz{Time: rangeStart, Valid: true}
	endsTS := pgtype.Timestamptz{Time: rangeEnd, Valid: true}

	out := &AIHealthMetrics{
		Days:          days,
		From:          fromDay.Format(settings.DateLayout),
		To:            today.Format(settings.DateLayout),
		Tools:         []AIHealthTool{},
		OnlineQuality: AIHealthOnlineQuality{DailyTrend: []AIHealthOnlineQualityDay{}},
		ActiveAlerts:  []AIHealthAlert{},
	}
	byOperation := map[string]*AIHealthOperation{}
	operation := func(name string) *AIHealthOperation {
		o, ok := byOperation[name]
		if !ok {
			o = &AIHealthOperation{Operation: name}
			byOperation[name] = o
		}
		return o
	}

	// 1. 草稿统计
	draftRows, err := env.Q.UsageDraftOutcomes(ctx, dbgen.UsageDraftOutcomesParams{
		Now:      pgtype.Timestamptz{Time: env.Now, Valid: true},
		StoreID:  storeID,
		DateFrom: pgDate(fromDay),
		DateTo:   pgDate(today),
	})
	if err != nil {
		return nil, err
	}
	for _, row := range draftRows {
		out.Execution.DraftsConfirmed += row.Confirmed
		out.Execution.DraftsConfirmedModified += row.ConfirmedModified
		out.Execution.DraftsRejected += row.Rejected
		out.Execution.DraftsExpired += row.Expired
		out.Execution.DraftsTotal += row.Confirmed + row.ConfirmedModified + row.Rejected + row.Expired + row.Pending
		o := operation(row.Operation)
		o.Confirmed, o.ConfirmedModified, o.Rejected, o.Expired, o.Pending =
			row.Confirmed, row.ConfirmedModified, row.Rejected, row.Expired, row.Pending
	}

	// 2. 填槽位汇总
	slotfillRows, err := env.Q.AISlotfillOutcomeSummary(ctx, dbgen.AISlotfillOutcomeSummaryParams{
		StoreID: storeID,
		Since:   startsTS,
		Until:   endsTS,
	})
	if err != nil {
		return nil, err
	}
	for _, row := range slotfillRows {
		out.Slotfill.Total += row.Calls
		out.Slotfill.Direct += row.DirectCount
		out.Slotfill.Draft += row.DraftCount
		out.Slotfill.Choice += row.ChoiceCount
		out.Slotfill.Missing += row.MissingCount
		out.Slotfill.Conflict += row.ConflictCount
		out.Slotfill.Error += row.ErrorCount
	}
	if out.Slotfill.Total > 0 {
		out.Slotfill.OneShotRate = float64(out.Slotfill.Direct+out.Slotfill.Draft) / float64(out.Slotfill.Total)
	}

	// 3. 工具健康汇总（按调用次数降序取前 20）
	toolRows, err := env.Q.AIToolCallSummaryByTool(ctx, dbgen.AIToolCallSummaryByToolParams{
		StoreID: storeID,
		Since:   startsTS,
		Until:   endsTS,
	})
	if err != nil {
		return nil, err
	}
	if len(toolRows) > maxAIHealthTools {
		toolRows = toolRows[:maxAIHealthTools]
	}
	out.Tools = make([]AIHealthTool, 0, len(toolRows))
	for _, row := range toolRows {
		errKinds := map[string]int64{}
		for _, pair := range []struct {
			key string
			n   int64
		}{
			{"rule", row.RuleErrors}, {"validation", row.ValidationErrors},
			{"permission", row.PermissionErrors}, {"timeout", row.TimeoutErrors}, {"internal", row.InternalErrors},
		} {
			if pair.n > 0 {
				errKinds[pair.key] = pair.n
			}
		}
		out.Tools = append(out.Tools, AIHealthTool{
			ToolName:   row.ToolName,
			Calls:      row.Calls,
			OKCount:    row.OkCalls,
			ErrorCount: row.ErrorCalls,
			P50Ms:      int64(math.Round(row.P50LatencyMs)),
			P95Ms:      int64(math.Round(row.P95LatencyMs)),
			ErrorKinds: errKinds,
		})
	}

	// 4. 对话轮数与 p50/p90 延迟
	turns, err := env.Q.UsageChatTurns(ctx, dbgen.UsageChatTurnsParams{
		StoreID: storeID,
		Starts:  startsTS,
		Ends:    endsTS,
	})
	if err != nil {
		return nil, err
	}
	out.Execution.ChatTurns = turns.Turns
	if turns.FirstReplyTurns > 0 {
		out.LatencyAndCost.FirstReplyP50Ms = int64(math.Round(turns.FirstReplyMedianMs))
		out.LatencyAndCost.FirstReplyP90Ms = int64(math.Round(turns.FirstReplyP90Ms))
	}
	if turns.OkTurns > 0 {
		out.LatencyAndCost.TotalP50Ms = int64(math.Round(turns.TotalMedianMs))
	}

	// 5. 模型用量、缓存命中率与估算费用
	modelRows, err := env.Q.AIUsageByModelBetween(ctx, dbgen.AIUsageByModelBetweenParams{
		StoreID: storeID,
		Starts:  startsTS,
		Ends:    endsTS,
	})
	if err != nil {
		return nil, err
	}
	rangeCost := sumModelUsageCost(modelRows, prices, &out.LatencyAndCost)
	if out.LatencyAndCost.InputTokens > 0 {
		cached := min(out.LatencyAndCost.CacheHitTokens, out.LatencyAndCost.InputTokens)
		out.LatencyAndCost.CacheHitRate = float64(cached) / float64(out.LatencyAndCost.InputTokens)
	}
	out.LatencyAndCost.EstimatedCostYuan = costUnitsToYuan(rangeCost)

	if limitYuan := rules.AIDailyCostLimitYuan(); limitYuan > 0 {
		todayCost := rangeCost
		if days != 1 {
			todayRows, err := env.Q.AIUsageByModelBetween(ctx, dbgen.AIUsageByModelBetweenParams{
				StoreID: storeID,
				Starts:  pgtype.Timestamptz{Time: todayStart, Valid: true},
				Ends:    endsTS,
			})
			if err != nil {
				return nil, err
			}
			todayCost = sumModelUsageCost(todayRows, prices, nil)
		}
		limitCost := float64(int64(limitYuan) * 100 * aiusage.CostPerCent)
		if limitCost > 0 {
			out.LatencyAndCost.DailyBudgetUsedPct = math.Round((float64(todayCost)/limitCost)*10000) / 100
		}
	}

	// 6. 当前活跃告警（零隐私）
	alertStates, err := env.Q.ListAlertStates(ctx, storeID)
	if err != nil {
		return nil, err
	}
	for _, st := range alertStates {
		if !st.Active {
			continue
		}
		out.ActiveAlerts = append(out.ActiveAlerts, AIHealthAlert{
			Kind:        st.Metric,
			TriggeredAt: st.ChangedAt.Time,
			Detail:      alertHealthDetail(st.Metric, st.Episode),
		})
	}

	// 6b. 在线抽样质量与上下文健康汇总及每日趋势（固定 2 条聚合查询，查询数不随样本数或天数增长）
	onlineSummary, err := env.Q.AIOnlineEvalSummary(ctx, dbgen.AIOnlineEvalSummaryParams{
		StoreID:  storeID,
		DateFrom: pgDate(fromDay),
		DateTo:   pgDate(today),
	})
	if err != nil {
		return nil, err
	}
	out.OnlineQuality.SampledTurns, out.OnlineQuality.JudgedTurns = onlineSummary.SampledTurns, onlineSummary.JudgedTurns
	out.OnlineQuality.LoopRate, out.OnlineQuality.AvgContextUtilizationPct, out.OnlineQuality.AvgFaithfulness, out.OnlineQuality.AvgRelevancy =
		computeOnlineQualityMetrics(onlineSummary.SampledTurns, onlineSummary.JudgedTurns, onlineSummary.LoopTurns, onlineSummary.AvgContextUtilizationPct, onlineSummary.AvgFaithfulness, onlineSummary.AvgRelevancy)
	trendRows, err := env.Q.AIOnlineEvalDailyTrend(ctx, dbgen.AIOnlineEvalDailyTrendParams{
		StoreID:  storeID,
		DateFrom: pgDate(fromDay),
		DateTo:   pgDate(today),
	})
	if err != nil {
		return nil, err
	}
	out.OnlineQuality.DailyTrend = make([]AIHealthOnlineQualityDay, 0, len(trendRows))
	for _, row := range trendRows {
		loopRate, avgCtx, faith, rel := computeOnlineQualityMetrics(row.SampledTurns, row.JudgedTurns, row.LoopTurns, row.AvgContextUtilizationPct, row.AvgFaithfulness, row.AvgRelevancy)
		out.OnlineQuality.DailyTrend = append(out.OnlineQuality.DailyTrend, AIHealthOnlineQualityDay{
			Date:                     row.BusinessDate.Time.Format(settings.DateLayout),
			SampledTurns:             row.SampledTurns,
			JudgedTurns:              row.JudgedTurns,
			AvgFaithfulness:          faith,
			AvgRelevancy:             rel,
			LoopRate:                 loopRate,
			AvgContextUtilizationPct: avgCtx,
		})
	}

	// 7. 补充只读租户隔离聚合（direct_actions、chat p95、proactive 漏斗）
	if pool != nil {
		extra, err := queryAIHealthExtra(ctx, pool, env.Caller.TenantID, storeID, rangeStart, rangeEnd)
		if err != nil {
			return nil, err
		}
		for _, row := range extra.direct {
			out.Execution.DirectActions += row.Direct
			out.Execution.DirectUndone += row.Undone
			o := operation(row.Operation)
			o.Direct, o.Undone = row.Direct, row.Undone
		}
		if extra.firstReplyTurns > 0 {
			out.LatencyAndCost.FirstReplyP95Ms = int64(math.Round(extra.firstReplyP95Ms))
		}
		if extra.okTurns > 0 {
			out.LatencyAndCost.TotalP95Ms = int64(math.Round(extra.totalP95Ms))
		}
		out.Proactive = extra.proactive
	}

	out.Execution.ByOperation = make([]AIHealthOperation, 0, len(byOperation))
	for _, o := range byOperation {
		out.Execution.ByOperation = append(out.Execution.ByOperation, *o)
	}
	slices.SortFunc(out.Execution.ByOperation, func(a, b AIHealthOperation) int {
		return cmp.Or(cmp.Compare(b.total(), a.total()), strings.Compare(a.Operation, b.Operation))
	})

	return out, nil
}

type aiHealthDirect struct {
	Operation string
	Direct    int64
	Undone    int64
}

type aiHealthExtra struct {
	direct          []aiHealthDirect
	firstReplyTurns int64
	okTurns         int64
	firstReplyP95Ms float64
	totalP95Ms      float64
	proactive       AIHealthProactive
}

// queryAIHealthExtra 在严格租户隔离的只读事务（salon_app + app.tenant_id）内读取补充聚合指标。
func queryAIHealthExtra(ctx context.Context, pool *pgxpool.Pool, tenantID, storeID uuid.UUID, start, end time.Time) (aiHealthExtra, error) {
	var out aiHealthExtra
	err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SET LOCAL ROLE salon_app"); err != nil {
			return fmt.Errorf("set role: %w", err)
		}
		if _, err := tx.Exec(ctx, "SELECT set_config('app.tenant_id', $1, true)", tenantID.String()); err != nil {
			return fmt.Errorf("set tenant: %w", err)
		}
		rows, err := tx.Query(ctx, `
			SELECT operation,
			       count(*)::bigint AS direct,
			       (count(*) FILTER (WHERE undone_at IS NOT NULL))::bigint AS undone
			FROM ai_direct_actions
			WHERE store_id = $1 AND executed_at >= $2 AND executed_at < $3
			GROUP BY operation`,
			storeID, start, end,
		)
		if err != nil {
			return err
		}
		if out.direct, err = pgx.CollectRows(rows, pgx.RowToStructByName[aiHealthDirect]); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `
			SELECT (count(*) FILTER (WHERE ok AND first_reply_ms IS NOT NULL))::bigint,
			       (count(*) FILTER (WHERE ok))::bigint,
			       COALESCE(percentile_cont(0.95) WITHIN GROUP (ORDER BY first_reply_ms) FILTER (WHERE ok AND first_reply_ms IS NOT NULL), 0)::float8,
			       COALESCE(percentile_cont(0.95) WITHIN GROUP (ORDER BY total_ms) FILTER (WHERE ok), 0)::float8
			FROM ai_chat_turns
			WHERE store_id = $1 AND started_at >= $2 AND started_at < $3`,
			storeID, start, end,
		).Scan(&out.firstReplyTurns, &out.okTurns, &out.firstReplyP95Ms, &out.totalP95Ms); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `
			SELECT (count(*) FILTER (WHERE created_at >= $2 AND created_at < $3
			                         AND subject_kind IS DISTINCT FROM 'ai_conversation'
			                         AND NOT (kind = 'periodic_due' AND payload ->> 'periodic_key' = 'ai_alert_check')))::bigint,
			       (count(*) FILTER (WHERE status = 'pending'))::bigint,
			       (count(*) FILTER (WHERE status = 'failed' AND created_at >= $2 AND created_at < $3
			                         AND NOT (kind = 'periodic_due' AND payload ->> 'periodic_key' = 'ai_alert_check')))::bigint
			FROM ai_inbox_events
			WHERE store_id = $1`,
			storeID, start, end,
		).Scan(&out.proactive.EventsTotal, &out.proactive.BacklogPending, &out.proactive.DeadLetterFailed); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `
			SELECT (count(*) FILTER (WHERE end_reason IN ('natural', 'wrap_up_time', 'wrap_up_loop', 'wrap_up_budget')))::bigint,
			       (count(*) FILTER (WHERE end_reason IN ('deadline', 'failed')))::bigint
			FROM ai_run_ends
			WHERE store_id = $1 AND ended_at >= $2 AND ended_at < $3`,
			storeID, start, end,
		).Scan(&out.proactive.RunsSucceeded, &out.proactive.RunsFailed); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `
			SELECT (count(*) FILTER (WHERE status = 'sent'))::bigint,
			       (count(*) FILTER (WHERE status = 'sent' AND read_at IS NOT NULL))::bigint
			FROM ai_outbox
			WHERE store_id = $1 AND COALESCE(sent_at, queued_at) >= $2 AND COALESCE(sent_at, queued_at) < $3`,
			storeID, start, end,
		).Scan(&out.proactive.RemindersSent, &out.proactive.RemindersActed); err != nil {
			return err
		}
		return nil
	})
	return out, err
}

func sumModelUsageCost(rows []dbgen.AIUsageByModelBetweenRow, prices aiusage.Prices, dst *AIHealthLatencyAndCost) int64 {
	var totalCost int64
	for _, row := range rows {
		if dst != nil {
			dst.InputTokens += row.InputTokens
			dst.CacheHitTokens += row.CachedInputTokens
			dst.OutputTokens += row.OutputTokens
		}
		if cost, ok := prices.Cost(row.Model, aiusage.Tokens{
			Input:  row.InputTokens,
			Cached: row.CachedInputTokens,
			Output: row.OutputTokens,
		}); ok {
			totalCost += cost
		}
	}
	return totalCost
}

func computeOnlineQualityMetrics(sampled, judged, loops int64, avgCtx, avgFaith, avgRel float64) (loopRate, ctxPct float64, faith, rel *float64) {
	if sampled > 0 {
		loopRate = round4(float64(loops) / float64(sampled))
		ctxPct = math.Round(avgCtx*100) / 100
	}
	if judged > 0 {
		f, r := round4(avgFaith), round4(avgRel)
		faith, rel = &f, &r
	}
	return loopRate, ctxPct, faith, rel
}

func round4(v float64) float64 {
	return math.Round(v*10000) / 10000
}

func costUnitsToYuan(cost int64) float64 {
	if cost <= 0 {
		return 0
	}
	// cost 单位为 1e-10 元；四舍五入到 4 位小数。
	return math.Round(float64(cost)/1e6) / 1e4
}

var alertHealthLabels = map[string]string{
	"spend_80":                 "今日 AI 花费达到预算 80%",
	"spend_100":                "今日 AI 花费达到每日上限",
	"failed_events":            "近 24 小时 AI 后台事件失败偏多",
	"retrying_events":          "存在连续失败待最后一次重试的 AI 事件",
	"draft_rejections":         "近 7 天 AI 草稿被拒绝比例偏高",
	"answer_latency":           "近 24 小时 AI 对话回复变慢",
	"memory_nightly_behind":    "AI 记忆夜间整理连续落后",
	"slotfill_hit_rate":        "近 24 小时填槽一次命中率低于 50%",
	"direct_action_undo":       "近 24 小时低风险直接执行撤回率偏高",
	"online_faithfulness_drop": "近 7 个营业日在线抽样平均忠实度低于 80%",
	"online_relevancy_drop":    "近 7 个营业日在线抽样平均相关性低于 80%",
	"online_loop_spike":        "近 7 个营业日在线抽样工具重复循环率超过 10%",
}

// alertHealthDetail 生成严格零隐私的中文告警说明（仅基于指标名与告警轮次，绝不带顾客或员工信息）。
func alertHealthDetail(metric string, episode int32) string {
	if label, ok := alertHealthLabels[metric]; ok {
		return fmt.Sprintf("%s（第 %d 次触发）", label, episode)
	}
	if tool, ok := strings.CutPrefix(metric, "tool_errors:"); ok {
		if !safeAlertToolName.MatchString(tool) || alertDigitRun.MatchString(tool) {
			tool = "unknown"
		}
		return fmt.Sprintf("工具 %s 近 24 小时报错率过高（第 %d 次触发）", tool, episode)
	}
	return fmt.Sprintf("AI 监控指标异常（第 %d 次触发）", episode)
}
