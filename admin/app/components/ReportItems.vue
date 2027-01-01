<script setup lang="ts">
import type { components } from '~/utils/api'
import type { ReportRange } from '~/utils/report'
import { MONEY_KIND_LABELS, moneyByKind } from '~/utils/colorDay'

// 项目收入：一根按类别分段的横条，下面是收得最多的几个项目；原价、折扣、卡付这些对账用的在明细表里。
type Report = components['schemas']['ItemReport']
type Row = components['schemas']['ItemReportRow']
const props = defineProps<{ range: ReportRange }>()
const api = useApi()
const { kinds } = useItemKinds()
const { data, loading, failed, load } = useRangeData<Report>('report-items', () => props.range, r => api.POST('/api/ops/get_item_report', { body: { from: r.from, to: r.to } }))
const TOP = 6

const rows = computed(() => [...(data.value?.rows ?? [])].sort((a, b) => Number(b.paid) - Number(a.paid)))
// 收得最多的一类颜色最深，往后依次变浅，和下面的横条同一种蓝。
const SHADES = [100, 62, 42, 28, 18]
const mix = computed(() => moneyByKind(rows.value, kinds.value)
  .toSorted((a, b) => b.value - a.value)
  .map((part, i) => ({ label: MONEY_KIND_LABELS[part.kind], value: part.value, color: `color-mix(in oklab, var(--color-chart-2) ${SHADES[i] ?? 18}%, var(--color-page))` })))
const ranked = computed(() => rows.value.filter(r => Number(r.paid) > 0).slice(0, TOP).map(r => ({ key: r.item_id, name: r.item_name, value: Number(r.paid), display: yuanFixed(r.paid) })))
const note = computed(() => {
  const t = data.value?.totals
  if (!t) return ''
  const off = (cents(t.line_price) - cents(t.paid)) / 100
  return [t.designated ? `指定 ${countText(t.designated)} 次` : '', off > 0 ? `折扣 ${yuan(off)}` : ''].filter(Boolean).join('，')
})

const columns = [
  { key: 'times', label: '次数', always: true }, { key: 'designated', label: '指定' }, { key: 'line_price', label: '原价', always: true }, { key: 'paid', label: '实收', always: true },
  { key: 'card_paid', label: '其中卡付' }, { key: 'groupbuy_paid', label: '其中团购' }, { key: 'count_paid', label: '其中扣次' }, { key: 'performance', label: '业绩' }
]

function cells(r: Omit<Row, 'item_id' | 'item_kind' | 'item_name'>): Record<string, string> {
  return {
    times: r.times ? countText(r.times) : '', designated: r.designated ? countText(r.designated) : '', line_price: yuanCell(r.line_price), paid: yuanCell(r.paid),
    card_paid: yuanCell(r.card_paid), groupbuy_paid: yuanCell(r.groupbuy_paid), count_paid: yuanCell(r.count_paid), performance: yuanCell(r.performance)
  }
}
</script>

<template>
  <ReportPanel id="items" title="项目收入" data-testid="report-items" :aria-busy="loading">
    <LoadError v-if="failed && !data" whole title="项目数据加载失败" :hint="failed" @retry="load()" />
    <FigureSkeleton v-else-if="!data" :rows="6" />
    <EmptyState v-else-if="!rows.length" title="所选期间暂无项目收入" />
    <template v-else>
      <!-- 合计金额就是上面的实收，这里只写做了多少次。 -->
      <p class="text-item font-semibold tabular-nums"><span data-figure="times">{{ countText(data.totals.times) }}</span> 次</p>
      <p v-if="note" class="text-sm text-dimmed tabular-nums">{{ note }}</p>
      <ReportMix v-if="mix.length > 1" :parts="mix" />
      <ReportRank :rows="ranked" class="mt-6" />
      <ReportTable class="mt-4" :title="`全部项目 ${rows.length} 个`" first="项目" :columns="columns" :rows="rows.map(r => ({ key: r.item_id, label: r.item_name, cells: cells(r) }))" :totals="cells(data.totals)" testid="item-table" />
    </template>
  </ReportPanel>
</template>
