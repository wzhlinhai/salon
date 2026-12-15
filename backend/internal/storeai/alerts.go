package storeai

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/aibrowse"
	"github.com/wzhlinhai/salon/backend/internal/aiusage"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// AIAlertCheck 是 AI 关键指标告警检查（工单 #638）的周期定时器 key，也是事件载荷里的 periodic_key。
const AIAlertCheck = "ai_alert_check"

// SubjectAIAlertCheck 是告警检查事件的对象类别，对象编号是门店编号：每个门店的检查固定落在同一个会话里，
// 每小时一次的结果追加进去（会话保持打开），运行记录页每店只多一条，不会每小时多一条。
const SubjectAIAlertCheck = "ai_alert_check"

// alertHistoryMax 是告警检查会话里最多留的结果条数（每小时一条，约两天）。
const alertHistoryMax = 48

// SubjectAIAlert 是「AI 指标告警」提醒在发件箱里的对象类别；对象编号由门店、指标和第几次告警算出（alertSubject），
// 所以同一次告警对同一位老板只一条，恢复后再超阈值是新的一次，才再提醒。
const SubjectAIAlert = "ai_alert"

var alertNamespace = uuid.MustParse("6f1c2c9e-3a0e-4d57-9a43-6b7d1d2f8a11")

// 指标阈值（按门店算，都是常量）。检查每小时一次，纯读数据、不调模型。
const (
	// 花费：当前营业日估算花费到每日上限设置的这两个百分比各提醒一次。80% 是还来得及处理的提前量（调上限或看谁在烧钱），
	// 100% 是已经被拦下、后台运行和员工对话暂停了。上限为 0（不限）不查。
	alertSpendWarnPercent = 80
	alertSpendFullPercent = 100

	// 工具报错率：近 24 小时某个工具调用不少于 20 次、失败占一半以上才算。规则不符、参数不对这类 4xx 错误是模型在运行里被纠正的常态，
	// 门槛定得高，只抓「这个工具基本不能用」；次数下限避免一两次报错就告警。
	alertToolWindow       = 24 * time.Hour
	alertToolMinCalls     = 20
	alertToolErrorPercent = 50

	// 运行失败：近 24 小时失败的收件箱事件到 3 个。单个失败已经由「AI 没办成」提醒告知，这一项看的是成批失败（模型、网络或某类事件整体出问题）。
	alertFailedEventsWindow = 24 * time.Hour
	alertFailedEventsMin    = 3

	// 事件一直重试：有事件已经失败过 MaxAttempts-1 次、还在排队等最后一次，再失败就是终局，值得提前知道。
	alertRetryAttempts = MaxAttempts - 1

	// 草稿被拒：近 7 天起草不少于 10 张、被拒占一半以上才算。被拒的是人看了不要的草稿，比例高说明起草质量或理解有问题；
	// 10 张的下限让一两张被拒不触发；AI 自己撤回的不算起草也不算被拒。
	alertDraftWindow      = 7 * 24 * time.Hour
	alertDraftMinDrafted  = 10
	alertDraftRejectedPct = 50

	// 回答耗时：近 24 小时员工对话成功回答的耗时中位数不低于前 7 天的 2 倍，且不到 5 秒不算（本来就快的店别报）。
	// 近期不少于 10 次、对照不少于 30 次回答，样本太少的中位数不可信。
	alertLatencyWindow     = 24 * time.Hour
	alertLatencyBaseWindow = 7 * 24 * time.Hour
	alertLatencyRecentMin  = 10
	alertLatencyBaseMin    = 30
	alertLatencyTimes      = 2
	alertLatencyFloorMS    = 5000

	// 填槽一次命中率下降：近 24 小时填槽位调用不少于 10 次且一次命中率（direct+draft）低于 50%。
	alertSlotfillWindow    = 24 * time.Hour
	alertSlotfillMinCalls  = 10
	alertSlotfillMinHitPct = 50

	// 低风险直接执行撤回飙升：近 24 小时直接执行不少于 5 次且被撤回比例不低于 30%。
	alertDirectActionWindow   = 24 * time.Hour
	alertDirectActionMinCount = 5
	alertDirectUndoPct        = 30

	// 在线抽样质量退化：滚动 7 个营业日内样本不少于 10 次时，检查平均忠实度/相关性低于 0.80 或重复调用循环率高于 10%。
	alertOnlineWindowDays      = 7
	alertOnlineMinSamples      = 10
	alertOnlineFaithfulnessMin = 0.80
	alertOnlineRelevancyMin    = 0.80
	alertOnlineLoopMaxPct      = 10

	// 单次检查最多因工具报错打开的告警项；其余下次再报，避免一次模型输出制造大量提醒和 Webhook。
	alertMaxToolBreachesPerCheck = 5
)

