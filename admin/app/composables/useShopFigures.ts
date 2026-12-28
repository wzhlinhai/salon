import type { components } from '~/utils/api'

type Row = components['schemas']['BusinessReportRow']

// 今天页的经营数字：近一个月每天的实收、本月到今天的合计和上月同期。更细的在经营页；没有 report.view 的不读。
export function useShopFigures(date: () => string) {
  const api = useApi()
  const { can } = useMe()
  const days = ref<Row[]>([])
  const month = ref<Row | null>(null)
  const lastMonth = ref<Row | null>(null)
  // 每日实收、本月合计从没读到时的原因；读过一次就留着旧的。
  const failed = ref('')
  const monthFailed = ref('')
  const guard = useRequestGuard()
  const kept = useKept('shop-figures', { days, month, lastMonth }, () => [date()])

  async function load() {
    const today = date()
    if (!today || !can('report.view')) return
    const current = guard.next()
    const read = (from: string, to: string) => api.POST('/api/ops/get_business_report', { body: { from, to, granularity: 'day' } })
    const before = samePeriodLastMonth(today)
    const [daily, now, past] = await Promise.all([read(addDays(today, -30), today), read(monthStart(today), today), read(before.from, before.to)])
    if (!current()) return
    if (!daily.data || !now.data) kept.drop()
    if (daily.data) days.value = daily.data.rows
    if (now.data) month.value = now.data.totals
    if (past.data) lastMonth.value = past.data.totals
    if (daily.data && now.data) kept.save()
    failed.value = !days.value.length && !daily.data ? errorText(daily.error) : ''
    monthFailed.value = month.value ? '' : errorText(now.error)
  }

  watch(date, load, { immediate: true })

  return { days, month, lastMonth, failed, monthFailed, load }
}

export type ShopFigures = ReturnType<typeof useShopFigures>
