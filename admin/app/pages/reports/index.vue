<script setup lang="ts">
import type { MonthDay } from '~/components/MonthColumns.vue'
import { moneyByKind } from '~/utils/colorDay'
import type { MonthFigures } from '~/utils/report'

// 这个月（DESIGN.md 三个景别）：一个大数，下面每天一根柱，颜色是做了什么；再用一段话说这个月怎么样、谁做得多，
// 最后是各张报表的子页面链接。每块只在当前员工有权限、数也取到时出现；取不到不挡进入下面的报表。
definePageMeta({ permission: REPORT_PERMISSIONS, title: '报表', workbench: true })

const api = useApi()
const { can } = useMe()
const { kinds: itemKinds, load: loadItemKinds } = useItemKinds()
const visible = computed(() => reportCatalog.filter(r => can(r.permission)))

const REPORT_GROUPS: { key: string, label: string, keys: string[] }[] = [
  { key: 'revenue', label: '营收与欠款', keys: ['business', 'items', 'debts'] },
  { key: 'cards', label: '卡项与储值', keys: ['cards', 'stored-value', 'card-balances'] },
  { key: 'people', label: '员工与客源', keys: ['staff', 'wages', 'sources', 'trends', 'usage'] }
]

const reportGroups = computed(() => {
  const byKey = new Map(visible.value.map(r => [r.key, r]))
  const used = new Set<string>()
  const out: { key: string, label: string, items: typeof visible.value }[] = []
  for (const group of REPORT_GROUPS) {
    const items = group.keys.map(k => byKey.get(k)).filter((r): r is NonNullable<typeof r> => !!r)
    if (items.length) {
      for (const item of items) used.add(item.key)
      out.push({ key: group.key, label: group.label, items })
    }
  }
  const rest = visible.value.filter(r => !used.has(r.key))
  if (rest.length) out.push({ key: 'other', label: '其他', items: rest })
  return out
})

const figures = ref<Partial<MonthFigures>>({})
const linkFigures = ref<Record<string, string>>({})
const days = ref<MonthDay[]>([])
const picked = ref('')
const monthLabel = computed(() => days.value.length ? `${Number(days.value[0]!.day.slice(5, 7))} 月到今天的实收` : '')
const daysInMonth = computed(() => days.value.length ? Number(addDays(`${addMonths(days.value[0]!.day.slice(0, 7), 1)}-01`, -1).slice(8)) : 0)
const rank = ref<{ key: string, name: string, value: number, display: string }[]>([])
const brief = computed(() => monthBrief(figures.value))
// 几个请求都回来后再一起出简报、走势和两栏，句子和版面不会边到边跳。
const ready = ref(false)

// 每天做了什么：项目报表只给一段日子的合计，有生意的日子一天查一次，几天一批，先查近的。
const PER_BATCH = 6

async function loadParts(current: () => boolean) {
  // 颜色先到，再按颜色分钱。
  await loadItemKinds()
  const todo = days.value.filter(day => day.revenue > 0).map(day => day.day).reverse()
  for (let i = 0; i < todo.length; i += PER_BATCH) {
    const got = await Promise.all(todo.slice(i, i + PER_BATCH).map(async (day) => {
      const { data } = await api.POST('/api/ops/get_item_report', { body: { from: day, to: day } })
      return [day, data && moneyByKind(data.rows, itemKinds.value)] as const
    }))
    if (!current()) return
    const parts = new Map(got)
    days.value = days.value.map(day => parts.get(day.day) ? { ...day, parts: parts.get(day.day) } : day)
  }
}

// 营业日都没读到时，本月的数一个也算不出来：原地给「重试」，不留一片空白。
const failed = ref('')
const loadGuard = useRequestGuard()
const storeToday = useStoreToday()

