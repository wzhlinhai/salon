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
  fetchAIHealthMetrics,
  formatBudgetPct,
  formatContextUtilPct,
  formatCostYuan,
  formatCount,
  formatLatencyMs,
  formatPercent,
  formatTokens,
  formatToolErrorKinds,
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

const runtimeConfig = useRuntimeConfig()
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
    const { data, error } = await fetchAIHealthMetrics(selectedDays.value, {
      baseUrl: runtimeConfig.public.apiBase as string,
      token: getToken(),
      signal: controller.signal,
      onUnauthorized: async () => {
        setToken(null)
        useState('me').value = null
        await navigateTo('/login')
      }
    })
    if (!current()) return
    if (!data) {
      failed.value = errorText(error)
      if (metrics.value) toast.add({ title: failed.value, color: 'error' })
      return
    }
    failed.value = ''
    metrics.value = data
  } finally {
    if (current()) loading.value = false
  }
}

watch(periodKey, () => {
  void load()
})

onMounted(() => {
  void load()
})

onBeforeUnmount(() => {
  activeController?.abort()
})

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

const draftsConfirmedTotal = computed(() => {
  if (!metrics.value) return 0
  return metrics.value.execution.drafts_confirmed + metrics.value.execution.drafts_confirmed_modified
})

const hasProactiveBacklog = computed(() => {
  if (!metrics.value) return false
  return metrics.value.proactive.backlog_pending > 0 || metrics.value.proactive.dead_letter_failed > 0
})

function zeroTone(value: number) {
  return value === 0 ? 'text-dimmed' : ''
}

function toolRateTone(tool: AIHealthTool) {
  const err = toolErrorRate(tool)
  if (err === null) return 'text-dimmed'
  if (err >= 0.5) return 'text-ink-red'
  if (err >= 0.1) return 'text-ink-yellow'
  return ''
}

function budgetTone(pct: number | null) {
  if (pct === null) return 'text-muted'
  if (pct >= 100) return 'text-ink-red'
  if (pct >= 80) return 'text-ink-yellow'
  return 'text-muted'
}

function qualityScoreTone(score: number | null) {
  if (score === null) return 'text-dimmed'
  if (score < 0.8) return 'text-ink-red'
  return ''
}

