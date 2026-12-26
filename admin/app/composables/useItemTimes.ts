// 近 30 天（到昨天）每个项目做了几次，选项目时用来排常用的。新建预约和开单共用，一天读一次。
// 要 report.view；没有权限或读不到就是空的，照项目列表的顺序排。
export function useItemTimes() {
  const api = useApi()
  const { can } = useMe()
  const times = useState('item-times', () => new Map<string, number>())
  const loadedDay = useState('item-times-day', () => '')

  async function load() {
    const today = storeCalendarDay()
    if (!can('report.view') || loadedDay.value === today) return
    const { data } = await api.POST('/api/ops/get_item_report', { body: { from: addDays(today, -30), to: addDays(today, -1) } })
    if (!data) return
    times.value = new Map(data.rows.map(row => [row.item_id, row.times]))
    loadedDay.value = today
  }

  return { times, load }
}
