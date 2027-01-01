<script setup lang="ts">
import type { components } from '~/utils/api'
import type { StripItem } from '~/components/FigureStrip.vue'

// 一个人一个月做了什么，一笔一笔列出来；业绩、客数这些合计交给页面顶上的数字条。看不到工资的人（commission）多给一格预计提成，看不到考勤的人（lines）多给一格服务项次；wide：独占一行。
type Schema = components['schemas']
const props = defineProps<{ month: string, today: string, staffId: string, commission?: boolean, lines?: boolean, wide?: boolean }>()
const figures = defineModel<StripItem[]>('figures')
const api = useApi()
const report = ref<Schema['StaffReportRow'] | null>(null)
const loadError = ref('')
const action = useGuardedAction()
const whose = () => [props.month, props.staffId]
const kept = useKept('staff-performance', { report }, whose)
const PAGE = 50
// 旁边还有考勤时先列 5 笔，两栏差不多高；独占一行时多列几笔。
const short = computed(() => props.wide ? 8 : 5)

const range = computed(() => monthRange(props.month, props.today))
const records = useCursorList<Schema['PerformanceEntry']>(async (before) => {
  const { data, error } = await api.POST('/api/ops/list_performance', { body: { date_from: range.value.from, date_to: range.value.to, staff_id: props.staffId, limit: PAGE, before_id: before } })
  return { data: data?.entries, error }
}, { pageSize: PAGE, keep: { name: 'staff-records', params: whose } })
const all = ref(false)
const shown = computed(() => all.value ? records.items.value : records.items.value.slice(0, short.value))

async function load() {
  loadError.value = ''
  void records.reload()
  await action.run(async (current) => {
    const { data, error } = await api.POST('/api/ops/get_staff_report', { body: { ...range.value, staff_id: props.staffId } })
    if (!current()) return
    if (!data) kept.drop()
    if (data) {
      report.value = data.rows.find(row => row.staff?.id === props.staffId) ?? data.totals
      kept.save()
    } else loadError.value = errorText(error)
  })
}

onMounted(load)
watch(() => [props.month, props.staffId], () => {
  report.value = null
  all.value = false
  void load()
})
onDataChanged(['orders'], load)

// 看不到工资的人在这里看预计提成：是 0 时问一声是不是还没设提成方案，不让人以为这个月没有提成。
const noScheme = ref(false)
const schemeGuard = useRequestGuard()
watch([() => props.commission && report.value?.commission_total, range], async ([total]) => {
  const current = schemeGuard.next()
  noScheme.value = false
  if (!total || !zeroText(total)) return
  const { data } = await api.POST('/api/ops/list_commissions', { body: { date_from: range.value.from, date_to: range.value.to, staff_id: props.staffId, limit: 1 } })
  if (current()) noScheme.value = !!data?.scheme_missing
}, { immediate: true })

const some = (text: string, value: string | number) => Number(value) ? text : ''
watchEffect(() => {
  const r = report.value
  if (!r && !loadError.value) {
    figures.value = undefined
    return
  }
  const note = r ? '' : '加载失败'
  const times = r ? some(`${countText(r.service_item_lines)} 次`, r.service_item_lines) : ''
  const list: StripItem[] = [
    { key: 'performance', label: '项目业绩', money: r?.item_performance, note: r ? some(`其中卡金 ${yuan(r.card_performance)}`, r.card_performance) : note },
    // 客数只算主做的人：只做协助的是 0，写「—」，免得和服务项次对不上。
    { key: 'guests', label: '服务顾客', text: r ? some(formatGuest(r.guest_total), r.guest_total) : undefined, unit: '位', note: r ? [Number(r.guest_total) ? some(`指定 ${formatGuest(r.guest_designated)} 位`, r.guest_designated) : '本月没有主做', props.lines ? '' : some(`服务 ${times}`, r.service_item_lines)].filter(Boolean).join('，') : note }
  ]
  if (props.commission) {
    const unset = !!r && noScheme.value && zeroText(r.commission_total)
    list.splice(1, 0, { key: 'commission', label: '预计提成', money: unset ? undefined : r?.commission_total, note: unset ? '未设置提成方案' : note })
  }
  if (props.lines) list.push({ key: 'lines', label: '服务项次', text: r ? some(countText(r.service_item_lines), r.service_item_lines) : undefined, unit: '次', note })
  figures.value = list
})
// 数字条里没有的两样，有才写。
const facts = computed(() => {
  const r = report.value
  if (!r) return []
  return [
    { label: '耗卡业绩', value: r.consume_performance },
    { label: '销售业绩', value: r.sale_performance }
  ].filter(fact => !zeroText(fact.value))
})

