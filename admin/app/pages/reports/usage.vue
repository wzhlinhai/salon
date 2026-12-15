<script setup lang="ts">
// 使用指标（#246，DESIGN.md 报表页）：评估新系统和 AI 有没有用。先一段话说结论，再三块：
// AI 草稿的结果、开单到结账用了多久、员工问 AI 时多快有回答和模型用了多少。只有次数和时间，不列顾客。
import type { components } from '~/utils/api'

definePageMeta({ permission: 'report.view', title: '使用指标', description: '草稿按起草的营业日算；开单到结账只算现场结账的单，补录和撤单不算。' })

type Metrics = components['schemas']['UsageMetrics']
type RunKind = components['schemas']['ModelUsageKind']['run_kind']

const api = useApi()
const { today, range, report, loading, failed, retry } = useDayReport<Metrics>((from, to) => api.POST('/api/ops/get_usage_metrics', { body: { from, to } }))

const runKindNames: Record<RunKind, string> = {
  chat: '员工对话', store: '门店运行', staff: '员工运行', digest: '简报', classifier: '分类', compaction: '压缩历史', memory: '记忆', delegate: '子任务', online_eval: '在线评测'
}

// 秒数写成「x 分 y 秒」；不到一分钟只写秒。
function minutes(seconds: number | null | undefined) {
  if (seconds === null || seconds === undefined) return '—'
  const s = Math.round(seconds)
  if (s < 60) return `${s} 秒`
  const m = Math.floor(s / 60)
  const rest = s % 60
  return rest ? `${m} 分 ${rest} 秒` : `${m} 分`
}

// 毫秒写成秒，保留一位小数。
function seconds(ms: number | null | undefined) {
  if (ms === null || ms === undefined) return '—'
  return `${(ms / 1000).toFixed(1)} 秒`
}

function count(value: number) {
  return value.toLocaleString('zh-CN')
}

function percent(part: number, whole: number) {
  return whole ? `${Math.round((part / whole) * 100)}%` : '—'
}

const drafts = computed(() => report.value?.drafts)
const checkout = computed(() => report.value?.checkout_durations)
const chat = computed(() => report.value?.ai.chat)
const usage = computed(() => report.value?.ai.model_usage)
const checkoutDays = computed(() => checkout.value?.days.filter(d => d.orders > 0) ?? [])

// 顶上一段话：草稿几成被确认、开单到结账多久、问 AI 多快有回答。
const brief = computed(() => {
  if (!report.value) return []
  const { parts, say, bold } = briefWriter()
  const d = report.value.drafts.total
  if (d.total) {
    say('这段时间 AI 起草了 ')
    bold(count(d.total), undefined, 'total')
    say(' 张草稿，')
    bold(percent(d.confirmed + d.confirmed_modified, d.total))
    say(' 被确认（其中改过再确认的 ')
    bold(count(d.confirmed_modified))
    say(' 张），拒绝 ')
    bold(count(d.rejected))
    say(' 张，过期未处理 ')
    bold(count(d.expired))
    say(' 张。')
  } else say('这段时间 AI 没有起草草稿。')
  const c = report.value.checkout_durations.total
  if (c.orders) {
    say('开单到结账一般 ')
    bold(minutes(c.median_seconds))
    say('，九成的单在 ')
    bold(minutes(c.p90_seconds))
    say(' 以内。')
  }
  const t = report.value.ai.chat
  if (t.turns) {
    say('员工问了 AI ')
    bold(count(t.turns))
    say(' 次')
    if (t.first_reply_median_ms !== null) {
      say('，一般 ')
      bold(seconds(t.first_reply_median_ms))
      say(' 开始回答')
    }
    if (t.failures) {
      say('，')
      bold(count(t.failures), 'down')
      say(' 次没答出来')
    }
    say('。')
  }
  return parts
})

function cell(value: number) {
  return value === 0 ? 'text-dimmed' : ''
}
</script>

