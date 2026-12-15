<script setup lang="ts">
// AI 健康度（DESIGN.md 报表页）：面向店主的 AI 运行健康总览。
// 先说一段结论和核心指标条，再展开槽位命中与任务执行漏斗、主动服务漏斗、延迟成本及高频/异常工具表。
import {
  AI_HEALTH_PERIODS,
  type AIHealthMetrics,
  type AIHealthPeriodDays,
  type AIHealthPeriodKey,
  type AIHealthTool,
  type AIHealthToolSortMode,
  aiHealthBrief,
  alertKindLabel,
  alertSeverity,
  cacheHitRate,
  directUndoRate,
  draftConfirmRate,
  formatBudgetPct,
  formatContextUtilPct,
  formatCostYuan,
  formatCount,
  formatLatencyMs,
  formatPercent,
  formatTokens,
  formatToolErrorKinds,
  normalizeAIHealthMetrics,
  proactiveRunSuccessRate,
  reminderActionRate,
  slotFillMixParts,
  slotFillOneShotRate,
  sortAlerts,
  sortTools,
  toolErrorRate,
  toolSuccessRate
} from '~/utils/aiHealth'

definePageMeta({
  permission: 'report.view',
  title: 'AI 健康度',
  description: '任务一次命中、草稿确认、直执撤回、主动服务转化与工具调用总览。'
})

const api = useApi()
const toast = useToast()

const periodKey = ref<AIHealthPeriodKey>('7')
const periodTabs = AI_HEALTH_PERIODS.map(p => ({ key: p.key, label: p.label }))
const selectedDays = computed<AIHealthPeriodDays>(() => Number(periodKey.value) as AIHealthPeriodDays)

const toolSortMode = ref<AIHealthToolSortMode>('calls')
const toolSortTabs: { key: AIHealthToolSortMode, label: string }[] = [
  { key: 'calls', label: '按调用次数' },
  { key: 'errors', label: '按报错次数' }
]

const metrics = ref<AIHealthMetrics>()
const loading = ref(false)
const failed = ref('')
const loadGuard = useRequestGuard()
let activeController: AbortController | null = null

async function load() {
  activeController?.abort()
  const controller = new AbortController()
  activeController = controller
  const current = loadGuard.next()
  loading.value = true
  try {
    const { data, error } = await api.POST('/api/ops/get_ai_health_metrics', {
      body: { days: selectedDays.value },
      signal: controller.signal
    })
    if (!current()) return
    const normalized = data ? normalizeAIHealthMetrics(data, selectedDays.value) : null
    if (!normalized) {
      failed.value = data ? '返回数据格式异常' : errorText(error)
      if (metrics.value) toast.add({ title: failed.value, color: 'error' })
      return
    }
    failed.value = ''
    metrics.value = normalized
  } finally {
    if (current()) loading.value = false
  }
}

watch(periodKey, () => void load())
onMounted(() => void load())
onBeforeUnmount(() => activeController?.abort())

const brief = computed(() => metrics.value ? aiHealthBrief(metrics.value) : [])
const sortedAlerts = computed(() => metrics.value ? sortAlerts(metrics.value.active_alerts) : [])
const sortedTools = computed(() => metrics.value ? sortTools(metrics.value.tools, toolSortMode.value) : [])
const slotMix = computed(() => metrics.value ? slotFillMixParts(metrics.value.slotfill) : [])

const oneShotRate = computed(() => metrics.value ? slotFillOneShotRate(metrics.value.slotfill) : null)
const confirmRate = computed(() => metrics.value ? draftConfirmRate(metrics.value.execution) : null)
const undoRate = computed(() => metrics.value ? directUndoRate(metrics.value.execution) : null)
const actionRate = computed(() => metrics.value ? reminderActionRate(metrics.value.proactive) : null)
const runSuccessRate = computed(() => metrics.value ? proactiveRunSuccessRate(metrics.value.proactive) : null)
const inputCacheRate = computed(() => metrics.value ? cacheHitRate(metrics.value.latency_and_cost) : null)

const draftsConfirmedTotal = computed(() => metrics.value ? metrics.value.execution.drafts_confirmed + metrics.value.execution.drafts_confirmed_modified : 0)
const hasProactiveBacklog = computed(() => !!metrics.value && (metrics.value.proactive.backlog_pending > 0 || metrics.value.proactive.dead_letter_failed > 0))