// 指标名（ai_alert_states.metric）；工具报错率每个工具一项，名字是 alertToolMetricPrefix 加工具名。
const (
	alertMetricSpendWarn          = "spend_80"
	alertMetricSpendFull          = "spend_100"
	alertMetricFailedEvents       = "failed_events"
	alertMetricRetrying           = "retrying_events"
	alertMetricDrafts             = "draft_rejections"
	alertMetricLatency            = "answer_latency"
	alertMetricMemoryBehind       = "memory_nightly_behind"
	alertMetricSlotfillHitRate    = "slotfill_hit_rate"
	alertMetricDirectUndo         = "direct_action_undo"
	alertMetricOnlineFaithfulness = "online_faithfulness_drop"
	alertMetricOnlineRelevancy    = "online_relevancy_drop"
	alertMetricOnlineLoopSpike    = "online_loop_spike"

	alertToolMetricPrefix = "tool_errors:"
)

// nightlyBehindAlertNights 是夜间整理连续几晚没整理完就告警（#635）：一晚没整理完可能只是那天记录特别多，余下的下一晚接着做；
// 连着两晚说明每天的量已经超过一晚能整理的上限、或模型连着出错，积压只会越来越多，要让店主知道。某批失败、整理失败算没整理完；只是花费用完不算（下一晚照常补）。
const nightlyBehindAlertNights = 2

