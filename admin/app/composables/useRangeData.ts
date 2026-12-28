import type { ReportRange } from '~/utils/report'

// 经营页各区共用的读取：范围由页面定，一变就重读；读的时候留着旧数，读失败就撤下，不让旧范围的数冒充新的。
export function useRangeData<T>(name: string, range: () => ReportRange, fetch: (range: ReportRange) => Promise<{ data?: T, error?: unknown }>) {
  const data = shallowRef<T>()
  const loading = ref(false)
  const failed = ref('')
  const guard = useRequestGuard()
  const kept = useKept(name, { data }, () => [range()])

  async function load() {
    const current = guard.next()
    const asked = range()
    if (rangeProblem(asked, true)) {
      loading.value = false
      return
    }
    loading.value = true
    failed.value = ''
    try {
      const res = await fetch(asked)
      if (!current()) return
      data.value = res.data
      if (res.data) kept.save()
      else failed.value = errorText(res.error)
    } finally {
      if (current()) loading.value = false
    }
  }

  watch(() => JSON.stringify(range()), load, { immediate: true })
  onDataChanged(['orders', 'cards'], load)
  return { data, loading, failed, load }
}