const zeroTone = (value: number) => (value === 0 ? 'text-dimmed' : '')
const toolRateTone = (tool: AIHealthTool) => {
  const err = toolErrorRate(tool)
  return err === null ? 'text-dimmed' : err >= 0.5 ? 'text-ink-red' : err >= 0.1 ? 'text-ink-yellow' : ''
}
const budgetTone = (pct: number | null) => (pct === null ? 'text-muted' : pct >= 100 ? 'text-ink-red' : pct >= 80 ? 'text-ink-yellow' : 'text-muted')
const qualityScoreTone = (score: number | null) => (score === null ? 'text-dimmed' : score < 0.8 ? 'text-ink-red' : '')
const loopRateTone = (rate: number, sampled: number) => (sampled <= 0 || rate === 0 ? 'text-dimmed' : rate > 0.1 ? 'text-ink-red' : '')

const kpiCards = computed(() => {
  const m = metrics.value
  if (!m) return []
  return [
    {
      label: '任务一次命中率',
      value: formatPercent(oneShotRate.value),
      valueClass: oneShotRate.value === null ? 'text-dimmed' : oneShotRate.value < 0.5 ? 'text-ink-red' : '',
      sub: `共 ${formatCount(m.slotfill.total)} 次`,
      subClass: 'text-muted'
    },
    {
      label: '草稿确认率',
      value: formatPercent(confirmRate.value),
      valueClass: confirmRate.value === null ? 'text-dimmed' : confirmRate.value < 0.5 ? 'text-ink-red' : '',
      sub: `${formatCount(draftsConfirmedTotal.value)} / ${formatCount(m.execution.drafts_total)} 张`,
      subClass: 'text-muted'
    },
    {
      label: '低风险直执',
      value: formatCount(m.execution.direct_actions),
      valueClass: zeroTone(m.execution.direct_actions),
      sub: `撤回 ${formatCount(m.execution.direct_undone)}（${formatPercent(undoRate.value)}）`,
      subClass: undoRate.value !== null && undoRate.value >= 0.3 ? 'text-ink-red' : 'text-muted'
    },
    {
      label: '主动提醒转化',
      value: formatPercent(actionRate.value),
      valueClass: actionRate.value === null ? 'text-dimmed' : '',
      sub: `${formatCount(m.proactive.reminders_acted)} / ${formatCount(m.proactive.reminders_sent)} 条`,
      subClass: 'text-muted'
    },
    {
      label: '估算模型花费',
      value: formatCostYuan(m.latency_and_cost.estimated_cost_yuan),
      valueClass: Number(m.latency_and_cost.estimated_cost_yuan || 0) === 0 ? 'text-dimmed' : '',
      sub: `今日预算 ${formatBudgetPct(m.latency_and_cost.daily_budget_used_pct)}`,
      subClass: budgetTone(m.latency_and_cost.daily_budget_used_pct)
    },
    {
      label: '首字延迟 p50',
      value: formatLatencyMs(m.latency_and_cost.first_reply_p50_ms),
      valueClass: m.latency_and_cost.first_reply_p50_ms === null ? 'text-dimmed' : '',
      sub: `p95 ${formatLatencyMs(m.latency_and_cost.first_reply_p95_ms)}`,
      subClass: 'text-muted'
    }
  ]
})

interface FunnelRow { label: string, text: string, cls: string, suffix?: string }