// 一个人身兼几职时，同样的项目这次做的是大工还是助理，提成不一样，所以每笔写明岗位。
const positions = ref(new Map<string, string>())
const keptPositions = useKept('positions', { positions })

onMounted(async () => {
  const { data } = await api.POST('/api/ops/list_positions', { body: {} })
  if (!data) return keptPositions.drop()
  positions.value = new Map(data.items.map(p => [p.id, p.name]))
  keptPositions.save()
})

const PURCHASE = { first: '首购', repeat: '复购' } as const
const dayText = (date: string) => date === props.today ? '今天' : dayLabel(date)

function how(e: Schema['PerformanceEntry']) {
  if (e.kind === 'sale') return performanceMethodNames[e.method]
  const job = e.position_id && positions.value.get(e.position_id)
  return `${job ? `${job}，` : ''}${performanceMethodNames[e.method]} ${yuan(e.paid_amount)} × ${e.ratio}%${e.category_ratio !== 100 ? ` × 类别 ${e.category_ratio}%` : ''}`
}
</script>

<template>
  <BoxSection title="业绩明细" data-testid="staff-month">
    <LoadError v-if="loadError && !report" title="业绩加载失败" :hint="loadError" class="mb-4" @retry="load()" />
    <dl v-if="facts.length" class="mb-3 flex flex-wrap gap-x-10 gap-y-3 tabular-nums">
      <div v-for="fact in facts" :key="fact.label"><dt class="text-meta text-dimmed">{{ fact.label }}</dt><dd class="text-figure font-medium">{{ yuan(fact.value) }}</dd></div>
    </dl>
    <div data-testid="staff-recent">
      <ListSkeleton v-if="records.loading.value && !records.items.value.length" :rows="4" />
      <EmptyState v-else-if="!records.items.value.length" title="本月暂无业绩" />
      <ul v-else class="-mt-2">
        <li v-for="e in shown" :key="e.id" class="grid grid-cols-[4.5rem_minmax(0,1fr)_auto] items-baseline gap-x-3 border-b border-line last:border-0 py-2.5 text-base">
          <span class="text-meta text-dimmed tabular-nums">{{ dayText(e.business_date) }}</span>
          <span class="min-w-0"><span class="block truncate font-medium">{{ e.item_name ?? commissionSourceNames[e.kind] }}<span v-if="e.purchase" class="tag ms-2">{{ PURCHASE[e.purchase] }}</span><span v-if="e.reversal" class="tag ms-2">冲回</span></span><span class="block truncate text-meta text-dimmed tabular-nums">{{ how(e) }}</span></span>
          <span class="tabular-nums" :class="e.reversal && 'text-dimmed'">{{ e.reversal ? '−' : '' }}{{ yuanFixed(e.amount) }}</span>
        </li>
      </ul>
      <ShowAll v-model="all" :total="records.items.value.length" :short="short" :more="records.hasMore.value" unit="笔" />
      <UButton v-if="all && records.hasMore.value" :loading="records.loading.value" size="sm" color="neutral" variant="ghost" class="mt-2" @click="records.loadMore">加载更多</UButton>
    </div>
  </BoxSection>
</template>
