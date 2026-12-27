import type { components } from './api'
import { UNIDENTIFIED_CUSTOMER } from './customerRoster'
import { laneLayout } from './lanes'
import { minutesLate, probablyNotComing, storeClock } from './storeClock'

// 「今天」画面：把一天的预约、到店占用和已结的单排成「一人一列、时间往下走」的色块。
// 照片墙、预约排班和收入构成都从这里取数。不碰接口、不碰 Vue，单元测试直接引。
type Appointment = components['schemas']['Appointment']
type Walkin = components['schemas']['WalkinOccupancyView']
type Order = components['schemas']['Order']

// 四类项目：剪吹、染、烫、护理。每个项目是哪类由后端给（见 useItemKinds），这里按 id 查。
export type ItemKind = 'cut' | 'dye' | 'perm' | 'care'
export const ITEM_KINDS: ItemKind[] = ['cut', 'dye', 'perm', 'care']
export const ITEM_KIND_LABELS: Record<ItemKind, string> = { cut: '剪吹', dye: '染发', perm: '烫发', care: '护理' }

export type ItemKinds = Record<string, ItemKind>

// 还没读到、或是刚新建的项目，先按剪吹画。
export function kindOf(kinds: ItemKinds, id: string | undefined): ItemKind {
  return (id && kinds[id]) || 'cut'
}

export type BlockState = 'done' | 'serving' | 'late' | 'waiting' | 'pending' | 'missed' | 'hold'

export const BLOCK_STATE_LABELS: Record<BlockState, string> = {
  done: '已结', serving: '服务中', late: '超时未到', waiting: '已约', pending: '待确认', missed: '爽约', hold: '占位'
}

export interface DayBlock {
  key: string
  staffId: string
  title: string
  items: string[]
  state: BlockState
  // 占时间最长的那类项目，和各项目按时长的分段。
  kind: ItemKind
  segments: { kind: ItemKind, share: number }[]
  startsAt: string
  endsAt: string
  // 营业日 0 点起的分钟数；做过点的一直画到现在。
  start: number
  end: number
  lane: number
  lanes: number
  orderId: string | null
  appointmentId: string | null
  customerId: string | null
  // 已结的是实收，在做的是应收；没有单时为空。
  amount: string | null
}

export interface DayColumn {
  staff: { id: string, name: string }
  blocks: DayBlock[]
}

export interface ColorDay {
  columns: DayColumn[]
  // 画布从几点到几点（分钟，整点）
  from: number
  to: number
  // 不在这段时间里是 null
  now: number | null
}

export interface ColorDayInput {
  day: string
  now: number
  entries: Appointment[]
  walkIns: Walkin[]
  // 挂单和已结的单：补出散客做的是什么、已经做完的是哪些。没有开单权限时是空的。
  open: Order[]
  settled: Order[]
  // 项目时长（分钟），按 item_id
  durations: Record<string, number>
  // 项目是哪一类，按 item_id
  kinds: ItemKinds
  // 没事也要有一列的人，按这个顺序排
  staff: { id: string, name: string }[]
  hours: { open: number, close: number }
  customerName: (id: string) => string
  unnamed: string
}

// 没填时长的项目按半小时画。
export const DEFAULT_MINUTES = 30

// 做到哪儿了：按已过时间占整段的比例，超时的是 100。
export function serviceProgress(startsAt: string, endsAt: string, now: number) {
  const start = new Date(startsAt).getTime()
  const end = new Date(endsAt).getTime()
  if (now >= end || end <= start) return now >= start ? 100 : 0
  return Math.max(0, Math.round(((now - start) / (end - start)) * 100))
}

function appointmentState(entry: Appointment, now: number): BlockState {
  if (entry.kind === 'block') return 'hold'
  if (entry.order_id && (entry.status !== 'completed' || entry.order?.status === 'open')) return 'serving'
  if (entry.status === 'completed') return 'done'
  if (entry.status === 'no_show' || probablyNotComing(entry.starts_at, now)) return 'missed'
  if (minutesLate(entry.starts_at, now)) return 'late'
  return entry.status === 'pending' ? 'pending' : 'waiting'
}

