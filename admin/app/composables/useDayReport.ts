import type { ReportRange } from '~/utils/report'

export interface RangeReportOptions<T, P = undefined> {
  fetch: (range: ReportRange) => Promise<{ data?: T, error?: unknown }>
  fetchPrevious?: (range: ReportRange) => Promise<{ data?: P, error?: unknown }>
  dayOnly?: boolean
}

// 按日期或月份范围查的报表页共用：先取营业日定默认范围（本月），
// 范围写在网址（dayOnly 为 ?from=&to=，否则带 ?g=day|month&from=&to=），
// 范围一变就查；范围无效不查，也作废还在路上的旧请求。
export function useRangeReport<T, P = undefined>(options: RangeReportOptions<T, P>) {
  const { fetch, fetchPrevious, dayOnly = false } = options
  const route = useRoute()
  const router = useRouter()
  const toast = useToast()
  const { businessDate: today, error: todayError, load: loadToday } = useStoreToday()
  const range = ref<ReportRange>({ granularity: 'day', from: '', to: '' })
  const report = ref<T | null>(null) as Ref<T | null>
  const previous = ref<P | null>(null) as Ref<P | null>
  const loading = ref(false)
  const failed = ref(false)
  const guard = useRequestGuard()

  // 第一次的数还没到：营业日在读、范围刚定或请求在路上。页面据此画骨架，不留一片空白。
  const pending = computed(() => !report.value && !failed.value && !(today.value && rangeProblem(range.value, dayOnly)))

  function fromQuery(): ReportRange | null {
    const { g, from, to } = route.query
    const granularity = !dayOnly && g === 'month' ? 'month' : 'day'
    const pattern = granularity === 'month' ? /^\d{4}-\d{2}$/ : /^\d{4}-\d{2}-\d{2}$/
    if (typeof from !== 'string' || typeof to !== 'string' || !pattern.test(from) || !pattern.test(to)) return null
    const asked: ReportRange = { granularity, from, to }
    return rangeProblem(asked, dayOnly) ? null : asked
  }

  async function load() {
    const current = guard.next()
    if (rangeProblem(range.value, dayOnly)) {
      loading.value = false
      return
    }
    const asked = { ...range.value }
    loading.value = true
    failed.value = false
    try {
      // 响应正文损坏时，解析也会抛错。沿用读取失败分支，不能把上期数据留在新日期下。
      const [now, then] = await Promise.all([
        fetch(asked).catch((error: unknown) => ({ data: undefined, error })),
        fetchPrevious ? fetchPrevious(previousRange(asked)).catch(() => ({ data: undefined })) : null
      ])
      if (!current()) return
      if (!now.data) {
        failed.value = true
        report.value = null
        toast.add({ title: errorText(now.error), color: 'error' })
        return
      }
      report.value = now.data
      if (fetchPrevious) previous.value = then?.data ?? null
    } finally {
      if (current()) loading.value = false
    }
  }

  async function start() {
    failed.value = false
    if (!await loadToday()) {
      failed.value = true
      toast.add({ title: todayError.value, color: 'error' })
      return
    }
    range.value = fromQuery() ?? defaultRange('day', today.value)
  }

  function retry() {
    void (today.value ? load() : start())
  }

  onMounted(start)

  watch(() => [range.value.granularity, range.value.from, range.value.to] as const, ([g, from, to]) => {
    // 网址里其余的参数（正在看哪一项）留着。
    void router.replace({ query: { ...route.query, ...(dayOnly ? {} : { g }), from, to } })
    void load()
  })

  return { today, range, report, previous, loading, pending, failed, retry }
}

// 只按营业日查的报表页（员工业绩、项目、卡项、储值余额、新客来源、使用指标）简写。
export function useDayReport<T>(fetch: (from: string, to: string) => Promise<{ data?: T, error?: unknown }>) {
  return useRangeReport<T>({ fetch: r => fetch(r.from, r.to), dayOnly: true })
}
