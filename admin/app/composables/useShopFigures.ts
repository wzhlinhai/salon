import type { components } from '~/utils/api'

type Schemas = components['schemas']
type Row = Schemas['BusinessReportRow']

// 今天页的经营数字：近一个月每天的实收、上月同期、近 12 个月、项目构成、新客来源、员工业绩。
// 各读各的，读不到的那块不出；没有 report.view、performance.view 的不读。
export function useShopFigures(date: () => string) {
  const api = useApi()
  const { can } = useMe()
  const days = ref<Row[]>([])
  const months = ref<Row[]>([])
  const month = ref<Row | null>(null)
  const lastMonth = ref<Row | null>(null)
  const items = ref<Schemas['ItemReportRow'][]>([])
  const sources = ref<Schemas['CustomerSourceReportRow'][]>([])
  const newGuests = ref<{ now: number, before: number | null } | null>(null)
  const stored = ref<Schemas['StoredValueTotals'] | null>(null)
  const debts = ref<{ amount: string, count: number } | null>(null)
  const staff = ref<Schemas['StaffReportRow'][]>([])
  const loaded = ref(false)
  const failed = ref('')
  const guard = useRequestGuard()

  async function load() {
    const today = date()
    if (!today) return
    const current = guard.next()
    const range = { from: monthStart(today), to: today }
    const before = samePeriodLastMonth(today)
    const report = can('report.view')
    const [daily, now, past, item, source, sourceBefore, value, debt, team] = await Promise.all([
      report ? api.POST('/api/ops/get_business_report', { body: { from: addDays(today, -30), to: today, granularity: 'day' } }) : null,
      report ? api.POST('/api/ops/get_business_report', { body: { ...range, granularity: 'day' } }) : null,
      report ? api.POST('/api/ops/get_business_report', { body: { ...before, granularity: 'day' } }) : null,
      report ? api.POST('/api/ops/get_item_report', { body: range }) : null,
      report ? api.POST('/api/ops/get_customer_source_report', { body: range }) : null,
      report ? api.POST('/api/ops/get_customer_source_report', { body: before }) : null,
      report ? api.POST('/api/ops/get_stored_value_report', { body: { from: today, to: today } }) : null,
      report ? api.POST('/api/ops/debt_summary', { body: {} }) : null,
      can('performance.view') ? api.POST('/api/ops/get_staff_report', { body: range }) : null
    ])
    if (!current()) return
    // 读过一次就留着旧的。
    if (daily?.data) days.value = daily.data.rows
    if (now?.data) month.value = now.data.totals
    if (past?.data) lastMonth.value = past.data.totals
    if (item?.data) items.value = item.data.rows
    if (source?.data) {
      sources.value = source.data.rows
      newGuests.value = { now: source.data.totals.new_customers, before: sourceBefore?.data?.totals.new_customers ?? null }
    }
    if (value?.data) stored.value = value.data.totals
    if (debt?.data) debts.value = { amount: debt.data.outstanding, count: debt.data.outstanding_count }
    if (team?.data) staff.value = team.data.rows
    failed.value = report && !daily?.data && !days.value.length ? errorText(daily?.error) : ''
    loaded.value = true
  }

  // 近 12 个月点开才读。
  async function loadMonths() {
    const today = date()
    if (!today || months.value.length) return
    const to = today.slice(0, 7)
    const { data } = await api.POST('/api/ops/get_business_report', { body: { from: addMonths(to, -11), to, granularity: 'month' } })
    if (data) months.value = data.rows
  }

  watch(date, load, { immediate: true })

  return { days, months, month, lastMonth, items, sources, newGuests, stored, debts, staff, loaded, failed, load, loadMonths }
}

export type ShopFigures = ReturnType<typeof useShopFigures>