async function load() {
  const current = loadGuard.next()
  const today = (await storeToday.load())?.business_date
  if (!current()) return
  if (!today) {
    failed.value = storeToday.error.value
    return
  }
  failed.value = ''
  const range = { from: monthStart(today), to: today }
  const keys = new Set(visible.value.map(r => r.key))
  const merge = (patch: Partial<MonthFigures>) => {
    figures.value = { ...figures.value, ...patch }
  }
  const link = (key: string, value: string) => {
    linkFigures.value = { ...linkFigures.value, [key]: value }
  }
  const jobs: Promise<unknown>[] = []

  const fetchInto = <R extends { data?: unknown }>(key: string, req: () => Promise<R>, apply: (data: NonNullable<R['data']>) => void) => {
    if (!keys.has(key)) return
    jobs.push(req().then((r) => {
      if (r.data) apply(r.data as NonNullable<R['data']>)
    }))
  }

  fetchInto('business', () => api.POST('/api/ops/get_business_report', { body: { granularity: 'day', ...range } }), (data) => {
    merge({ revenue: data.totals.service_revenue, cardSales: data.totals.sales_revenue, guests: data.totals.guest_total })
    link('business', yuan(data.totals.service_revenue))
    const byDay = new Map(data.rows.map(row => [row.period, row]))
    const list: MonthDay[] = []
    for (let d = range.from; d <= today; d = addDays(d, 1)) list.push({ day: d, revenue: Number(byDay.get(d)?.service_revenue ?? 0), guests: Number(byDay.get(d)?.guest_total ?? 0) })
    days.value = list
    picked.value = today
  })
  fetchInto('business', () => api.POST('/api/ops/get_business_report', { body: { granularity: 'day', ...samePeriodLastMonth(today) } }), (data) => {
    merge({ lastRevenue: data.totals.service_revenue, lastCardSales: data.totals.sales_revenue })
  })
  fetchInto('sources', () => api.POST('/api/ops/get_customer_source_report', { body: range }), (data) => {
    const top = data.rows.filter(row => row.source_name && row.new_customers > 0).sort((a, b) => b.new_customers - a.new_customers)[0]
    merge({ newCustomers: data.totals.new_customers, topSource: top?.source_name ?? null })
    link('sources', `${data.totals.new_customers} 人`)
  })
  fetchInto('cards', () => api.POST('/api/ops/get_card_report', { body: range }), (data) => {
    merge({ cardsOpened: data.totals.open_count })
    link('cards', `开卡 ${data.totals.open_count} 张`)
  })
  fetchInto('debts', () => api.POST('/api/ops/debt_summary', { body: {} }), (data) => {
    merge({ debtCount: data.outstanding_count, debtAmount: data.outstanding })
    link('debts', `未还 ${yuan(data.outstanding)}`)
  })
  fetchInto('items', () => api.POST('/api/ops/get_item_report', { body: range }), (data) => {
    const paid = [...data.rows].sort((a, b) => Number(b.paid) - Number(a.paid)).filter(row => Number(row.paid) > 0)
    if (paid[0]) link('items', `${paid[0].item_name}最多`)
  })
  fetchInto('staff', () => api.POST('/api/ops/get_staff_report', { body: range }), (data) => {
    rank.value = data.rows
      .filter(row => row.staff && Number(row.item_performance) > 0)
      .map(row => ({ key: row.staff!.id, name: row.staff!.name, value: Number(row.item_performance), display: yuan(row.item_performance) }))
      .sort((a, b) => b.value - a.value)
      .slice(0, 5)
    link('staff', `项目业绩 ${yuan(data.totals.item_performance)}`)
  })
  await Promise.allSettled(jobs)
  if (!current()) return
  ready.value = true
  if (keys.has('items')) await loadParts(current)
}

onMounted(() => {
  void load()
})
</script>

<template>
  <div>
    <LoadError v-if="failed" class="mb-6" title="本月数据加载失败" :hint="failed" @retry="load()" />
    <ListSkeleton v-else-if="!ready" :rows="4" class="mb-6" />
    <MonthColumns v-if="ready && days.length" v-model="picked" :days="days" :days-in-month="daysInMonth" :total="yuan(figures.revenue ?? 0)" :label="monthLabel" />

    <div v-if="ready" class="grid gap-x-16 lg:grid-cols-2" :class="{ 'mt-10': days.length }">
      <ReportBrief :parts="brief" class="text-lead!" />
      <section v-if="rank.length > 1">
        <h2 class="font-display text-lead font-extrabold">谁做得多</h2>
        <ReportRank :rows="rank" class="mt-2" />
      </section>
    </div>

    <section v-if="visible.length">
      <h2 class="sr-only">全部报表</h2>
      <nav class="mt-12 grid gap-x-16 gap-y-8 border-t-2 border-inverted pt-6 xl:grid-cols-3" aria-label="报表" data-testid="report-list">
        <div v-for="group in reportGroups" :key="group.key" :data-report-group="group.key">
          <h3 v-if="reportGroups.length > 1" class="mb-2 font-display text-lead font-extrabold">{{ group.label }}</h3>
          <div class="flex flex-col">
            <PageLink
              v-for="r in group.items"
              :key="r.key"
              :to="`/reports/${r.key}`"
              :label="r.label"
              :description="r.description"
              :figure="linkFigures[r.key]"
            />
          </div>
        </div>
      </nav>
    </section>
    <EmptyState v-else title="没有可看的报表" hint="看报表要相应的权限，找老板开通" />
  </div>
</template>