const funnelPanels = computed<{ title: string, testid: string, rows: FunnelRow[] }[]>(() => {
  const m = metrics.value
  if (!m) return []
  const sf = m.slotfill
  const ex = m.execution
  return [
    {
      title: '槽位解析结果',
      testid: 'ai-health-slotfill',
      rows: [
        { label: '解析总次数', text: formatCount(sf.total), cls: `font-medium ${zeroTone(sf.total)}` },
        { label: '直接执行', text: formatCount(sf.direct), cls: zeroTone(sf.direct) },
        { label: '生成草稿', text: formatCount(sf.draft), cls: zeroTone(sf.draft) },
        { label: '需要点选确认', text: formatCount(sf.choice), cls: zeroTone(sf.choice) },
        { label: '缺少必填信息', text: formatCount(sf.missing), cls: zeroTone(sf.missing) },
        { label: '条件冲突', text: formatCount(sf.conflict), cls: sf.conflict > 0 ? 'text-ink-yellow' : 'text-dimmed' },
        { label: '解析出错', text: formatCount(sf.error), cls: sf.error > 0 ? 'text-ink-red' : 'text-dimmed' }
      ]
    },
    {
      title: '任务执行漏斗',
      testid: 'ai-health-execution',
      rows: [
        { label: '员工对话轮次', text: formatCount(ex.chat_turns), cls: `font-medium ${zeroTone(ex.chat_turns)}` },
        { label: '起草草稿总数', text: formatCount(ex.drafts_total), cls: zeroTone(ex.drafts_total) },
        { label: '直接确认 / 改过再确认', text: `${formatCount(ex.drafts_confirmed)} / ${formatCount(ex.drafts_confirmed_modified)}`, cls: zeroTone(draftsConfirmedTotal.value) },
        { label: '被拒绝', text: formatCount(ex.drafts_rejected), cls: ex.drafts_rejected > 0 ? 'text-ink-yellow' : 'text-dimmed' },
        { label: '过期未处理', text: formatCount(ex.drafts_expired), cls: zeroTone(ex.drafts_expired) },
        { label: '低风险直执', text: formatCount(ex.direct_actions), cls: zeroTone(ex.direct_actions) },
        {
          label: '直执后撤回',
          text: formatCount(ex.direct_undone),
          cls: ex.direct_undone > 0 ? 'text-ink-red' : 'text-dimmed',
          suffix: undoRate.value !== null ? `（${formatPercent(undoRate.value)}）` : undefined
        }
      ]
    }
  ]
})

interface StatCell { label: string, parts: { text: string, cls?: string }[] }

const proactiveStats = computed<StatCell[]>(() => {
  const p = metrics.value?.proactive
  if (!p) return []
  return [
    { label: '触发事件', parts: [{ text: `${formatCount(p.events_total)} 件`, cls: zeroTone(p.events_total) }] },
    {
      label: '后台运行（成功 / 失败）',
      parts: [
        { text: formatCount(p.runs_succeeded), cls: zeroTone(p.runs_succeeded) },
        { text: ' / ' },
        { text: formatCount(p.runs_failed), cls: p.runs_failed > 0 ? 'text-ink-red' : 'text-dimmed' },
        ...(runSuccessRate.value !== null ? [{ text: `（${formatPercent(runSuccessRate.value)}）`, cls: 'text-muted' }] : [])
      ]
    },
    {
      label: '提醒已处理 / 已发出',
      parts: [
        { text: formatCount(p.reminders_acted), cls: zeroTone(p.reminders_acted) },
        { text: ' / ' },
        { text: formatCount(p.reminders_sent), cls: zeroTone(p.reminders_sent) },
        ...(actionRate.value !== null ? [{ text: `（${formatPercent(actionRate.value)}）`, cls: 'text-muted' }] : [])
      ]
    },
    {
      label: '队列积压 / 死信失败',
      parts: [
        { text: formatCount(p.backlog_pending), cls: p.backlog_pending > 0 ? 'text-ink-yellow' : 'text-dimmed' },
        { text: ' / ' },
        { text: formatCount(p.dead_letter_failed), cls: p.dead_letter_failed > 0 ? 'text-ink-red' : 'text-dimmed' }
      ]
    }
  ]
})

const latencyStats = computed<StatCell[]>(() => {
  const lc = metrics.value?.latency_and_cost
  if (!lc) return []
  return [
    { label: '首字延迟（p50 / p90 / p95）', parts: [{ text: `${formatLatencyMs(lc.first_reply_p50_ms)} / ${formatLatencyMs(lc.first_reply_p90_ms)} / ${formatLatencyMs(lc.first_reply_p95_ms)}` }] },
    { label: '完整响应（p50 / p95）', parts: [{ text: `${formatLatencyMs(lc.total_p50_ms)} / ${formatLatencyMs(lc.total_p95_ms)}` }] },
    {
      label: '输入 / 缓存命中',
      parts: [
        { text: `${formatTokens(lc.input_tokens)} / ${formatTokens(lc.cache_hit_tokens)}` },
        ...(inputCacheRate.value !== null ? [{ text: `（${formatPercent(inputCacheRate.value)}）`, cls: 'text-muted' }] : [])
      ]
    },
    { label: '输出 / 估算花费', parts: [{ text: `${formatTokens(lc.output_tokens)} · ${formatCostYuan(lc.estimated_cost_yuan)}` }] }
  ]
})

