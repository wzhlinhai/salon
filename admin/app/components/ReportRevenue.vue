<script setup lang="ts">
import type { components } from '~/utils/api'
import type { Bar } from '~/components/BarColumns.vue'
import type { StripItem } from '~/components/FigureStrip.vue'
import type { ReportRange } from '~/utils/report'

// 营业：顶上一条关键数字（实收、客数、客单价、新客，和上一段比），下面每天一根柱占三分之二宽，右边是钱怎么收进来的。
// 主图和明细表可以换成近 12 个月；数字条、收款方式和其余各区仍按页面的时间范围。移到某一根柱上，收款方式跟着看那一天（月）。
type Report = components['schemas']['BusinessReport']
type Row = components['schemas']['BusinessReportRow']
const props = defineProps<{ range: ReportRange, today: string, newcomers?: components['schemas']['CustomerSourceReport']['totals'] }>()
const months = defineModel<boolean>('months', { required: true })

const api = useApi()
const fetchReport = (range: ReportRange) => api.POST('/api/ops/get_business_report', { body: range })
const { data, loading, failed, load } = useRangeData<Report>('report-revenue', () => props.range, fetchReport)
const against = computed(() => compareRange(props.range, props.today))
// 上一段可能超出本人能查的时间窗口，查不到就不比。
const { data: before } = useRangeData<Report>('report-before', () => against.value.range, fetchReport)
// 只选了一天时一根柱子看不出什么，图上画到那天为止的 14 天；查不到就不画。
const single = computed(() => props.range.from === props.range.to)
const recentRange = computed<ReportRange>(() => ({ granularity: 'day', from: addDays(props.range.to, -13), to: props.range.to }))
const { data: recent } = useRangeData<Report>('report-recent', () => recentRange.value, range => single.value ? fetchReport(range) : Promise.resolve({}))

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

// shown 是明细表看的那份，charted 是图上画的那份，totals 是页面所选范围的合计。
const shown = computed(() => months.value ? year.value : data.value)
const charted = computed(() => months.value ? year.value : single.value ? recent.value : data.value)
const totals = computed(() => data.value?.totals)
const at = ref<string | null>(null)
watch(charted, () => {
  at.value = null
})
const hovered = computed(() => charted.value?.rows.find(r => r.period === at.value))
const spanName = computed(() => presetOf(props.range, props.today) || rangeText(props.range, props.today))
const periodName = (period: string) => months.value ? monthLabel(period) : `${dayLabel(period)} ${weekdayOf(period)}`

const perGuest = (row: Pick<Row, 'service_revenue' | 'guest_total'>) => Number(row.guest_total) >= 1 ? Math.round(Number(row.service_revenue) / Number(row.guest_total)) : 0

// 和上一段差多少：上一段没读到就不比，上一段是 0 只写差多少、不写百分比。
function versus(now: number, past: number, write: (value: number) => string) {
  const diff = now - past
  const pct = percentChange(String(now), String(past))
  return `${against.value.label}${diff ? `${diff > 0 ? '多' : '少'} ${write(Math.abs(diff))}` : '持平'}${diff && pct ? `，${Math.abs(pct)}%` : ''}`
}

const strip = computed<StripItem[]>(() => {
  const now = totals.value
  const past = before.value?.totals
  if (!now) return []
  const unit = perGuest(now)
  const unitBefore = past ? perGuest(past) : 0
  const fresh = props.newcomers
  return [
    { key: 'service_revenue', label: `${spanName.value}实收`, money: now.service_revenue, note: past && versus(cents(now.service_revenue) / 100, cents(past.service_revenue) / 100, yuan) },
    { key: 'guest_total', label: '客数', text: formatGuest(now.guest_total), unit: '位', note: past && versus(Number(now.guest_total), Number(past.guest_total), value => `${formatGuest(String(value))} 位`) },
    { key: 'per_guest', label: '客单价', text: unit ? yuan(unit) : '', note: unit && unitBefore ? versus(unit, unitBefore, yuan) : '' },
    { key: 'newcomers', label: '新客', text: fresh && countText(fresh.new_customers), unit: '位', note: fresh?.returning ? `其中 ${countText(fresh.returning)} 位再次到店` : '' }
  ]
})

const bars = computed<Bar[]>(() => {
  const rows = charted.value?.rows ?? []
  return rows.map((r) => {
    const day = Number(r.period.slice(8))
    const label = months.value ? `${Number(r.period.slice(5))}月` : rows.length <= 31 ? String(day) : day === 1 || day === 15 ? chartDay(r.period) : ''
    return { key: r.period, label, value: Math.max(0, Number(r.service_revenue)), title: `${periodName(r.period)}，${yuan(r.service_revenue)}`, current: r.period === (months.value ? props.today.slice(0, 7) : single.value ? props.range.to : props.today) }
  })
})
const chartTitle = computed(() => months.value ? '近 12 个月实收' : single.value ? '近 14 天实收' : '每日实收')
// 图上方一句：移到哪根就写哪根，平时写最高的那根。
const caption = computed(() => {
  const row = hovered.value
  if (row) return [periodName(row.period), yuan(row.service_revenue), `${formatGuest(row.guest_total)} 位顾客`, `结账 ${countText(row.checkout_count)} 单`].join('，')
  const top = bars.value.reduce<Bar | undefined>((best, bar) => bar.value > (best?.value ?? 0) ? bar : best, undefined)
  return top ? `最高 ${top.title}` : '暂无实收'
})