export function segmentsOf(items: { kind: ItemKind, minutes: number }[]) {
  const totals = new Map<ItemKind, number>()
  for (const { kind, minutes } of items) totals.set(kind, (totals.get(kind) ?? 0) + (minutes || DEFAULT_MINUTES))
  if (!totals.size) return { kind: 'cut' as ItemKind, segments: [{ kind: 'cut' as ItemKind, share: 1 }] }
  const sum = [...totals.values()].reduce((a, b) => a + b, 0)
  const segments = [...totals].map(([kind, minutes]) => ({ kind, share: minutes / sum }))
  return { kind: segments.reduce((a, b) => (b.share > a.share ? b : a)).kind, segments }
}

const liveItems = (order: Order) => order.items.filter(item => !item.removed_at)

// 单上归这个人做的项目；单上没写做的人时按整张单算。
export function staffItems(order: Order, staffId: string) {
  const own = liveItems(order).filter(item => item.positions.some(position => position.staff_id === staffId))
  return own.length ? own : liveItems(order)
}

export function colorDay(input: ColorDayInput): ColorDay {
  const { day, now, entries, walkIns, durations, kinds } = input
  // 钟点按营业日那天的 0 点起算；做到后半夜的算 24 点以后，不折回到最上面。
  const minutesOf = (at: string | number) => {
    const clock = storeClock(at)
    return Math.round((Date.parse(clock.day) - Date.parse(day)) / 86_400_000) * 1440 + clock.minutes
  }
  const nowMinutes = minutesOf(now)
  const orders = new Map([...input.open, ...input.settled].map(order => [order.id, order]))
  const booked = new Set(entries.filter(entry => entry.order_id).map(entry => `${entry.staff.id}:${entry.order_id}`))
  const names = new Map(input.staff.map(person => [person.id, person.name]))

  const orderItems = (orderId: string | null, staffId: string) => {
    const order = orderId ? orders.get(orderId) : undefined
    if (!order) return null
    return staffItems(order, staffId).map(item => ({ name: item.item_name, kind: kindOf(kinds, item.item_id), minutes: durations[item.item_id] ?? 0 }))
  }
  const amountOf = (orderId: string | null) => {
    const order = orderId ? orders.get(orderId) : undefined
    return order ? (order.status === 'open' ? order.receivable : order.net) : null
  }

  type Raw = Omit<DayBlock, 'lane' | 'lanes' | 'kind' | 'segments' | 'items'> & { parts: { name: string, kind: ItemKind, minutes: number }[] }
  const raw: Raw[] = []
  const add = (block: Omit<Raw, 'start' | 'end'>) => {
    const start = minutesOf(block.startsAt)
    const planned = Math.max(minutesOf(block.endsAt), start + 15)
    // 过了预计时间还没结，人还坐在椅子上：一直画到现在。
    raw.push({ ...block, start, end: block.state === 'serving' ? Math.max(planned, nowMinutes) : planned })
  }

  for (const entry of entries) {
    names.set(entry.staff.id, names.get(entry.staff.id) ?? entry.staff.name)
    add({
      key: entry.id,
      staffId: entry.staff.id,
      title: entry.kind === 'block' ? entry.note || '占位' : entry.customer?.name || input.unnamed,
      parts: orderItems(entry.order_id, entry.staff.id) ?? entry.items.map(item => ({ name: item.name, kind: kindOf(kinds, item.item_id), minutes: item.duration_minutes })),
      state: appointmentState(entry, now),
      startsAt: entry.starts_at,
      endsAt: entry.ends_at,
      orderId: entry.order_id,
      appointmentId: entry.kind === 'appointment' ? entry.id : null,
      customerId: entry.customer?.id ?? null,
      amount: amountOf(entry.order_id)
    })
  }
  for (const walk of walkIns) {
    if (booked.has(`${walk.staff.id}:${walk.order_id}`)) continue
    names.set(walk.staff.id, names.get(walk.staff.id) ?? walk.staff.name)
    add({
      key: `walk-${walk.order_id}-${walk.staff.id}-${walk.starts_at}`,
      staffId: walk.staff.id,
      title: walk.customer ? walk.customer.name || input.unnamed : UNIDENTIFIED_CUSTOMER,
      parts: orderItems(walk.order_id, walk.staff.id) ?? [],
      state: 'serving',
      startsAt: walk.starts_at,
      endsAt: walk.ends_at,
      orderId: walk.order_id,
      appointmentId: null,
      customerId: walk.customer?.id ?? null,
      amount: amountOf(walk.order_id)
    })
  }
  // 已结的单没有记几点做完：从开单起按项目时长画，最多画到现在。补录的单不知道是几点做的，不画。
  for (const order of input.settled) {
    if (order.status !== 'paid' || order.backfill) continue
    const staff = new Set(liveItems(order).flatMap(item => item.positions.map(position => position.staff_id)).filter((id): id is string => !!id))
    for (const staffId of staff) {
      if (booked.has(`${staffId}:${order.id}`) || !names.has(staffId)) continue
      const parts = orderItems(order.id, staffId) ?? []
      const minutes = parts.reduce((sum, item) => sum + (item.minutes || DEFAULT_MINUTES), 0) || DEFAULT_MINUTES
      const end = Math.min(Date.parse(order.opened_at) + minutes * 60_000, Math.max(now, Date.parse(order.opened_at)))
      add({
        key: `paid-${order.id}-${staffId}`,
        staffId,
        title: input.customerName(order.customer_id),
        parts,
        state: 'done',
        startsAt: order.opened_at,
        endsAt: new Date(end).toISOString(),
        orderId: order.id,
        appointmentId: null,
        customerId: order.customer_id,
        amount: order.net
      })
    }
  }

  const today = nowMinutes >= 0 && nowMinutes < 1440 + 360
  const from = Math.floor(Math.min(input.hours.open, ...raw.map(block => block.start), ...(today ? [nowMinutes] : [])) / 60) * 60
  const to = Math.ceil(Math.max(input.hours.close, ...raw.map(block => block.end), ...(today ? [nowMinutes + 1] : [])) / 60) * 60

  const byStaff = new Map<string, Raw[]>()
  for (const block of raw.sort((a, b) => a.start - b.start)) byStaff.set(block.staffId, [...(byStaff.get(block.staffId) ?? []), block])
  // 今天有事的人在前，其余照名单顺序：人多的店一屏放不下，先看到有事的。
  const people = [...names].map(([id, name]) => ({ id, name }))
  const ordered = [...people.filter(person => byStaff.has(person.id)), ...people.filter(person => !byStaff.has(person.id))]

  return {
    columns: ordered.map((staff) => {
      const own = byStaff.get(staff.id) ?? []
      const layout = laneLayout(own)
      return {
        staff,
        blocks: own.map(({ parts, ...block }) => ({
          ...block,
          ...segmentsOf(parts),
          items: parts.map(item => item.name),
          lane: layout.get(block.key)?.lane ?? 0,
          lanes: layout.get(block.key)?.lanes ?? 1
        }))
      }
    }),
    from,
    to,
    now: today ? nowMinutes : null
  }
}

// 一天的实收按颜色分：四类项目，加上卖品（没有颜色，用灰）。冲减成负数的不画。
export type MoneyKind = ItemKind | 'goods'
export const MONEY_KINDS: MoneyKind[] = [...ITEM_KINDS, 'goods']
export const MONEY_KIND_LABELS: Record<MoneyKind, string> = { ...ITEM_KIND_LABELS, goods: '卖品' }

export function moneyByKind(rows: { item_id: string, item_kind: string, paid: string }[], kinds: ItemKinds) {
  const sums = new Map<MoneyKind, number>()
  for (const row of rows) {
    const kind = row.item_kind === 'goods' ? 'goods' : kindOf(kinds, row.item_id)
    sums.set(kind, (sums.get(kind) ?? 0) + Number(row.paid))
  }
  return MONEY_KINDS.map(kind => ({ kind, value: sums.get(kind) ?? 0 })).filter(part => part.value > 0)
}