// alertToolName 是能进提醒正文的工具名：以字母开头、只有字母数字和几个符号、不超过 64 字（纯数字的名字可能是手机号，不进正文）。工具名是模型写的，不合规的不进正文也不单独告警。
var (
	alertToolName   = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.:-]{0,63}$`)
	alertDigitsText = regexp.MustCompile(`\d{7,}`)
)

// alertBreach 是一项超阈值的指标：metric 是状态里的名字，text 是提醒正文，空表示只记状态不提醒。
type alertBreach struct {
	metric string
	text   string
}

// alertCounts 是一次检查读到的全部数据；指标判断只看它，不碰数据库，便于单独测。
type alertCounts struct {
	// 花费：上限（元，0 不限）和当天已花的估算花费（1e-10 元）。
	limitYuan int
	spent     int64
	// 近 24 小时每个工具的调用和失败次数。
	tools []dbgen.AlertToolCallsRow
	// 近 24 小时失败的事件数，和已失败 alertRetryAttempts 次还在排队的事件数。
	failedEvents, retryingEvents int64
	// 近 7 天起草数和被拒数。
	drafted, rejected int64
	// 员工对话耗时：近 24 小时和前 7 天的回答数、中位数（毫秒）。
	latency dbgen.AlertChatLatencyRow
	// 夜间整理连续 nightlyBehindAlertNights 晚以上没整理完的收件箱数（#635）。
	memoryBehind int64
	// 行业趋势采集（#641，见 trend_alerts.go）。
	trend trendAlertCounts
	// 填槽位一次命中统计（近 24 小时）：总调用数与一次命中数（direct + draft）。
	slotfillCalls, slotfillOneShot int64
	// 低风险直接执行统计（近 24 小时）：执行总数与被撤回数。
	directActions, directUndone int64
	// 滚动 7 个营业日在线抽样质量汇总（忠实度、相关性、循环检测）。
	onlineQuality dbgen.AlertOnlineQualityRow
	// 本次运行实际可用的已登记工具名；nil 表示调用方没有提供目录（仅用于隔离的纯函数测试）。
	knownTools map[string]bool
}

// spendLevels 报告当天花费到没到上限的 80% 和 100%；上限为 0 都没到。
func spendLevels(limitYuan int, spent int64) (warn, full bool) {
	if limitYuan <= 0 {
		return false, false
	}
	limit := int64(limitYuan) * 100 * aiusage.CostPerCent
	return spent*100 >= limit*alertSpendWarnPercent, spent*100 >= limit*alertSpendFullPercent
}

// toolErrorsBreached 报告一个工具的调用次数够多、失败比例够高。
func toolErrorsBreached(calls, failures int64) bool {
	return calls >= alertToolMinCalls && failures*100 >= calls*alertToolErrorPercent
}

func eventFailuresBreached(failed int64) bool { return failed >= alertFailedEventsMin }

func eventRetriesBreached(retrying int64) bool { return retrying >= 1 }

// draftRejectionsBreached 报告起草数够多、被拒比例够高。
func draftRejectionsBreached(drafted, rejected int64) bool {
	return drafted >= alertDraftMinDrafted && rejected*100 >= drafted*alertDraftRejectedPct
}

// latencyBreached 报告近期回答耗时中位数超过对照的倍数，且样本够、不是本来就快。
func latencyBreached(l dbgen.AlertChatLatencyRow) bool {
	return l.RecentTurns >= alertLatencyRecentMin && l.BaseTurns >= alertLatencyBaseMin &&
		l.RecentMedianMs >= alertLatencyFloorMS && l.RecentMedianMs >= l.BaseMedianMs*alertLatencyTimes
}

// slotfillHitRateBreached 报告近 24 小时填槽调用达到下限且一次命中率低于 50%。
func slotfillHitRateBreached(calls, oneShot int64) bool {
	return calls >= alertSlotfillMinCalls && oneShot*100 < calls*alertSlotfillMinHitPct
}

// directUndoBreached 报告近 24 小时低风险直接执行达到下限且撤回比例不低于 30%。
func directUndoBreached(actions, undone int64) bool {
	return actions >= alertDirectActionMinCount && undone*100 >= actions*alertDirectUndoPct
}

// onlineFaithfulnessBreached 报告滚动 7 个营业日已完成裁判样本达到下限且平均忠实度低于 0.80。
func onlineFaithfulnessBreached(q dbgen.AlertOnlineQualityRow) bool {
	return q.JudgedTurns >= alertOnlineMinSamples && q.AvgFaithfulness < alertOnlineFaithfulnessMin
}

// onlineRelevancyBreached 报告滚动 7 个营业日已完成裁判样本达到下限且平均相关性低于 0.80。
func onlineRelevancyBreached(q dbgen.AlertOnlineQualityRow) bool {
	return q.JudgedTurns >= alertOnlineMinSamples && q.AvgRelevancy < alertOnlineRelevancyMin
}

// onlineLoopSpikeBreached 报告滚动 7 个营业日抽样数达到下限且工具重复循环比例高于 10%。
func onlineLoopSpikeBreached(q dbgen.AlertOnlineQualityRow) bool {
	return q.SampledTurns >= alertOnlineMinSamples && q.LoopTurns*100 > q.SampledTurns*alertOnlineLoopMaxPct
}

// alertToolCatalogue 是工具报错告警承认的工具名：注册表里的操作、内置工具、记忆/数据分析/浏览工具和已配置的外部工具。
// 模型自己编出来的名字不在里面，不能变成可无限新增的告警指标。
func (r *Runner) alertToolCatalogue() map[string]bool {
	names := map[string]bool{}
	if r.Registry != nil {
		for _, op := range r.Registry.Operations() {
			names[op.Name] = true
		}
	}
	for _, tools := range [][]ops.Tool{
		memoryTools, storeRunTools, employeeRunTools, digestRunTools,
		{searchKnowledgeTool, planUpdateTool, saveTrendBriefTool, escalateToStoreTool},
		ai.LoopTools, {ai.LoadSkillTool, ai.DelegateTool, ai.ToolSearchTool, ai.DeferredToolSearchTool},
	} {
		for _, tool := range tools {
			names[tool.Name] = true
		}
	}
	for _, name := range []string{ai.AnalyzeDataName, aibrowse.OpenName, aibrowse.ReadName, aibrowse.ClickName, aibrowse.BackName} {
		names[name] = true
	}
	for _, name := range r.MCP.Names() {
		names[name] = true
	}
	return names
}

// judgeAlerts 把读到的数据按阈值判断成超阈值的指标，按指标名排序；正文只有指标名、数字和去哪里看，没有顾客姓名、手机号。
func judgeAlerts(c alertCounts) []alertBreach {
	var out []alertBreach
	warn, full := spendLevels(c.limitYuan, c.spent)
	spentYuan := c.spent / (100 * aiusage.CostPerCent)
	if warn {
		text := ""
		// 一次就越过 100% 时只发 100% 那一条。
		if !full {
			text = fmt.Sprintf("AI 花费提醒：今天 AI 已花约 %d 元，到了每日上限 %d 元的 %d%%。到上限后后台运行和员工对话会暂停；要继续用可在设置里调高上限。明细在「设置」里的「AI 用量」。",
				spentYuan, c.limitYuan, alertSpendWarnPercent)
		}
		out = append(out, alertBreach{alertMetricSpendWarn, text})
	}
	if full {
		// 100% 只记状态、不发提醒：到上限那一刻 notifyQuota 已经给老板发了「额度用完」提醒（每个营业日一次），这里再发就重复了。
		out = append(out, alertBreach{alertMetricSpendFull, ""})
	}
	toolBreaches := 0
	for _, tool := range c.tools {
		if c.knownTools != nil && !c.knownTools[tool.Tool] {
			continue
		}
		if !alertToolName.MatchString(tool.Tool) || alertDigitsText.MatchString(tool.Tool) || !toolErrorsBreached(tool.Calls, tool.Failures) {
			continue
		}
		if toolBreaches >= alertMaxToolBreachesPerCheck {
			break
		}
		toolBreaches++
		out = append(out, alertBreach{alertToolMetricPrefix + tool.Tool, fmt.Sprintf("AI 工具报错多：工具 %s 近 24 小时调用 %d 次、失败 %d 次（%d%%，阈值 %d%%）。具体看「AI 运行记录」里的工具调用。",
			tool.Tool, tool.Calls, tool.Failures, tool.Failures*100/tool.Calls, alertToolErrorPercent)})
	}
	if eventFailuresBreached(c.failedEvents) {
		out = append(out, alertBreach{alertMetricFailedEvents, fmt.Sprintf("AI 运行失败多：近 24 小时有 %d 个任务失败（阈值 %d 个）。失败原因看「AI 运行记录」。",
			c.failedEvents, alertFailedEventsMin)})
	}
	if eventRetriesBreached(c.retryingEvents) {
		out = append(out, alertBreach{alertMetricRetrying, fmt.Sprintf("AI 任务一直在重试：有 %d 个任务已经失败 %d 次、还在排队重试，再失败就不再重试了。原因看「AI 运行记录」。",
			c.retryingEvents, alertRetryAttempts)})
	}
	if draftRejectionsBreached(c.drafted, c.rejected) {
		out = append(out, alertBreach{alertMetricDrafts, fmt.Sprintf("AI 草稿常被拒：近 7 天起草 %d 张、被拒 %d 张（%d%%，阈值 %d%%）。拒绝的草稿在「待处理」的「已处理的草稿」里。",
			c.drafted, c.rejected, c.rejected*100/c.drafted, alertDraftRejectedPct)})
	}
	if latencyBreached(c.latency) {
		out = append(out, alertBreach{alertMetricLatency, fmt.Sprintf("AI 回答变慢：近 24 小时员工对话的回答耗时中位数 %.1f 秒，前 7 天是 %.1f 秒（超过 %d 倍算慢）。细节看「设置」里的「AI 用量」。",
			c.latency.RecentMedianMs/1000, c.latency.BaseMedianMs/1000, alertLatencyTimes)})
	}
	if c.memoryBehind > 0 {
		out = append(out, alertBreach{alertMetricMemoryBehind, fmt.Sprintf("AI 记忆整理跟不上：有 %d 份 AI 记忆（门店的或员工的）的夜间整理连续 %d 晚以上没整理完，当天的记录超过了一晚能整理的上限，或者模型连着出错。没整理到的会留到下一晚接着做，但每天都这么多就会越积越多。每晚整理了什么看「AI 运行记录」里的夜间整理。",
			c.memoryBehind, nightlyBehindAlertNights)})
	}
	if slotfillHitRateBreached(c.slotfillCalls, c.slotfillOneShot) {
		out = append(out, alertBreach{alertMetricSlotfillHitRate, fmt.Sprintf("AI 填槽命中率下降：近 24 小时填槽调用 %d 次、一次命中 %d 次（%d%%，阈值 %d%%）。具体看「AI 健康观测」。",
			c.slotfillCalls, c.slotfillOneShot, c.slotfillOneShot*100/c.slotfillCalls, alertSlotfillMinHitPct)})
	}
	if directUndoBreached(c.directActions, c.directUndone) {
		out = append(out, alertBreach{alertMetricDirectUndo, fmt.Sprintf("AI 直接执行撤回率偏高：近 24 小时直接执行 %d 次、被撤回 %d 次（%d%%，阈值 %d%%）。具体看「AI 健康观测」。",
			c.directActions, c.directUndone, c.directUndone*100/c.directActions, alertDirectUndoPct)})
	}
	if onlineFaithfulnessBreached(c.onlineQuality) {
		out = append(out, alertBreach{alertMetricOnlineFaithfulness, fmt.Sprintf("AI 回答忠实度下降：近 %d 个营业日在线评分 %d 次，平均忠实度 %.0f%%（低于阈值 %.0f%%）。具体看「AI 健康度」。",
			alertOnlineWindowDays, c.onlineQuality.JudgedTurns, c.onlineQuality.AvgFaithfulness*100, alertOnlineFaithfulnessMin*100)})
	}
	if onlineRelevancyBreached(c.onlineQuality) {
		out = append(out, alertBreach{alertMetricOnlineRelevancy, fmt.Sprintf("AI 回答相关性下降：近 %d 个营业日在线评分 %d 次，平均相关性 %.0f%%（低于阈值 %.0f%%）。具体看「AI 健康度」。",
			alertOnlineWindowDays, c.onlineQuality.JudgedTurns, c.onlineQuality.AvgRelevancy*100, alertOnlineRelevancyMin*100)})
	}
	if onlineLoopSpikeBreached(c.onlineQuality) {
		out = append(out, alertBreach{alertMetricOnlineLoopSpike, fmt.Sprintf("AI 工具重复循环偏高：近 %d 个营业日抽样 %d 轮，检出重复循环 %d 轮（%d%%，高于阈值 %d%%）。具体看「AI 健康度」。",
			alertOnlineWindowDays, c.onlineQuality.SampledTurns, c.onlineQuality.LoopTurns, c.onlineQuality.LoopTurns*100/c.onlineQuality.SampledTurns, alertOnlineLoopMaxPct)})
	}
	out = append(out, trendBreaches(c.trend)...)
	slices.SortFunc(out, func(a, b alertBreach) int { return strings.Compare(a.metric, b.metric) })
	return out
}

// readAlertCounts 读一家门店的全部指标数据；花费那一项需要单价，limit 为 nil（没配单价）时不查，当作上限为 0。
func readAlertCounts(ctx context.Context, q *dbgen.Queries, limit *aiusage.Limiter, storeID uuid.UUID, now time.Time) (alertCounts, error) {
	var c alertCounts
	limitYuan, spent, priced, err := limit.SpentToday(ctx, q, storeID, now)
	if err != nil {
		return c, err
	}
	if priced {
		c.limitYuan, c.spent = limitYuan, spent
	}
	if c.tools, err = q.AlertToolCalls(ctx, dbgen.AlertToolCallsParams{StoreID: storeID, Since: timestamp(now.Add(-alertToolWindow)), Until: timestamp(now)}); err != nil {
		return c, err
	}
	if c.failedEvents, err = q.AlertFailedEvents(ctx, dbgen.AlertFailedEventsParams{StoreID: storeID, Since: timestamp(now.Add(-alertFailedEventsWindow))}); err != nil {
		return c, err
	}
	if c.retryingEvents, err = q.AlertRetryingEvents(ctx, dbgen.AlertRetryingEventsParams{StoreID: storeID, MinAttempts: alertRetryAttempts}); err != nil {
		return c, err
	}
	drafts, err := q.AlertDraftCounts(ctx, dbgen.AlertDraftCountsParams{StoreID: storeID, Since: timestamp(now.Add(-alertDraftWindow)), Until: timestamp(now)})
	if err != nil {
		return c, err
	}
	c.drafted, c.rejected = drafts.Drafted, drafts.Rejected
	recentFrom := now.Add(-alertLatencyWindow)
	c.latency, err = q.AlertChatLatency(ctx, dbgen.AlertChatLatencyParams{
		StoreID: storeID, BaseFrom: timestamp(recentFrom.Add(-alertLatencyBaseWindow)), RecentFrom: timestamp(recentFrom), Until: timestamp(now),
	})
	if err != nil {
		return c, err
	}
	if c.memoryBehind, err = q.AlertMemoryNightlyBehind(ctx, dbgen.AlertMemoryNightlyBehindParams{StoreID: storeID, MinSkips: nightlyBehindAlertNights}); err != nil {
		return c, err
	}
	slotfillRows, err := q.AISlotfillOutcomeSummary(ctx, dbgen.AISlotfillOutcomeSummaryParams{
		StoreID: storeID, Since: timestamp(now.Add(-alertSlotfillWindow)), Until: timestamp(now),
	})
	if err != nil {
		return c, err
	}
	for _, row := range slotfillRows {
		c.slotfillCalls += row.Calls
		c.slotfillOneShot += row.DirectCount + row.DraftCount
	}
	today, err := settings.BusinessDate(ctx, q, storeID, now)
	if err != nil {
		return c, err
	}
	onlineFrom := today.AddDate(0, 0, -(alertOnlineWindowDays - 1))
	if c.onlineQuality, err = q.AlertOnlineQuality(ctx, dbgen.AlertOnlineQualityParams{
		StoreID:  storeID,
		DateFrom: pgtype.Date{Time: onlineFrom, Valid: true},
		DateTo:   pgtype.Date{Time: today, Valid: true},
	}); err != nil {
		return c, err
	}
	c.trend, err = readTrendAlertCounts(ctx, q, storeID, now)
	return c, err
}

// readDirectActionAlertCounts 在租户隔离的只读事务中读取近 24 小时直接执行与撤回次数。
func readDirectActionAlertCounts(ctx context.Context, readTx func(context.Context, func(pgx.Tx) error) error, storeID uuid.UUID, now time.Time) (actions, undone int64, err error) {
	if readTx == nil {
		return 0, 0, nil
	}
	err = readTx(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			SELECT count(*)::bigint,
			       (count(*) FILTER (WHERE undone_at IS NOT NULL))::bigint
			FROM ai_direct_actions
			WHERE store_id = $1 AND executed_at >= $2 AND executed_at < $3`,
			storeID, now.Add(-alertDirectActionWindow), now,
		).Scan(&actions, &undone)
	})
	return actions, undone, err
}