// 钱怎么收进来的：现场收的和卡、团购、挂账抵的放在一起排；没用过的不列。
const methods = computed(() => {
  const t = hovered.value ?? totals.value
  if (!t) return []
  return [...t.on_site, ...t.non_site]
    .filter(m => Number(m.amount))
    .sort((a, b) => Number(b.amount) - Number(a.amount))
    .map(m => ({ key: m.method, name: m.label, value: Number(m.amount), display: yuanFixed(m.amount) }))
})
// 收款合计不只是左边的实收时（含正好抵平的），把由哪几样组成写出来；只有实收就不重复。
const sources = computed(() => {
  const t = hovered.value ?? totals.value
  const all = t && moneySources(t)
  return all && (all.total !== Number(t.service_revenue) || all.parts.length > 1) ? [{ label: '收款合计', value: all.total }, ...all.parts] : []
})

const voided = computed(() => (hovered.value ?? totals.value)?.void_count)

const columns = computed(() => [
  { key: 'service_revenue', label: '实收', always: true },
  ...[...(shown.value?.totals.on_site ?? []), ...(shown.value?.totals.non_site ?? [])].map(m => ({ key: m.method, label: m.label })),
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
    checkout_count: row.checkout_count ? countText(row.checkout_count) : '',
    void_count: row.void_count ? countText(row.void_count) : ''
  }
}

// 表里新的在上，图仍按时间从左到右。
const tableRows = computed(() => [...(shown.value?.rows ?? [])].reverse().map(r => ({ key: r.period, label: months.value ? monthLabel(r.period) : `${r.period.slice(5)} ${weekdayOf(r.period)}`, cells: cells(r) })))
</script>

<template>
  <section class="space-y-6" data-testid="report-revenue" :aria-busy="loading">
    <LoadError v-if="failed && !data" whole title="营业数据加载失败" :hint="failed" @retry="load()" />
    <ReportRevenueSkeleton v-else-if="!totals" />
    <template v-else>
      <FigureStrip :items="strip" data-testid="report-strip" />
      <div class="grid gap-6 min-[60rem]:grid-cols-[minmax(0,2fr)_minmax(0,1fr)]" data-columns>
        <BoxSection :title="chartTitle">
          <template #aside>
            <ViewTabs :model-value="months ? 'months' : 'days'" track small label="实收的看法" :items="[{ key: 'days', label: '每日' }, { key: 'months', label: '近 12 个月' }]" @update:model-value="months = $event === 'months'" />
          </template>
          <LoadError v-if="months && yearFailed && !year" title="营业数据加载失败" :hint="yearFailed" @retry="loadYear()" />
          <FigureSkeleton v-else-if="months && !year" bare chart :rows="0" />
          <template v-else>
            <p class="min-h-6 text-sm text-muted tabular-nums" data-testid="revenue-caption">{{ caption }}</p>
            <BarColumns v-if="bars.length > 1" v-model:at="at" :bars="bars" labels class="mt-4 h-72" />
          </template>
        </BoxSection>
        <BoxSection title="收款方式">
          <template v-if="hovered" #aside><span class="text-muted">{{ periodName(hovered.period) }}</span></template>
          <EmptyState v-if="!methods.length" title="暂无收款" />
          <ReportRank v-else class="mt-0!" :rows="methods" />
          <dl v-if="sources.length" class="mt-4 tabular-nums" data-testid="money-sources">
            <div v-for="(row, i) in sources" :key="row.label" class="flex items-center justify-between text-base" :class="i ? 'min-h-9 ps-4 text-muted' : 'min-h-11 border-t border-line font-medium'"><dt>{{ row.label }}</dt><dd>{{ yuanFixed(row.value) }}</dd></div>
          </dl>
          <p v-if="voided" class="mt-4 flex min-h-11 items-center justify-between border-t border-line text-base"><span class="text-muted">撤单</span><span class="font-medium tabular-nums">{{ voided }} 单</span></p>
        </BoxSection>
      </div>
      <ReportTable v-if="shown" class="rounded-card border border-fill-hover px-5 py-2" :title="months ? '每月明细' : '每日明细'" :first="months ? '月份' : '日期'" :columns="columns" :rows="tableRows" :totals="cells(shown.totals)" testid="business-table" />
    </template>
  </section>
</template>
