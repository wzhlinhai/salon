<script setup lang="ts">
import type { components } from '~/utils/api'
import type { ReportRange } from '~/utils/report'

// 卡内余额：期末卡里还有多少、这段时间充进来和用掉各多少，下面每种卡一行，按余额从多到少先列 3 种。两张对账表（每种卡、每天）收着。
type CardReport = components['schemas']['CardReport']
type CardRow = components['schemas']['CardReportRow']
type Stored = components['schemas']['StoredValueReport']
type StoredRow = Omit<components['schemas']['StoredValueDay'], 'business_date'>
type Part = 'all' | 'principal' | 'bonus'
const props = defineProps<{ range: ReportRange }>()
const api = useApi()
const body = (r: ReportRange) => ({ body: { from: r.from, to: r.to } })
const { data: stored, loading, failed, load } = useRangeData<Stored>('report-stored', () => props.range, r => api.POST('/api/ops/get_stored_value_report', body(r)))
const { data: cards, failed: cardsFailed, load: loadCards } = useRangeData<CardReport>('report-cards', () => props.range, r => api.POST('/api/ops/get_card_report', body(r)))

const add = (...values: string[]) => values.reduce((sum, v) => sum + cents(v), 0) / 100
const closing = computed(() => stored.value ? add(stored.value.totals.closing_principal, stored.value.totals.closing_bonus) : 0)
const flows = computed(() => {
  const t = stored.value?.totals
  if (!t) return []
  return [
    { key: 'in', name: '充入', value: add(t.added_principal, t.added_bonus, t.upgrade_principal, t.upgrade_bonus) },
    { key: 'out', name: '消费', value: add(t.consumed_principal, t.consumed_bonus) },
    { key: 'refund', name: '退卡', value: add(t.refunded_principal, t.refunded_bonus) }
  ].filter(row => row.key !== 'refund' || row.value > 0).map(row => ({ ...row, display: yuanFixed(row.value) }))
})

// 这段时间没有进出、期末也空了的卡不列。
const SHORT = 3
const all = ref(false)
const kinds = computed(() => (cards.value?.rows ?? [])
  .filter(r => Object.entries(r).some(([key, v]) => key !== 'card_type' && Number(v) !== 0))
  .sort((a, b) => cents(b.ending_balance) - cents(a.ending_balance) || b.ending_counts - a.ending_counts)
  .map((r) => {
    const sold = add(r.open_principal, r.recharge_principal, r.upgrade)
    const used = add(r.consumed_principal, r.consumed_bonus)
    return {
      id: r.card_type.id,
      name: r.card_type.name,
      moves: [r.open_count ? `开 ${r.open_count} 张` : '', sold ? `收 ${yuan(sold)}` : '', used ? `用 ${yuan(used)}` : '', r.count_used ? `扣 ${r.count_used} 次` : '', r.refund_count ? `退 ${r.refund_count} 张` : ''].filter(Boolean).join('，') || '无变动',
      left: [Number(r.ending_balance) ? yuanFixed(r.ending_balance) : '', r.ending_counts ? `${r.ending_counts} 次` : ''].filter(Boolean).join('，') || '—'
    }
  }))

const cardColumns = ([
  ['open_count', '开卡张数'], ['open_principal', '开卡本金'], ['open_bonus', '开卡赠送'], ['recharge_principal', '充值本金'], ['recharge_bonus', '充值赠送'], ['upgrade', '升级补差'],
  ['consumed_principal', '耗卡本金'], ['consumed_bonus', '耗卡赠送'], ['count_used', '扣次次数'], ['count_amount', '扣次金额'], ['refund_count', '退卡张数'], ['refund_amount', '退卡金额'],
  ['ending_balance', '期末余额'], ['ending_counts', '剩余次数']
] as const).map(([key, label]) => ({ key, label, always: key === 'ending_balance' }))

function cardCells(r: Omit<CardRow, 'card_type'>): Record<string, string> {
  return Object.fromEntries(cardColumns.map(({ key }) => {
    const value = r[key]
    return [key, typeof value === 'number' ? (value ? String(value) : '') : yuanCell(value)]
  }))
}