// alertTransition 记录一次告警状态变更（触发或恢复），事务提交后推送给外部运维 Webhook。
type alertTransition struct {
	event   string
	metric  string
	episode int32
	active  bool
}

// alertReport 是一次检查对告警状态的改动，写进运行记录那一句话。
type alertReport struct {
	opened, ongoing, resolved []string
	transitions               []alertTransition
}

func (r alertReport) summary() string {
	if len(r.opened)+len(r.ongoing)+len(r.resolved) == 0 {
		return "AI 告警检查：各项指标都正常"
	}
	return fmt.Sprintf("AI 告警检查：新增告警 %d 项（%s），仍在告警 %d 项（%s），恢复 %d 项（%s）",
		len(r.opened), strings.Join(r.opened, "、"), len(r.ongoing), strings.Join(r.ongoing, "、"), len(r.resolved), strings.Join(r.resolved, "、"))
}

// applyAlerts 把这次超阈值的指标和库里的告警状态对照：
// 新超阈值（没有状态、或上次已恢复）的记为新一次告警、给每位在职老板写一条提醒；仍然超阈值的不再提醒；这次没超的、状态还在告警的置为恢复。
// 必须在门店事务里调用：状态和提醒同一事务提交，提醒写不进去时状态一起回滚，下一小时再来。
func applyAlerts(ctx context.Context, q *dbgen.Queries, now time.Time, tenantID, storeID uuid.UUID, breaches []alertBreach) (alertReport, error) {
	var report alertReport
	states, err := q.ListAlertStates(ctx, storeID)
	if err != nil {
		return report, err
	}
	known := map[string]dbgen.AiAlertState{}
	for _, state := range states {
		known[state.Metric] = state
	}
	breached := map[string]bool{}
	for _, breach := range breaches {
		breached[breach.metric] = true
		state, exists := known[breach.metric]
		episode := state.Episode + 1
		switch {
		case !exists:
			episode = 1
			err = q.InsertAlertState(ctx, dbgen.InsertAlertStateParams{TenantID: tenantID, StoreID: storeID, Metric: breach.metric, ChangedAt: timestamp(now)})
		case !state.Active:
			err = q.SetAlertState(ctx, dbgen.SetAlertStateParams{ID: state.ID, StoreID: storeID, Active: true, Episode: episode, ChangedAt: timestamp(now)})
		default:
			report.ongoing = append(report.ongoing, breach.metric)
			continue
		}
		if err != nil {
			return report, err
		}
		report.opened = append(report.opened, breach.metric)
		report.transitions = append(report.transitions, alertTransition{
			event:   "alert.opened",
			metric:  breach.metric,
			episode: episode,
			active:  true,
		})
		if breach.text != "" {
			if err := notifyAlert(ctx, q, now, tenantID, storeID, alertSubject(storeID, breach.metric, episode), breach.text); err != nil {
				return report, err
			}
		}
	}
	for _, state := range states {
		if !state.Active || breached[state.Metric] {
			continue
		}
		if err := q.SetAlertState(ctx, dbgen.SetAlertStateParams{ID: state.ID, StoreID: storeID, Active: false, Episode: state.Episode, ChangedAt: timestamp(now)}); err != nil {
			return report, err
		}
		report.resolved = append(report.resolved, state.Metric)
		report.transitions = append(report.transitions, alertTransition{
			event:   "alert.resolved",
			metric:  state.Metric,
			episode: state.Episode,
			active:  false,
		})
	}
	return report, nil
}