const onlineQualityStats = computed<StatCell[]>(() => {
  const oq = metrics.value?.online_quality
  if (!oq) return []
  return [
    {
      label: '抽样 / 评分轮次',
      parts: [
        { text: formatCount(oq.sampled_turns), cls: zeroTone(oq.sampled_turns) },
        { text: ' / ' },
        { text: formatCount(oq.judged_turns), cls: zeroTone(oq.judged_turns) }
      ]
    },
    { label: '平均忠实度', parts: [{ text: formatPercent(oq.avg_faithfulness), cls: qualityScoreTone(oq.avg_faithfulness) }] },
    { label: '平均相关性', parts: [{ text: formatPercent(oq.avg_relevancy), cls: qualityScoreTone(oq.avg_relevancy) }] },
    {
      label: '工具循环率 / 上下文占用',
      parts: [
        { text: formatPercent(oq.loop_rate), cls: loopRateTone(oq.loop_rate, oq.sampled_turns) },
        { text: ' · ' },
        { text: formatContextUtilPct(oq.avg_context_utilization_pct), cls: oq.avg_context_utilization_pct >= 80 ? 'text-ink-yellow' : '' }
      ]
    }
  ]
})
</script>

<template>
  <div class="space-y-4">
    <PageActions>
      <UButton to="/reports/usage" color="neutral" variant="outline" size="sm" data-testid="link-usage">使用指标</UButton>
      <UButton to="/ai-runs" color="neutral" variant="outline" size="sm" data-testid="link-ai-runs">后台运行记录</UButton>
    </PageActions>

    <div class="flex flex-wrap items-center justify-between gap-3">
      <ViewTabs v-model="periodKey" :items="periodTabs" label="统计周期" testid="ai-health-period" />
      <p v-if="metrics?.from && metrics?.to" class="text-meta text-dimmed tabular-nums" data-testid="ai-health-range">
        {{ metrics.from }} 至 {{ metrics.to }}
      </p>
    </div>

    <LoadError v-if="failed && !metrics" title="AI 健康度加载失败" :hint="failed" @retry="load()" />
    <ListSkeleton v-else-if="!metrics" :rows="5" />

    <template v-else>
      <section
        v-if="sortedAlerts.length"
        role="status"
        aria-live="polite"
        data-testid="ai-health-alerts"
        class="space-y-2 rounded-card bg-notice px-4 py-3 text-sm text-default"
      >
        <div class="flex flex-wrap items-center justify-between gap-2">
          <p class="font-medium">当前有 {{ formatCount(sortedAlerts.length) }} 项 AI 告警</p>
          <NuxtLink to="/ai-runs" class="tap-area inline-flex items-center text-meta text-muted hover:text-default hover:underline">查看后台运行记录</NuxtLink>
        </div>
        <ul class="space-y-2">
          <li
            v-for="alert in sortedAlerts"
            :key="`${alert.kind}-${alert.triggered_at}`"
            class="flex flex-wrap items-baseline gap-2"
            :data-alert-kind="alert.kind"
          >
            <span class="tag shrink-0" :class="alertSeverity(alert.kind) === 'error' ? 'bg-tag-red' : 'bg-tag-yellow'">
              {{ alertKindLabel(alert.kind) }}
            </span>
            <span class="min-w-0 flex-1 text-pretty">{{ alert.detail }}</span>
            <span v-if="alert.triggered_at" class="shrink-0 text-meta text-muted tabular-nums">{{ formatStamp(alert.triggered_at) }}</span>
          </li>
        </ul>
      </section>

      <div :class="loading && 'opacity-60'">
        <ReportBrief :parts="brief" />

        <dl class="stats mt-4 grid grid-cols-2 gap-x-8 gap-y-4 sm:grid-cols-3 lg:grid-cols-6" data-testid="ai-health-kpis">
          <div v-for="card in kpiCards" :key="card.label">
            <dt class="text-meta text-muted">{{ card.label }}</dt>
            <dd class="mt-1">
              <div class="figure" :class="card.valueClass">{{ card.value }}</div>
              <p class="mt-0.5 text-meta tabular-nums" :class="card.subClass">{{ card.sub }}</p>
            </dd>
          </div>
        </dl>

        <section data-testid="ai-health-funnel">
          <h2 class="sec">槽位命中与任务执行漏斗<span class="font-normal text-dimmed">一次命中、草稿流转与低风险直执</span></h2>
          <ReportMix v-if="slotMix.length" :parts="slotMix" class="mb-4" />
          <div class="grid gap-x-12 gap-y-6 md:grid-cols-2">
            <div v-for="panel in funnelPanels" :key="panel.testid">
              <h3 class="mb-2 text-meta font-medium text-muted">{{ panel.title }}</h3>
              <dl class="divide-y divide-default border-y border-default text-sm tabular-nums" :data-testid="panel.testid">
                <div v-for="row in panel.rows" :key="row.label" class="flex items-center justify-between py-2">
                  <dt class="text-muted">{{ row.label }}</dt>
                  <dd :class="row.cls">
                    {{ row.text }}
                    <span v-if="row.suffix" class="text-muted">{{ row.suffix }}</span>
                  </dd>
                </div>
              </dl>
            </div>
          </div>
        </section>

        <section data-testid="ai-health-proactive">
          <h2 class="sec">主动服务漏斗<span class="font-normal text-dimmed">后台事件、运行结果与队列积压</span></h2>
          <div
            v-if="hasProactiveBacklog"
            class="mb-3 flex flex-wrap items-center gap-2 rounded-card bg-notice px-4 py-2 text-sm text-default"
            data-testid="ai-health-backlog-notice"
          >
            <span v-if="metrics.proactive.backlog_pending > 0" class="tag bg-tag-yellow">
              待处理积压 {{ formatCount(metrics.proactive.backlog_pending) }}
            </span>
            <span v-if="metrics.proactive.dead_letter_failed > 0" class="tag bg-tag-red">
              死信失败 {{ formatCount(metrics.proactive.dead_letter_failed) }}
            </span>
            <span class="min-w-0 flex-1 text-pretty">后台队列存在积压或重试耗尽的事件，可在运行记录中排查原因。</span>
            <NuxtLink to="/ai-runs" class="tap-area inline-flex items-center text-meta font-medium hover:underline">去排查</NuxtLink>
          </div>
          <dl class="grid grid-cols-2 gap-x-12 gap-y-2 border-y border-default py-3 text-sm tabular-nums sm:grid-cols-4">
            <div v-for="stat in proactiveStats" :key="stat.label">
              <dt class="text-muted">{{ stat.label }}</dt>
              <dd class="mt-0.5">
                <span v-for="(part, i) in stat.parts" :key="i" :class="part.cls">{{ part.text }}</span>
              </dd>
            </div>
          </dl>
        </section>

        <section data-testid="ai-health-latency-cost">
          <h2 class="sec">响应延迟与模型用量<span class="font-normal text-dimmed">响应分位、缓存命中与估算成本</span></h2>
          <dl class="grid grid-cols-2 gap-x-12 gap-y-2 border-y border-default py-3 text-sm tabular-nums sm:grid-cols-4">
            <div v-for="stat in latencyStats" :key="stat.label">
              <dt class="text-muted">{{ stat.label }}</dt>
              <dd class="mt-0.5">
                <span v-for="(part, i) in stat.parts" :key="i" :class="part.cls">{{ part.text }}</span>
              </dd>
            </div>
          </dl>
        </section>

        <section data-testid="ai-health-online-quality">
          <h2 class="sec">在线抽样质量与上下文<span class="font-normal text-dimmed">抽样忠实度、相关性、循环检测与上下文占用</span></h2>
          <EmptyState v-if="metrics.online_quality.sampled_turns === 0" title="这段时间还没有在线抽样记录" />
          <template v-else>
            <dl class="grid grid-cols-2 gap-x-12 gap-y-2 border-y border-default py-3 text-sm tabular-nums sm:grid-cols-4" data-testid="ai-health-online-quality-summary">
              <div v-for="stat in onlineQualityStats" :key="stat.label">
                <dt class="text-muted">{{ stat.label }}</dt>
                <dd class="mt-0.5">
                  <span v-for="(part, i) in stat.parts" :key="i" :class="part.cls">{{ part.text }}</span>
                </dd>
              </div>
            </dl>

            <div v-if="metrics.online_quality.daily_trend.length" class="mt-3 overflow-x-auto">
              <table class="w-full text-sm tabular-nums" data-testid="ai-health-online-quality-trend">
                <thead class="border-b border-default text-sm text-muted">
                  <tr>
                    <th scope="col" class="px-3 py-2 text-left font-normal whitespace-nowrap">营业日</th>
                    <th scope="col" class="px-3 text-right font-normal whitespace-nowrap">抽样 / 评分</th>
                    <th scope="col" class="px-3 text-right font-normal whitespace-nowrap">平均忠实度</th>
                    <th scope="col" class="px-3 text-right font-normal whitespace-nowrap">平均相关性</th>
                    <th scope="col" class="px-3 text-right font-normal whitespace-nowrap">工具循环率</th>
                    <th scope="col" class="px-3 text-right font-normal whitespace-nowrap">上下文占用</th>
                  </tr>
                </thead>
                <tbody>
                  <tr v-for="day in metrics.online_quality.daily_trend" :key="day.date" class="row-hover border-t border-default">
                    <th scope="row" class="px-3 py-2 text-left font-normal whitespace-nowrap">{{ day.date }}</th>
                    <td class="px-3 text-right whitespace-nowrap">{{ formatCount(day.sampled_turns) }} / {{ formatCount(day.judged_turns) }}</td>
                    <td class="px-3 text-right" :class="qualityScoreTone(day.avg_faithfulness)">{{ formatPercent(day.avg_faithfulness) }}</td>
                    <td class="px-3 text-right" :class="qualityScoreTone(day.avg_relevancy)">{{ formatPercent(day.avg_relevancy) }}</td>
                    <td class="px-3 text-right" :class="loopRateTone(day.loop_rate, day.sampled_turns)">{{ formatPercent(day.loop_rate) }}</td>
                    <td class="px-3 text-right whitespace-nowrap">{{ formatContextUtilPct(day.avg_context_utilization_pct) }}</td>
                  </tr>
                </tbody>
              </table>
            </div>
          </template>
        </section>

        <section data-testid="ai-health-tools">
          <div class="mt-6 mb-2 flex flex-wrap items-center justify-between gap-2">
            <h2 class="sec mt-0! mb-0!">高频与异常工具<span class="font-normal text-dimmed">调用量前 20 项</span></h2>
            <ViewTabs v-if="sortedTools.length" v-model="toolSortMode" :items="toolSortTabs" label="工具排序" testid="ai-health-tools-sort" />
          </div>

          <EmptyState v-if="!sortedTools.length" title="这段时间没有工具调用" />
          <div v-else class="overflow-x-auto">
            <table class="w-full text-sm tabular-nums" data-testid="ai-health-tools-table">
              <thead class="border-b border-default text-sm text-muted">
                <tr>
                  <th scope="col" class="sticky left-0 bg-page px-3 py-2 text-left font-normal">工具名称</th>
                  <th scope="col" class="px-3 text-right font-normal whitespace-nowrap">调用次数</th>
                  <th scope="col" class="px-3 text-right font-normal whitespace-nowrap">成功率</th>
                  <th scope="col" class="px-3 text-right font-normal whitespace-nowrap">失败</th>
                  <th scope="col" class="px-3 text-right font-normal whitespace-nowrap">p50 耗时</th>
                  <th scope="col" class="px-3 text-right font-normal whitespace-nowrap">p95 耗时</th>
                  <th scope="col" class="px-3 text-left font-normal whitespace-nowrap">主要错误类型</th>
                </tr>
              </thead>
              <tbody>
                <tr v-for="tool in sortedTools" :key="tool.tool_name" class="row-hover border-t border-default" :data-tool="tool.tool_name">
                  <th scope="row" class="sticky left-0 bg-page px-3 py-2 text-left font-mono font-normal whitespace-nowrap">{{ tool.tool_name }}</th>
                  <td class="px-3 text-right" data-col="calls">{{ formatCount(tool.calls) }}</td>
                  <td class="px-3 text-right" :class="toolRateTone(tool)" data-col="success_rate">{{ formatPercent(toolSuccessRate(tool)) }}</td>
                  <td class="px-3 text-right" :class="tool.error_count > 0 ? 'text-ink-red' : 'text-dimmed'" data-col="error_count">{{ formatCount(tool.error_count) }}</td>
                  <td class="px-3 text-right whitespace-nowrap" data-col="p50_ms">{{ formatLatencyMs(tool.p50_ms) }}</td>
                  <td class="px-3 text-right whitespace-nowrap" data-col="p95_ms">{{ formatLatencyMs(tool.p95_ms) }}</td>
                  <td class="px-3 text-left text-muted" data-col="error_kinds">{{ formatToolErrorKinds(tool.error_kinds) }}</td>
                </tr>
              </tbody>
            </table>
          </div>
        </section>
      </div>
    </template>
  </div>
</template>
