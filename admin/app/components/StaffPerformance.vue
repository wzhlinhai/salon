<script setup lang="ts">
import type { components } from '~/utils/api'

// 一个人一个月做了什么：业绩、客数，下面是一笔一笔的记录。lead 为真时业绩用大数字（看不到工资的人）；wide 为真时占满一行，数字在左、记录在右。
type Schema = components['schemas']
const props = defineProps<{ month: string, today: string, staffId: string, lead?: boolean, wide?: boolean }>()
const api = useApi()
const report = ref<Schema['StaffReportRow'] | null>(null)
const loadError = ref('')
const action = useGuardedAction()
const whose = () => [props.month, props.staffId]
const kept = useKept('staff-performance', { report }, whose)
const PAGE = 50
// 旁边还有工资和考勤时先列 3 笔，两栏差不多高；独占一行时多列几笔。
const short = computed(() => props.wide ? 8 : 3)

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
watch([() => props.lead && report.value?.commission_total, range], async ([total]) => {
  const current = schemeGuard.next()
  noScheme.value = false
  if (!total || !zeroText(total)) return
  const { data } = await api.POST('/api/ops/list_commissions', { body: { date_from: range.value.from, date_to: range.value.to, staff_id: props.staffId, limit: 1 } })
  if (current()) noScheme.value = !!data?.scheme_missing
}, { immediate: true })

const facts = computed(() => {
  const r = report.value
  if (!r) return []
  return [
    // 客数只算主做的人：只做协助的是 0，不写，免得和下面的项次对不上。
    { label: '服务顾客', value: Number(r.guest_total) ? `${formatGuest(r.guest_total)} 位` : '' },
    { label: '指定', value: Number(r.guest_designated) ? `${formatGuest(r.guest_designated)} 位` : '' },
    { label: '服务项次', value: r.service_item_lines ? `${countText(r.service_item_lines)} 次` : '' },
    { label: '其中卡金', value: zeroText(r.card_performance) ? '' : yuan(r.card_performance) },
    { label: '耗卡业绩', value: zeroText(r.consume_performance) ? '' : yuan(r.consume_performance) },
    { label: '销售业绩', value: zeroText(r.sale_performance) ? '' : yuan(r.sale_performance) },
    { label: '预计提成', value: !props.lead ? '' : noScheme.value && zeroText(r.commission_total) ? '未设置' : yuan(r.commission_total) }
  ].filter(fact => fact.value)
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
  <section :class="wide && 'home-two items-start'" data-testid="staff-month">
    <div class="ruled min-w-0">
      <h2 class="text-lead font-semibold">项目业绩</h2>
      <LoadError v-if="loadError && !report" title="业绩加载失败" :hint="loadError" @retry="load()" />
      <FigureSkeleton v-else-if="!report" :large="lead" :rows="0" />
      <template v-else>
        <p class="font-semibold tracking-tight tabular-nums" :class="lead ? 'mt-3 text-amount' : 'mt-3 text-item'" data-testid="staff-performance"><MoneyText :value="report.item_performance" /></p>
        <dl class="mt-3 flex flex-wrap gap-x-10 gap-y-3 tabular-nums">
          <div v-for="fact in facts" :key="fact.label"><dt class="text-meta text-dimmed">{{ fact.label }}</dt><dd class="text-figure font-medium">{{ fact.value }}</dd></div>
        </dl>
      </template>
    </div>

    <div class="min-w-0" :class="!wide && 'mt-6'" data-testid="staff-recent">
      <ListSkeleton v-if="records.loading.value && !records.items.value.length" :rows="4" />
      <EmptyState v-else-if="!records.items.value.length" title="本月暂无业绩" />
      <ul v-else>
        <li v-for="e in shown" :key="e.id" class="grid grid-cols-[4.5rem_minmax(0,1fr)_auto] items-baseline gap-x-3 border-b border-line last:border-0 py-2.5 text-base">
          <span class="text-meta text-dimmed tabular-nums">{{ dayText(e.business_date) }}</span>
          <span class="min-w-0"><span class="block truncate font-medium">{{ e.item_name ?? commissionSourceNames[e.kind] }}<span v-if="e.purchase" class="tag ms-2">{{ PURCHASE[e.purchase] }}</span><span v-if="e.reversal" class="tag ms-2">冲回</span></span><span class="block truncate text-meta text-dimmed tabular-nums">{{ how(e) }}</span></span>
          <span class="tabular-nums" :class="e.reversal && 'text-dimmed'">{{ e.reversal ? '−' : '' }}{{ yuanFixed(e.amount) }}</span>
        </li>
      </ul>
      <ShowAll v-model="all" :total="records.items.value.length" :short="short" :more="records.hasMore.value" unit="笔" />
      <UButton v-if="all && records.hasMore.value" :loading="records.loading.value" size="sm" color="neutral" variant="ghost" class="mt-2" @click="records.loadMore">加载更多</UButton>
    </div>
  </section>
</template>