// alertSubject 是某门店某指标第 episode 次告警的提醒对象：同一次告警固定不变，恢复后再超阈值换新的。
func alertSubject(storeID uuid.UUID, metric string, episode int32) Subject {
	return Subject{Kind: SubjectAIAlert, ID: uuid.NewSHA1(alertNamespace, fmt.Appendf(nil, "%s/%s/%d", storeID, metric, episode))}
}

// notifyAlert 给本店每位在职老板写一条 tier=now 的提醒；同一对象同一位老板已有提醒就跳过（判重同 notifyQuota）。
func notifyAlert(ctx context.Context, q *dbgen.Queries, now time.Time, tenantID, storeID uuid.UUID, subject Subject, text string) error {
	owners, err := q.ListOwnerIDs(ctx, storeID)
	if err != nil {
		return err
	}
	if err := q.LockOutboxSubject(ctx, dbgen.LockOutboxSubjectParams{StoreID: storeID, SubjectKind: subject.Kind, SubjectID: subject.ID}); err != nil {
		return err
	}
	body := truncateRunes(text, maxFailureBodyRunes)
	for _, owner := range owners {
		if err := notifyOwner(ctx, q, now, tenantID, storeID, subject, owner, body); err != nil {
			return err
		}
	}
	return nil
}

// aiAlertEvent 报告事件是不是 AI 告警检查的周期事件。
func aiAlertEvent(event dbgen.AiInboxEvent) bool {
	if event.Kind != EventPeriodicDue {
		return false
	}
	var payload struct {
		PeriodicKey string `json:"periodic_key"`
	}
	return json.Unmarshal(event.Payload, &payload) == nil && payload.PeriodicKey == AIAlertCheck
}

