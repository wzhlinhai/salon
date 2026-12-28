import type { components } from '~/utils/api'

type Appointment = components['schemas']['Appointment']
type Walkin = components['schemas']['WalkinOccupancyView']
type Overview = components['schemas']['CustomerOverview']
type Totals = components['schemas']['BusinessReport']['totals']

// 门店的这一天：预约、到店占用、今天来的顾客概况、营业合计，加一只每分钟走的钟。
// 「今天」的色块和「接下来」看同一份，只取一次、一起刷新。staffId 有值时只取这个人的。
export function useStoreDay(date: () => string, staffId: () => string | undefined) {
  const api = useApi()
  const { can } = useMe()
  const entries = ref<Appointment[]>([])
  const walkIns = ref<Walkin[]>([])
  const overviews = ref<Record<string, Overview>>({})
  // 顾客概况没读到：过敏也跟着没有，界面要写明。
  const overviewsFailed = ref('')
  const totals = ref<Totals | null>(null)
  // 合计从没读到时的原因：没读到和真的收了 0 元要分得开。
  const totalsFailed = ref('')
  const loaded = ref(false)
  const failed = ref('')
  const now = ref(Date.now())
  const guard = useRequestGuard()
  const kept = useKept('store-day', { entries, walkIns, overviews, totals, loaded }, () => [date(), staffId()])
  let totalsDay = kept.restored ? date() : ''

  async function load() {
    const day = date()
    const staff = staffId()
    if (!day || !can('booking.manage')) return
    const current = guard.next()
    const [list, overview, report] = await Promise.all([
      api.POST('/api/ops/list_appointments', { body: staff ? { from: day, to: day, staff_id: staff } : { from: day, to: day } }),
      can('customer.view') ? api.POST('/api/ops/list_customer_overview', { body: { segment: 'today', limit: 100 } }) : null,
      !staff && can('report.view') ? api.POST('/api/ops/get_business_report', { body: { from: day, to: day, granularity: 'day' } }) : null
    ])
    if (!current()) return
    if (!list.data) kept.drop()
    // 合计、顾客概况各算各的：读过一次就留着旧的，换了营业日不拿前一天的顶着。
    if (totalsDay !== day) totals.value = null
    if (report?.data) {
      totals.value = report.data.totals
      totalsDay = day
    }
    totalsFailed.value = report && !totals.value ? errorText(report.error) : ''
    if (overview?.data) overviews.value = Object.fromEntries(overview.data.items.map(row => [row.customer.id, row]))
    overviewsFailed.value = overview && !overview.data ? errorText(overview.error) : ''
    if (!list.data) {
      // 拿过一次就留着旧的，一次失败不把整天换成报错。
      if (!loaded.value) failed.value = errorText(list.error)
      return
    }
    failed.value = ''
    walkIns.value = list.data.walk_ins.filter(walk => !staff || walk.staff.id === staff)
    entries.value = list.data.entries.filter(entry => entry.status !== 'cancelled')
    loaded.value = true
    kept.save()
  }

  // 正在做的单是哪位顾客，「在岗」写「做王女士」用。
  const serving = computed(() => Object.fromEntries(entries.value
    .filter(entry => entry.order_id && entry.customer?.name)
    .map(entry => [entry.order_id!, entry.customer!.name!])))

  watch(() => [date(), staffId()], load, { immediate: true })

  // 每分钟走一次钟并重取：前台屏幕常开，到店、开单要自己更新。切回标签页时马上补一次。
  function tick() {
    now.value = Date.now()
    if (document.visibilityState === 'visible') void load()
  }

  let timer: ReturnType<typeof setInterval> | undefined
  onMounted(() => {
    timer = setInterval(tick, 60_000)
    document.addEventListener('visibilitychange', tick)
  })
  onBeforeUnmount(() => {
    clearInterval(timer)
    document.removeEventListener('visibilitychange', tick)
  })

  return { entries, walkIns, overviews, overviewsFailed, totals, totalsFailed, loaded, failed, now, load, serving }
}

export type StoreDay = ReturnType<typeof useStoreDay>
