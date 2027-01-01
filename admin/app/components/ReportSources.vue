<script setup lang="ts">
import type { components } from '~/utils/api'
import type { ReportRange } from '~/utils/report'

// 新客来源：第一次来结账的新客从哪来、几个后来又来了。未识别的顾客认不出是不是新客，单独写一句。
type Report = components['schemas']['CustomerSourceReport']
const props = defineProps<{ range: ReportRange }>()
// 页面顶上的数字条也要新客数，读到后交给页面，不再读一遍。
const totals = defineModel<Report['totals']>('totals')
const api = useApi()
const { data, loading, failed, load } = useRangeData<Report>('report-sources', () => props.range, r => api.POST('/api/ops/get_customer_source_report', { body: { from: r.from, to: r.to } }))
watch(data, (report) => {
  totals.value = report?.totals
}, { immediate: true })

const percent = (part: number, whole: number) => whole && part ? `${Math.round(part / whole * 100)}%` : ''
const rows = computed(() => [...(data.value?.rows ?? [])].sort((a, b) => b.new_customers - a.new_customers))
const nameOf = (name: string | null) => name ?? '未填来源'
const note = computed(() => {
  const t = data.value?.totals
  if (!t?.new_customers) return ''
  return [t.returning ? `${t.returning} 位再次到店，回头率 ${percent(t.returning, t.new_customers)}` : '暂无回头客', Number(t.revenue) ? `人均消费 ${yuan(Math.round(Number(t.revenue) / t.new_customers))}` : ''].filter(Boolean).join('，')
})
// 只有一种来源时画一根满条没有意思，写成一句。
const known = computed(() => rows.value.filter(r => r.new_customers))
const only = computed(() => known.value.length === 1 ? known.value[0]!.source_name === null ? '均未填来源' : `均来自${known.value[0]!.source_name}` : '')
const columns = [
  { key: 'new', label: '新客', always: true }, { key: 'share', label: '占比', always: true }, { key: 'returning', label: '回头客', always: true }, { key: 'rate', label: '回头率', always: true }, { key: 'revenue', label: '新客消费', always: true }
]

function cells(r: { new_customers: number, returning: number, revenue: string }): Record<string, string> {
  return { new: r.new_customers ? String(r.new_customers) : '', share: percent(r.new_customers, data.value?.totals.new_customers ?? 0), returning: r.returning ? String(r.returning) : '', rate: percent(r.returning, r.new_customers), revenue: yuanCell(r.revenue) }
}
</script>

<template>
  <ReportPanel id="sources" title="新客来源" data-testid="report-sources" :aria-busy="loading">
    <LoadError v-if="failed && !data" whole title="新客来源加载失败" :hint="failed" @retry="load()" />
    <FigureSkeleton v-else-if="!data" />
    <template v-else>
      <p class="text-item font-semibold tabular-nums"><span data-figure="new_customers">{{ countText(data.totals.new_customers) }}</span> 位新客</p>
      <p class="text-sm text-dimmed tabular-nums">{{ [note, only].filter(Boolean).join('，') }}</p>
      <ReportRank v-if="!only" class="mt-6" :rows="known.map(r => ({ key: r.source_id ?? '', name: nameOf(r.source_name), value: r.new_customers, display: `${r.new_customers} 位` }))" />
      <p v-if="data.unidentified_orders" class="mt-3 text-meta text-dimmed" data-testid="unidentified-orders">另有 {{ countText(data.unidentified_orders) }} 单顾客无手机号，无法判定是否新客，未计入</p>
      <ReportTable class="mt-4" title="来源明细" first="来源" :columns="columns" :rows="rows.map(r => ({ key: r.source_id ?? '', label: nameOf(r.source_name), cells: cells(r) }))" :totals="cells(data.totals)" testid="source-table" />
    </template>
  </ReportPanel>
</template>