function loopRateTone(rate: number, sampled: number) {
  if (sampled <= 0 || rate === 0) return 'text-dimmed'
  if (rate > 0.1) return 'text-ink-red'
  return ''
}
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
          <div>
            <dt class="text-meta text-muted">任务一次命中率</dt>
            <dd class="mt-1">
              <div class="figure" :class="oneShotRate === null ? 'text-dimmed' : oneShotRate < 0.5 ? 'text-ink-red' : ''">
                {{ formatPercent(oneShotRate) }}
              </div>
              <p class="mt-0.5 text-meta text-muted tabular-nums">共 {{ formatCount(metrics.slotfill.total) }} 次</p>
            </dd>
          </div>

          <div>
            <dt class="text-meta text-muted">草稿确认率</dt>
            <dd class="mt-1">
              <div class="figure" :class="confirmRate === null ? 'text-dimmed' : confirmRate < 0.5 ? 'text-ink-red' : ''">
                {{ formatPercent(confirmRate) }}
              </div>
              <p class="mt-0.5 text-meta text-muted tabular-nums">
                {{ formatCount(draftsConfirmedTotal) }} / {{ formatCount(metrics.execution.drafts_total) }} 张
              </p>
            </dd>
          </div>

          <div>
            <dt class="text-meta text-muted">低风险直执</dt>
            <dd class="mt-1">
              <div class="figure" :class="zeroTone(metrics.execution.direct_actions)">
                {{ formatCount(metrics.execution.direct_actions) }}
              </div>
              <p class="mt-0.5 text-meta tabular-nums" :class="undoRate !== null && undoRate >= 0.3 ? 'text-ink-red' : 'text-muted'">
                撤回 {{ formatCount(metrics.execution.direct_undone) }}（{{ formatPercent(undoRate) }}）
              </p>
            </dd>
          </div>

          <div>
            <dt class="text-meta text-muted">主动提醒转化</dt>
            <dd class="mt-1">
              <div class="figure" :class="actionRate === null ? 'text-dimmed' : ''">
                {{ formatPercent(actionRate) }}
              </div>
              <p class="mt-0.5 text-meta text-muted tabular-nums">
                {{ formatCount(metrics.proactive.reminders_acted) }} / {{ formatCount(metrics.proactive.reminders_sent) }} 条
              </p>
            </dd>
          </div>

          <div>
            <dt class="text-meta text-muted">估算模型花费</dt>
            <dd class="mt-1">
              <div class="figure" :class="Number(metrics.latency_and_cost.estimated_cost_yuan || 0) === 0 ? 'text-dimmed' : ''">
                {{ formatCostYuan(metrics.latency_and_cost.estimated_cost_yuan) }}
              </div>
              <p class="mt-0.5 text-meta tabular-nums" :class="budgetTone(metrics.latency_and_cost.daily_budget_used_pct)">
                今日预算 {{ formatBudgetPct(metrics.latency_and_cost.daily_budget_used_pct) }}
              </p>
            </dd>
          </div>

          <div>
            <dt class="text-meta text-muted">首字延迟 p50</dt>
            <dd class="mt-1">
              <div class="figure" :class="metrics.latency_and_cost.first_reply_p50_ms === null ? 'text-dimmed' : ''">
                {{ formatLatencyMs(metrics.latency_and_cost.first_reply_p50_ms) }}
              </div>
              <p class="mt-0.5 text-meta text-muted tabular-nums">
                p95 {{ formatLatencyMs(metrics.latency_and_cost.first_reply_p95_ms) }}
              </p>
            </dd>
          </div>
        </dl>

        <section data-testid="ai-health-funnel">
          <h2 class="sec">槽位命中与任务执行漏斗<span class="font-normal text-dimmed">一次命中、草稿流转与低风险直执</span></h2>
          <ReportMix v-if="slotMix.length" :parts="slotMix" class="mb-4" />
          <div class="grid gap-x-12 gap-y-6 md:grid-cols-2">
            <div>
              <h3 class="mb-2 text-meta font-medium text-muted">槽位解析结果</h3>
              <dl class="divide-y divide-default border-y border-default text-sm tabular-nums" data-testid="ai-health-slotfill">
                <div class="flex items-center justify-between py-2">
                  <dt class="text-muted">解析总次数</dt>
                  <dd class="font-medium" :class="zeroTone(metrics.slotfill.total)">{{ formatCount(metrics.slotfill.total) }}</dd>
                </div>
                <div class="flex items-center justify-between py-2">
                  <dt class="text-muted">直接执行</dt>
                  <dd :class="zeroTone(metrics.slotfill.direct)">{{ formatCount(metrics.slotfill.direct) }}</dd>
                </div>
                <div class="flex items-center justify-between py-2">
                  <dt class="text-muted">生成草稿</dt>
                  <dd :class="zeroTone(metrics.slotfill.draft)">{{ formatCount(metrics.slotfill.draft) }}</dd>
                </div>
                <div class="flex items-center justify-between py-2">
                  <dt class="text-muted">需要点选确认</dt>
                  <dd :class="zeroTone(metrics.slotfill.choice)">{{ formatCount(metrics.slotfill.choice) }}</dd>
                </div>
                <div class="flex items-center justify-between py-2">
                  <dt class="text-muted">缺少必填信息</dt>
                  <dd :class="zeroTone(metrics.slotfill.missing)">{{ formatCount(metrics.slotfill.missing) }}</dd>
                </div>
                <div class="flex items-center justify-between py-2">
                  <dt class="text-muted">条件冲突</dt>
                  <dd :class="metrics.slotfill.conflict > 0 ? 'text-ink-yellow' : 'text-dimmed'">{{ formatCount(metrics.slotfill.conflict) }}</dd>
                </div>
                <div class="flex items-center justify-between py-2">
                  <dt class="text-muted">解析出错</dt>
                  <dd :class="metrics.slotfill.error > 0 ? 'text-ink-red' : 'text-dimmed'">{{ formatCount(metrics.slotfill.error) }}</dd>
                </div>
              </dl>
            </div>

            <div>
              <h3 class="mb-2 text-meta font-medium text-muted">任务执行漏斗</h3>
              <dl class="divide-y divide-default border-y border-default text-sm tabular-nums" data-testid="ai-health-execution">
                <div class="flex items-center justify-between py-2">
                  <dt class="text-muted">员工对话轮次</dt>
                  <dd class="font-medium" :class="zeroTone(metrics.execution.chat_turns)">{{ formatCount(metrics.execution.chat_turns) }}</dd>
                </div>
                <div class="flex items-center justify-between py-2">
                  <dt class="text-muted">起草草稿总数</dt>
                  <dd :class="zeroTone(metrics.execution.drafts_total)">{{ formatCount(metrics.execution.drafts_total) }}</dd>
                </div>
                <div class="flex items-center justify-between py-2">
                  <dt class="text-muted">直接确认 / 改过再确认</dt>
                  <dd :class="zeroTone(draftsConfirmedTotal)">
                    {{ formatCount(metrics.execution.drafts_confirmed) }} / {{ formatCount(metrics.execution.drafts_confirmed_modified) }}
                  </dd>
                </div>
                <div class="flex items-center justify-between py-2">
                  <dt class="text-muted">被拒绝</dt>
                  <dd :class="metrics.execution.drafts_rejected > 0 ? 'text-ink-yellow' : 'text-dimmed'">{{ formatCount(metrics.execution.drafts_rejected) }}</dd>
                </div>
                <div class="flex items-center justify-between py-2">
                  <dt class="text-muted">过期未处理</dt>
                  <dd :class="zeroTone(metrics.execution.drafts_expired)">{{ formatCount(metrics.execution.drafts_expired) }}</dd>
                </div>
                <div class="flex items-center justify-between py-2">
                  <dt class="text-muted">低风险直执</dt>
                  <dd :class="zeroTone(metrics.execution.direct_actions)">{{ formatCount(metrics.execution.direct_actions) }}</dd>
                </div>
                <div class="flex items-center justify-between py-2">
                  <dt class="text-muted">直执后撤回</dt>
                  <dd :class="metrics.execution.direct_undone > 0 ? 'text-ink-red' : 'text-dimmed'">
                    {{ formatCount(metrics.execution.direct_undone) }}
                    <span v-if="undoRate !== null" class="text-muted">（{{ formatPercent(undoRate) }}）</span>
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
            <div>
              <dt class="text-muted">触发事件</dt>
              <dd class="mt-0.5" :class="zeroTone(metrics.proactive.events_total)">{{ formatCount(metrics.proactive.events_total) }} 件</dd>
            </div>
            <div>
              <dt class="text-muted">后台运行（成功 / 失败）</dt>
              <dd class="mt-0.5">
                <span :class="zeroTone(metrics.proactive.runs_succeeded)">{{ formatCount(metrics.proactive.runs_succeeded) }}</span>
                /
                <span :class="metrics.proactive.runs_failed > 0 ? 'text-ink-red' : 'text-dimmed'">{{ formatCount(metrics.proactive.runs_failed) }}</span>
                <span v-if="runSuccessRate !== null" class="text-muted">（{{ formatPercent(runSuccessRate) }}）</span>
              </dd>
            </div>
            <div>
              <dt class="text-muted">提醒已处理 / 已发出</dt>
              <dd class="mt-0.5">
                <span :class="zeroTone(metrics.proactive.reminders_acted)">{{ formatCount(metrics.proactive.reminders_acted) }}</span>
                /
                <span :class="zeroTone(metrics.proactive.reminders_sent)">{{ formatCount(metrics.proactive.reminders_sent) }}</span>
                <span v-if="actionRate !== null" class="text-muted">（{{ formatPercent(actionRate) }}）</span>
              </dd>
            </div>
            <div>
              <dt class="text-muted">队列积压 / 死信失败</dt>
              <dd class="mt-0.5">
                <span :class="metrics.proactive.backlog_pending > 0 ? 'text-ink-yellow' : 'text-dimmed'">{{ formatCount(metrics.proactive.backlog_pending) }}</span>
                /
                <span :class="metrics.proactive.dead_letter_failed > 0 ? 'text-ink-red' : 'text-dimmed'">{{ formatCount(metrics.proactive.dead_letter_failed) }}</span>
              </dd>
            </div>
          </dl>
        </section>

        <section data-testid="ai-health-latency-cost">
          <h2 class="sec">响应延迟与模型用量<span class="font-normal text-dimmed">响应分位、缓存命中与估算成本</span></h2>
          <dl class="grid grid-cols-2 gap-x-12 gap-y-2 border-y border-default py-3 text-sm tabular-nums sm:grid-cols-4">
            <div>
              <dt class="text-muted">首字延迟（p50 / p90 / p95）</dt>
              <dd class="mt-0.5">
                {{ formatLatencyMs(metrics.latency_and_cost.first_reply_p50_ms) }} /
                {{ formatLatencyMs(metrics.latency_and_cost.first_reply_p90_ms) }} /
                {{ formatLatencyMs(metrics.latency_and_cost.first_reply_p95_ms) }}
              </dd>
            </div>
            <div>
              <dt class="text-muted">完整响应（p50 / p95）</dt>
              <dd class="mt-0.5">
                {{ formatLatencyMs(metrics.latency_and_cost.total_p50_ms) }} /
                {{ formatLatencyMs(metrics.latency_and_cost.total_p95_ms) }}
              </dd>
            </div>
            <div>
              <dt class="text-muted">输入 / 缓存命中</dt>
              <dd class="mt-0.5">
                {{ formatTokens(metrics.latency_and_cost.input_tokens) }} /
                {{ formatTokens(metrics.latency_and_cost.cache_hit_tokens) }}
                <span v-if="inputCacheRate !== null" class="text-muted">（{{ formatPercent(inputCacheRate) }}）</span>
              </dd>
            </div>
            <div>
              <dt class="text-muted">输出 / 估算花费</dt>
              <dd class="mt-0.5">
                {{ formatTokens(metrics.latency_and_cost.output_tokens) }} ·
                {{ formatCostYuan(metrics.latency_and_cost.estimated_cost_yuan) }}
              </dd>
            </div>
          </dl>
        </section>

        <section data-testid="ai-health-online-quality">
          <h2 class="sec">在线抽样质量与上下文<span class="font-normal text-dimmed">抽样忠实度、相关性、循环检测与上下文占用</span></h2>
          <EmptyState v-if="metrics.online_quality.sampled_turns === 0" title="这段时间还没有在线抽样记录" />
          <template v-else>
            <dl class="grid grid-cols-2 gap-x-12 gap-y-2 border-y border-default py-3 text-sm tabular-nums sm:grid-cols-4" data-testid="ai-health-online-quality-summary">
              <div>
                <dt class="text-muted">抽样 / 评分轮次</dt>
                <dd class="mt-0.5">
                  <span :class="zeroTone(metrics.online_quality.sampled_turns)">{{ formatCount(metrics.online_quality.sampled_turns) }}</span>
                  /
                  <span :class="zeroTone(metrics.online_quality.judged_turns)">{{ formatCount(metrics.online_quality.judged_turns) }}</span>
                </dd>
              </div>
              <div>
                <dt class="text-muted">平均忠实度</dt>
                <dd class="mt-0.5" :class="qualityScoreTone(metrics.online_quality.avg_faithfulness)">
                  {{ formatPercent(metrics.online_quality.avg_faithfulness) }}
                </dd>
              </div>
              <div>
                <dt class="text-muted">平均相关性</dt>
                <dd class="mt-0.5" :class="qualityScoreTone(metrics.online_quality.avg_relevancy)">
                  {{ formatPercent(metrics.online_quality.avg_relevancy) }}
                </dd>
              </div>
              <div>
                <dt class="text-muted">工具循环率 / 上下文占用</dt>
                <dd class="mt-0.5">
                  <span :class="loopRateTone(metrics.online_quality.loop_rate, metrics.online_quality.sampled_turns)">
                    {{ formatPercent(metrics.online_quality.loop_rate) }}
                  </span>
                  ·
                  <span :class="metrics.online_quality.avg_context_utilization_pct >= 80 ? 'text-ink-yellow' : ''">
                    {{ formatContextUtilPct(metrics.online_quality.avg_context_utilization_pct) }}
                  </span>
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
                  <tr
                    v-for="day in metrics.online_quality.daily_trend"
                    :key="day.date"
                    class="row-hover border-t border-default"
                  >
                    <th scope="row" class="px-3 py-2 text-left font-normal whitespace-nowrap">{{ day.date }}</th>
                    <td class="px-3 text-right whitespace-nowrap">
                      {{ formatCount(day.sampled_turns) }} / {{ formatCount(day.judged_turns) }}
                    </td>
                    <td class="px-3 text-right" :class="qualityScoreTone(day.avg_faithfulness)">
                      {{ formatPercent(day.avg_faithfulness) }}
                    </td>
                    <td class="px-3 text-right" :class="qualityScoreTone(day.avg_relevancy)">
                      {{ formatPercent(day.avg_relevancy) }}
                    </td>
                    <td class="px-3 text-right" :class="loopRateTone(day.loop_rate, day.sampled_turns)">
                      {{ formatPercent(day.loop_rate) }}
                    </td>
                    <td class="px-3 text-right whitespace-nowrap">
                      {{ formatContextUtilPct(day.avg_context_utilization_pct) }}
                    </td>
                  </tr>
                </tbody>
              </table>
            </div>
          </template>
        </section>

        <section data-testid="ai-health-tools">
          <div class="mt-6 mb-2 flex flex-wrap items-center justify-between gap-2">
            <h2 class="sec mt-0! mb-0!">高频与异常工具<span class="font-normal text-dimmed">调用量前 20 项</span></h2>
            <ViewTabs
              v-if="sortedTools.length"
              v-model="toolSortMode"
              :items="toolSortTabs"
              label="工具排序"
              testid="ai-health-tools-sort"
            />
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
                <tr
                  v-for="tool in sortedTools"
                  :key="tool.tool_name"
                  class="row-hover border-t border-default"
                  :data-tool="tool.tool_name"
                >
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
