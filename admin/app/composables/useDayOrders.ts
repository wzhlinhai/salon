import type { components } from '~/utils/api'

type Order = components['schemas']['Order']
type Item = components['schemas']['Item']

const PAGE = 100

// 今天的单：开着的、结了的，加上项目表和名册。「今天」的色块靠它知道散客在做什么、谁已经做完，点开收款也用同一份。
// 没有开单权限的人读不到单，色块照预约和到店占用画，只是散客不写项目。
export function useDayOrders(date: () => string, staffId: () => string | undefined) {
  const api = useApi()
  const { can } = useMe()
  const open = ref<Order[]>([])
  const settled = ref<Order[]>([])
  const items = ref<Item[]>([])
  const roster = useCustomerRoster()
  const staff = useStaffRoster()
  const guard = useRequestGuard()
  const kept = useKept('day-orders', { open, settled, items, names: roster.entries }, () => [date(), staffId()])
  // 摆着上次的项目表时也要重读一次。
  let itemsRead = false

  const durations = computed(() => Object.fromEntries(items.value.map(item => [item.id, item.duration_minutes])))
  const identified = computed(() => Object.fromEntries(Object.entries(roster.entries.value).map(([id, entry]) => [id, entry.identified])))
  const customerName = (id: string) => roster.label(id, '顾客')

  async function resolveNames(orders: Order[]) {
    await roster.resolve(orders.map(order => order.customer_id))
  }

  // 一次最多取 100 张，忙的日子接着取完；中间断了就当没读到，不拿半天的单充整天。
  async function loadSettled(day: string) {
    const rows: Order[] = []
    for (;;) {
      const { data } = await api.POST('/api/ops/list_orders', { body: { business_date: day, status: 'paid', limit: PAGE, offset: rows.length } })
      if (!data) return null
      rows.push(...data.items)
      if (data.items.length < PAGE) return rows
    }
  }

  async function load() {
    const day = date()
    if (!day || !can('order.create')) return
    const current = guard.next()
    // 读不到就留着上一份：色块还有预约和到店占用那一份能画。
    const [opened, paid, catalog] = await Promise.all([
      api.POST('/api/ops/list_open_orders', { body: { include_actions: true } }),
      loadSettled(day),
      itemsRead ? null : api.POST('/api/ops/list_items', { body: {} }),
      staff.load()
    ])
    if (!current()) return
    if (!opened.data || !paid) kept.drop()
    if (catalog?.data) {
      items.value = catalog.data.items
      itemsRead = true
    }
    const mine = (order: Order) => !staffId() || order.items.some(item => item.positions.some(position => position.staff_id === staffId()))
    const paidOrders = paid?.filter(mine)
    await resolveNames([...(opened.data?.items ?? []), ...(paidOrders ?? [])])
    if (!current()) return
    if (opened.data) open.value = opened.data.items
    if (paidOrders) settled.value = paidOrders
    if (opened.data && paidOrders) kept.save()
  }

  // 清单只要知道在做的单上是什么项目，不取已结的单、项目表和名册。
  async function loadOpen() {
    if (!date() || !can('order.create')) return
    const current = guard.next()
    const { data } = await api.POST('/api/ops/list_open_orders', { body: { include_actions: true } })
    if (current() && data) open.value = data.items
  }

  return { open, settled, items, durations, identified, customerName, resolveNames, staff, load, loadOpen }
}

export type DayOrders = ReturnType<typeof useDayOrders>