<template>
  <div class="space-y-4">
    <PageActions>
      <UButton to="/reports/ai-health" color="neutral" variant="outline" size="sm" data-testid="link-ai-health">AI 健康度</UButton>
    </PageActions>

    <ReportRangeBar v-if="today" v-model="range" :today="today" day-only />

    <LoadError v-if="failed && !report" title="使用指标加载失败" @retry="retry" />

    <template v-if="report">
      <ReportBrief :parts="brief" :class="loading && 'opacity-60'" />

      <section>
        <h2 class="sec">AI 草稿处理结果<span class="font-normal text-dimmed">按任务类型</span></h2>
        <EmptyState v-if="!drafts?.rows.length" title="这段时间没有草稿" />
        <div v-else class="overflow-x-auto">
          <table class="w-full text-sm tabular-nums" data-testid="usage-drafts">
            <thead class="border-b border-default text-sm text-muted">
              <tr>
                <th scope="col" class="sticky left-0 bg-page px-3 py-2 text-left font-normal">任务类型</th>
                <th scope="col" class="px-3 text-right font-normal whitespace-nowrap">直接确认</th>
                <th scope="col" class="px-3 text-right font-normal whitespace-nowrap">改过再确认</th>
                <th scope="col" class="px-3 text-right font-normal whitespace-nowrap">拒绝</th>
                <th scope="col" class="px-3 text-right font-normal whitespace-nowrap">过期</th>
                <th scope="col" class="px-3 text-right font-normal whitespace-nowrap">待确认</th>
                <th scope="col" class="px-3 text-right font-normal whitespace-nowrap">合计</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="row in drafts.rows" :key="row.operation" class="border-t border-default" :data-operation="row.operation">
                <th scope="row" class="sticky left-0 bg-page px-3 py-2 text-left font-normal whitespace-nowrap">{{ row.title }}</th>
                <td class="px-3 text-right" :class="cell(row.confirmed)" data-col="confirmed">{{ count(row.confirmed) }}</td>
                <td class="px-3 text-right" :class="cell(row.confirmed_modified)" data-col="confirmed_modified">{{ count(row.confirmed_modified) }}</td>
                <td class="px-3 text-right" :class="cell(row.rejected)" data-col="rejected">{{ count(row.rejected) }}</td>
                <td class="px-3 text-right" :class="cell(row.expired)" data-col="expired">{{ count(row.expired) }}</td>
                <td class="px-3 text-right" :class="cell(row.pending)" data-col="pending">{{ count(row.pending) }}</td>
                <td class="px-3 text-right" data-col="total">{{ count(row.total) }}</td>
              </tr>
            </tbody>
            <tfoot class="font-semibold">
              <tr class="border-y border-default" data-testid="usage-drafts-total">
                <th scope="row" class="sticky left-0 bg-page px-3 py-2 text-left">合计</th>
                <td class="px-3 text-right" data-col="confirmed">{{ count(drafts.total.confirmed) }}</td>
                <td class="px-3 text-right" data-col="confirmed_modified">{{ count(drafts.total.confirmed_modified) }}</td>
                <td class="px-3 text-right" data-col="rejected">{{ count(drafts.total.rejected) }}</td>
                <td class="px-3 text-right" data-col="expired">{{ count(drafts.total.expired) }}</td>
                <td class="px-3 text-right" data-col="pending">{{ count(drafts.total.pending) }}</td>
                <td class="px-3 text-right" data-col="total">{{ count(drafts.total.total) }}</td>
              </tr>
            </tfoot>
          </table>
        </div>
      </section>

      <section>
        <h2 class="sec">开单到结账时长<span class="font-normal text-dimmed">每日中位数和 90% 以内</span></h2>
        <EmptyState v-if="!checkoutDays.length" art="chart" title="这段时间没有结账的单" />
        <div v-else class="overflow-x-auto">
          <table class="w-full text-sm tabular-nums" data-testid="usage-checkout">
            <thead class="border-b border-default text-sm text-muted">
              <tr>
                <th scope="col" class="sticky left-0 bg-page px-3 py-2 text-left font-normal">营业日</th>
                <th scope="col" class="px-3 text-right font-normal whitespace-nowrap">结账单数</th>
                <th scope="col" class="px-3 text-right font-normal whitespace-nowrap">中位数</th>
                <th scope="col" class="px-3 text-right font-normal whitespace-nowrap">90% 以内</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="day in checkoutDays" :key="day.day" class="border-t border-default" :data-day="day.day">
                <th scope="row" class="sticky left-0 bg-page px-3 py-2 text-left font-normal whitespace-nowrap">{{ formatDate(day.day) }}</th>
                <td class="px-3 text-right" data-col="orders">{{ count(day.orders) }}</td>
                <td class="px-3 text-right whitespace-nowrap">{{ minutes(day.median_seconds) }}</td>
                <td class="px-3 text-right whitespace-nowrap">{{ minutes(day.p90_seconds) }}</td>
              </tr>
            </tbody>
            <tfoot class="font-semibold">
              <tr class="border-y border-default" data-testid="usage-checkout-total">
                <th scope="row" class="sticky left-0 bg-page px-3 py-2 text-left">整段</th>
                <td class="px-3 text-right" data-col="orders">{{ count(checkout!.total.orders) }}</td>
                <td class="px-3 text-right whitespace-nowrap">{{ minutes(checkout!.total.median_seconds) }}</td>
                <td class="px-3 text-right whitespace-nowrap">{{ minutes(checkout!.total.p90_seconds) }}</td>
              </tr>
            </tfoot>
          </table>
        </div>
      </section>

      <section>
        <h2 class="sec">AI 提问<span class="font-normal text-dimmed">按提问次数统计</span></h2>
        <EmptyState v-if="!chat?.turns" title="这段时间没人问 AI" />
        <dl v-else class="grid grid-cols-2 gap-x-12 gap-y-2 text-sm tabular-nums sm:grid-cols-3" data-testid="usage-chat">
          <div><dt class="text-muted">提问</dt><dd>{{ count(chat.turns) }} 次<span v-if="chat.failures" class="text-muted">，{{ count(chat.failures) }} 次没答出来</span></dd></div>
          <div><dt class="text-muted">首次响应（中位数 / 90% 以内）</dt><dd>{{ seconds(chat.first_reply_median_ms) }} / {{ seconds(chat.first_reply_p90_ms) }}</dd></div>
          <div><dt class="text-muted">完整响应（中位数 / 90% 以内）</dt><dd>{{ seconds(chat.total_median_ms) }} / {{ seconds(chat.total_p90_ms) }}</dd></div>
          <div><dt class="text-muted">每问一次调模型</dt><dd>一般 {{ chat.model_calls_median ?? '—' }} 次，共 {{ count(chat.model_calls) }} 次</dd></div>
        </dl>
      </section>

      <section>
        <h2 class="sec">模型用量<span class="font-normal text-dimmed">所有 AI 运行，单位 token</span></h2>
        <EmptyState v-if="!usage?.by_run_kind.length" art="chart" title="这段时间没有调用模型" />
        <div v-else class="overflow-x-auto">
          <table class="w-full text-sm tabular-nums" data-testid="usage-model">
            <thead class="border-b border-default text-sm text-muted">
              <tr>
                <th scope="col" class="sticky left-0 bg-page px-3 py-2 text-left font-normal">用途</th>
                <th scope="col" class="px-3 text-right font-normal whitespace-nowrap">调用</th>
                <th scope="col" class="px-3 text-right font-normal whitespace-nowrap">失败</th>
                <th scope="col" class="px-3 text-right font-normal whitespace-nowrap">输入</th>
                <th scope="col" class="px-3 text-right font-normal whitespace-nowrap">其中缓存命中</th>
                <th scope="col" class="px-3 text-right font-normal whitespace-nowrap">输出</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="row in usage.by_run_kind" :key="row.run_kind" class="border-t border-default" :data-run-kind="row.run_kind">
                <th scope="row" class="sticky left-0 bg-page px-3 py-2 text-left font-normal whitespace-nowrap">{{ runKindNames[row.run_kind] }}</th>
                <td class="px-3 text-right" data-col="calls">{{ count(row.calls) }}</td>
                <td class="px-3 text-right" :class="cell(row.failures)" data-col="failures">{{ count(row.failures) }}</td>
                <td class="px-3 text-right" data-col="input_tokens">{{ count(row.input_tokens) }}</td>
                <td class="px-3 text-right text-muted" data-col="cached_input_tokens">{{ count(row.cached_input_tokens) }}</td>
                <td class="px-3 text-right" data-col="output_tokens">{{ count(row.output_tokens) }}</td>
              </tr>
            </tbody>
            <tfoot class="font-semibold">
              <tr class="border-y border-default" data-testid="usage-model-total">
                <th scope="row" class="sticky left-0 bg-page px-3 py-2 text-left">合计</th>
                <td class="px-3 text-right" data-col="calls">{{ count(usage.total.calls) }}</td>
                <td class="px-3 text-right" data-col="failures">{{ count(usage.total.failures) }}</td>
                <td class="px-3 text-right" data-col="input_tokens">{{ count(usage.total.input_tokens) }}</td>
                <td class="px-3 text-right text-muted" data-col="cached_input_tokens">{{ count(usage.total.cached_input_tokens) }}</td>
                <td class="px-3 text-right" data-col="output_tokens">{{ count(usage.total.output_tokens) }}</td>
              </tr>
            </tfoot>
          </table>
        </div>
      </section>
    </template>
  </div>
</template>