// 每天的表可以只看本金或只看赠送。
const part = ref<Part>('all')
const parts: { key: Part, label: string }[] = [{ key: 'all', label: '本金加赠送' }, { key: 'principal', label: '仅本金' }, { key: 'bonus', label: '仅赠送' }]
const dayColumns = [
  { key: 'opening', label: '期初', always: true }, { key: 'added', label: '充入', always: true }, { key: 'upgrade', label: '升级补差' }, { key: 'consumed', label: '耗卡', always: true },
  { key: 'refunded', label: '退卡' }, { key: 'adjusted', label: '调整' }, { key: 'closing', label: '期末', always: true }
] as const

function dayCells(r: StoredRow): Record<string, string> {
  return Object.fromEntries(dayColumns.map(({ key }) => {
    const p = r[`${key}_principal`]
    const b = r[`${key}_bonus`]
    return [key, yuanCell(part.value === 'principal' ? p : part.value === 'bonus' ? b : add(p, b).toFixed(2))]
  }))
}
</script>

<template>
  <HomeWidget id="cards" title="卡内余额" data-testid="report-cards" :aria-busy="loading">
    <LoadError v-if="failed && !stored" whole title="储值数据加载失败" :hint="failed" @retry="load()" />
    <FigureSkeleton v-else-if="!stored" />
    <template v-else>
      <p class="mt-1 text-sum font-semibold tabular-nums" data-figure="closing"><MoneyText :value="closing" whole /></p>
      <p class="text-base text-dimmed tabular-nums">本金 {{ yuan(stored.totals.closing_principal) }}<template v-if="!zeroText(stored.totals.closing_bonus)">，赠送 {{ yuan(stored.totals.closing_bonus) }}</template></p>
      <ReportRank :rows="flows" class="mt-6" />
    </template>
    <LoadError v-if="cardsFailed && !cards" class="mt-6" title="卡项数据加载失败" :hint="cardsFailed" @retry="loadCards()" />
    <template v-else-if="cards">
      <ul v-if="kinds.length" class="mt-6 border-t border-line text-base tabular-nums" data-testid="card-rows">
        <li v-for="k in all ? kinds : kinds.slice(0, SHORT)" :key="k.id" class="flex items-center gap-4 border-b border-line last:border-0 py-2.5" :data-card-row="k.name">
          <span class="min-w-0 flex-1"><span class="block truncate font-medium">{{ k.name }}</span><span class="block truncate text-meta text-dimmed">{{ k.moves }}</span></span>
          <span class="shrink-0 text-right" data-col="left">{{ k.left }}</span>
        </li>
      </ul>
      <button v-if="kinds.length > SHORT" type="button" class="mt-1 flex h-10 items-center gap-1.5 text-sm text-muted hover:text-default" :aria-expanded="all" data-testid="card-rows-toggle" @click="all = !all">{{ all ? '收起' : `展开全部 ${kinds.length} 种` }}<UIcon name="i-lucide-chevron-down" class="size-4 transition-transform motion-reduce:transition-none" :class="all && 'rotate-180'" aria-hidden="true" /></button>
      <ReportTable title="卡项对账" first="卡类型" :columns="cardColumns" :rows="cards.rows.map(r => ({ key: r.card_type.id, label: r.card_type.name, cells: cardCells(r) }))" :totals="cardCells(cards.totals)" testid="card-table" />
    </template>
    <ReportTable v-if="stored" class="mt-0!" title="每日余额" first="日期" :columns="[...dayColumns]" :rows="[...stored.rows].reverse().map(r => ({ key: r.business_date, label: `${r.business_date.slice(5)} ${weekdayOf(r.business_date)}`, cells: dayCells(r) }))" :totals="dayCells(stored.totals)" testid="stored-value-table">
      <ViewTabs v-model="part" :items="parts" label="统计口径" testid="stored-value-part" />
    </ReportTable>
  </HomeWidget>
</template>
