<script setup lang="ts">
import type { components } from '~/utils/api'
import type { Bar } from '~/components/BarColumns.vue'
import type { ReportRange } from '~/utils/report'

// 营业：这段时间实收多少（整页唯一的大数字）、和上一段差多少、每天一根柱，占三分之二宽；右边是钱怎么收进来的。
// 主图可以换成近 12 个月，下面的明细表跟着换；其余各区仍按页面的时间范围。
type Report = components['schemas']['BusinessReport']
type Row = components['schemas']['BusinessReportRow']
const props = defineProps<{ range: ReportRange, today: string }>()
const months = defineModel<boolean>('months', { required: true })

const api = useApi()
const fetchReport = (range: ReportRange) => api.POST('/api/ops/get_business_report', { body: range })
const { data, loading, failed, load } = useRangeData<Report>('report-revenue', () => props.range, fetchReport)
const against = computed(() => compareRange(props.range, props.today))
// 上一段可能超出本人能查的时间窗口，查不到就不比。
const { data: before } = useRangeData<Report>('report-before', () => against.value.range, fetchReport)

const yearRange = computed<ReportRange>(() => ({ granularity: 'month', from: addMonths(props.today.slice(0, 7), -11), to: props.today.slice(0, 7) }))
const year = shallowRef<Report>()
const yearFailed = ref('')
const yearAction = useGuardedAction()

async function loadYear() {
  yearFailed.value = ''
  await yearAction.run(async (current) => {
    const res = await fetchReport(yearRange.value)
    if (!current()) return
    year.value = res.data
    if (!res.data) yearFailed.value = errorText(res.error)
  })
}

watch(months, (value) => {
  if (value && !year.value) void loadYear()
}, { immediate: true })

const shown = computed(() => months.value ? year.value : data.value)
const totals = computed(() => shown.value?.totals)
const at = ref<string | null>(null)
watch(shown, () => {
  at.value = null
})
const hovered = computed(() => shown.value?.rows.find(r => r.period === at.value))
const spanName = computed(() => months.value ? '近 12 个月' : presetOf(props.range, props.today) || rangeText(props.range, props.today))
const periodName = (period: string) => months.value ? monthLabel(period) : `${dayLabel(period)} ${weekdayOf(period)}`
const title = computed(() => `${hovered.value ? periodName(hovered.value.period) : spanName.value}实收`)

// 和上一段差多少钱、差百分之几：上一段没读到就不比，上一段是 0 只写金额。
const gap = computed(() => {
  if (months.value || !totals.value || !before.value) return null
  const now = totals.value.service_revenue
  const past = before.value.totals.service_revenue
  const diff = (cents(now) - cents(past)) / 100
  const pct = percentChange(now, past)
  return { amount: diff ? `${diff > 0 ? '多' : '少'} ${yuan(Math.abs(diff))}` : '持平', pct: diff && pct ? `${Math.abs(pct)}%` : '' }
})

const bars = computed<Bar[]>(() => {
  const rows = shown.value?.rows ?? []
  return rows.map((r) => {
    const day = Number(r.period.slice(8))
    const label = months.value ? `${Number(r.period.slice(5))}月` : rows.length <= 31 ? String(day) : day === 1 || day === 15 ? monthDay(r.period) : ''
    return { key: r.period, label, value: Math.max(0, Number(r.service_revenue)), title: `${periodName(r.period)}，${yuan(r.service_revenue)}`, current: r.period === (months.value ? props.today.slice(0, 7) : props.today) }
  })
})

const facts = computed(() => {
  const t = hovered.value ?? totals.value
  if (!t) return []
  const guests = Number(t.guest_total)
  return [
    { label: '客数', value: `${formatGuest(t.guest_total)} 位` },
    { label: '客单价', value: guests >= 1 ? yuan(Math.round(Number(t.service_revenue) / guests)) : '' },
    { label: '办卡充值', value: zeroText(t.sales_revenue) ? '' : yuan(t.sales_revenue) },
    { label: '撤单', value: t.void_count ? `${t.void_count} 单` : '' }
  ].filter(fact => fact.value)
})

// 钱怎么收进来的：现场收的和卡、团购、挂账抵的放在一起排；没用过的不列。
const methods = computed(() => {
  const t = hovered.value ?? totals.value
  if (!t) return []
  return [...t.on_site, ...t.non_site]
    .filter(m => Number(m.amount) > 0)
    .sort((a, b) => Number(b.amount) - Number(a.amount))
    .map(m => ({ key: m.method, name: m.label, value: Number(m.amount), display: yuanFixed(m.amount) }))
})
const extras = computed(() => {
  const t = hovered.value ?? totals.value
  if (!t) return []
  return [
    { label: '挂账还款', value: t.debt_repayment },
    { label: '售后退款', value: t.aftersale_refund }
  ].filter(row => !zeroText(row.value))
})