func allAIAlertEvents(events []dbgen.AiInboxEvent) bool {
	return len(events) > 0 && !slices.ContainsFunc(events, func(e dbgen.AiInboxEvent) bool { return !aiAlertEvent(e) })
}

// alignAIAlertTimer 每轮把门店收件箱的 AI 告警检查定时器对齐到每小时整点：due_at 是严格晚于现在的下一个整点。
func alignAIAlertTimer(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, now time.Time) (int64, error) {
	tenantID, err := q.StoreTenant(ctx, storeID)
	if err != nil {
		return 0, err
	}
	inbox, err := EnsureInbox(ctx, q, storeID, nil)
	if err != nil {
		return 0, err
	}
	key, repeat := AIAlertCheck, "hourly"
	return q.EnsurePeriodicTimer(ctx, dbgen.EnsurePeriodicTimerParams{
		TenantID: tenantID, StoreID: storeID, InboxID: inbox.ID,
		PeriodicKey: &key, Repeat: &repeat, DueAt: timestamp(now.Truncate(time.Hour).Add(time.Hour)), CreatedAt: timestamp(now), Now: timestamp(now),
	})
}

// runAIAlerts 是 AI 告警检查事件的运行：纯代码读指标、对照状态、写提醒，不调模型；
// 结果是一句话（新增、仍在、恢复了哪些指标），在运行记录里点开能看到这一小时查出了什么。
func (r *Runner) runAIAlerts(ctx context.Context, in RunInput) (RunResult, error) {
	if !allAIAlertEvents(in.Events) {
		return RunResult{}, fmt.Errorf("store ai: alert check and other events must run separately")
	}
	var report alertReport
	directActions, directUndone, err := readDirectActionAlertCounts(ctx, in.ReadTx, in.StoreID, in.Now)
	if err != nil {
		return RunResult{}, err
	}
	err = in.Tx(ctx, func(q *dbgen.Queries) error {
		counts, err := readAlertCounts(ctx, q, r.Limit, in.StoreID, in.Now)
		if err != nil {
			return err
		}
		counts.directActions, counts.directUndone = directActions, directUndone
		counts.knownTools = r.alertToolCatalogue()
		report, err = applyAlerts(ctx, q, in.Now, in.TenantID, in.StoreID, judgeAlerts(counts))
		return err
	})
	if err != nil {
		return RunResult{}, err
	}
	r.AlertWebhook.deliverTransitions(ctx, in.Now, in.TenantID, in.StoreID, report.transitions)
	r.sampleEvalCasesSafely(ctx, in) // 工单 #637：营业日结束后抽样线上记录做待审评测用例，同样不调模型
	return alertCheckResult(in.Session.Messages, report.summary())
}

// alertCheckResult 把这一小时的检查结果追加到会话已有的结果后面（只留最近 alertHistoryMax 条），会话保持打开，下一小时接着用。
func alertCheckResult(previous json.RawMessage, summary string) (RunResult, error) {
	var messages []ai.Message
	if len(bytes.TrimSpace(previous)) > 0 {
		if err := json.Unmarshal(previous, &messages); err != nil {
			messages = nil
		}
	}
	messages = append(messages, ai.Message{Role: ai.RoleAssistant, Content: summary})
	if len(messages) > alertHistoryMax {
		messages = messages[len(messages)-alertHistoryMax:]
	}
	raw, err := json.Marshal(messages)
	if err != nil {
		return RunResult{}, err
	}
	return RunResult{Messages: raw, Status: "active"}, nil
}