const columns = computed(() => [
  { key: 'service_revenue', label: '实收', always: true },
  ...[...(totals.value?.on_site ?? []), ...(totals.value?.non_site ?? [])].map(m => ({ key: m.method, label: m.label })),
  { key: 'debt_repayment', label: '挂账还款' },
  { key: 'aftersale_refund', label: '售后退款' },
  { key: 'sales_revenue', label: '办卡充值', always: true },
  { key: 'guest_total', label: '客数', always: true },
  { key: 'checkout_count', label: '结账单', always: true },
  { key: 'void_count', label: '撤单' }
])

function cells(row: Row): Record<string, string> {
  return {
    service_revenue: yuanCell(row.service_revenue),
    ...Object.fromEntries([...row.on_site, ...row.non_site].map(m => [m.method, yuanCell(m.amount)])),
    debt_repayment: yuanCell(row.debt_repayment),
    aftersale_refund: yuanCell(row.aftersale_refund),
    sales_revenue: yuanCell(row.sales_revenue),
    guest_total: Number(row.guest_total) ? formatGuest(row.guest_total) : '',
    checkout_count: row.checkout_count ? String(row.checkout_count) : '',
    void_count: row.void_count ? String(row.void_count) : ''
  }
}

// 表里新的在上，图仍按时间从左到右。
const tableRows = computed(() => [...(shown.value?.rows ?? [])].reverse().map(r => ({ key: r.period, label: months.value ? monthLabel(r.period) : `${r.period.slice(5)} ${weekdayOf(r.period)}`, cells: cells(r) })))
</script>

<template>
  <section data-testid="report-revenue" :aria-busy="loading">
    <LoadError v-if="(months ? yearFailed : failed) && !shown" whole title="营业数据加载失败" :hint="months ? yearFailed : failed" @retry="months ? loadYear() : load()" />
    <div v-else-if="!shown || !totals" class="home-two items-start min-[60rem]:grid-cols-[minmax(0,2fr)_minmax(0,1fr)]!">
      <HomeWidget :title="title"><FigureSkeleton large chart :rows="0" /></HomeWidget>
      <HomeWidget title="收款方式"><FigureSkeleton :rows="4" /></HomeWidget>
    </div>
    <template v-else>
      <div class="home-two items-start min-[60rem]:grid-cols-[minmax(0,2fr)_minmax(0,1fr)]!">
        <HomeWidget :title="title">
          <template #aside>
            <span class="flex gap-4">
              <button v-for="[value, label] in ([[false, '每日'], [true, '近 12 个月']] as const)" :key="label" type="button" class="tap-area hover:text-default" :class="months === value && 'font-medium text-default'" :aria-pressed="months === value" @click="months = value">{{ label }}</button>
            </span>
          </template>
          <p class="mt-1 text-amount font-semibold tracking-tight tabular-nums" data-figure="service_revenue"><MoneyText :value="(hovered ?? totals).service_revenue" /></p>
          <p class="min-h-6 text-base text-muted tabular-nums" data-testid="revenue-gap">
            <template v-if="hovered">{{ formatGuest(hovered.guest_total) }} 位顾客，结账 {{ hovered.checkout_count }} 单</template>
            <template v-else-if="gap">{{ against.label }}<b class="ms-1.5 font-semibold text-default">{{ gap.amount }}</b><template v-if="gap.pct">，{{ gap.pct }}</template></template>
          </p>
          <BarColumns v-if="bars.length > 1" v-model:at="at" :bars="bars" labels class="mt-6 h-90" />
        </HomeWidget>
        <HomeWidget title="收款方式">
          <EmptyState v-if="!methods.length" title="暂无收款" />
          <ReportRank v-else :rows="methods" />
          <dl class="mt-4">
            <div v-for="fact in facts" :key="fact.label" class="flex min-h-11 items-center justify-between border-t border-line text-base"><dt class="text-muted">{{ fact.label }}</dt><dd class="font-medium tabular-nums">{{ fact.value }}</dd></div>
            <div v-for="row in extras" :key="row.label" class="flex min-h-11 items-center justify-between border-t border-line text-base"><dt class="text-muted">{{ row.label }}</dt><dd class="tabular-nums">{{ yuanFixed(row.value) }}</dd></div>
          </dl>
        </HomeWidget>
      </div>
      <ReportTable :title="months ? '每月明细' : '每日明细'" :first="months ? '月份' : '日期'" :columns="columns" :rows="tableRows" :totals="cells(totals)" testid="business-table" />
    </template>
  </section>
</template>
