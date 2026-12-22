import type { components } from './api'
import { laneLayout } from './lanes'
import { minutesLate, probablyNotComing, storeClock } from './storeClock'

// 今日色带：把一天的预约和到店占用排成「一人一条、横轴是钟点」的块。
// 服务中的块按已经走过的时间上色（progress），其余状态只有底色。不碰接口、不碰 Vue，单元测试直接引。
type Appointment = components['schemas']['Appointment']
type Walkin = components['schemas']['WalkinOccupancyView']

export type BandState = 'done' | 'serving' | 'late' | 'waiting' | 'pending' | 'missed' | 'hold'

export interface BandBlock {
  key: string
  title: string
  detail: string
  state: BandState
  // 0–100，只有服务中的会在中间
  progress: number
  startsAt: string
  endsAt: string
  orderId: string | null
  // 横向位置和宽度，占整条的百分比
  left: number
  width: number
  lane: number
}

export interface BandRow {
  staff: { id: string, name: string }
  lanes: number
  blocks: BandBlock[]
}

export interface DayBand {
  rows: BandRow[]
  hours: { label: string, left: number }[]
  // 现在线的位置；不在这段时间里就是 null
  now: number | null
}

export const BAND_STATE_LABELS: Record<BandState, string> = {
  done: '已完成', serving: '服务中', late: '未到店', waiting: '已约', pending: '待确认', missed: '未到店', hold: '占位'
}

// 做到哪儿了：按已过时间占整段的比例，超时的是 100。
export function serviceProgress(startsAt: string, endsAt: string, now: number) {
  const start = new Date(startsAt).getTime()
  const end = new Date(endsAt).getTime()
  if (now >= end || end <= start) return now >= start ? 100 : 0
  return Math.max(0, Math.round(((now - start) / (end - start)) * 100))
}

function appointmentState(entry: Appointment, now: number): BandState {
  if (entry.kind === 'block') return 'hold'
  if (entry.order_id && (entry.status !== 'completed' || entry.order?.status === 'open')) return 'serving'
  if (entry.status === 'completed') return 'done'
  if (entry.status === 'no_show' || probablyNotComing(entry.starts_at, now)) return 'missed'
  if (minutesLate(entry.starts_at, now)) return 'late'
  return entry.status === 'pending' ? 'pending' : 'waiting'
}

export function dayBand(entries: Appointment[], walkIns: Walkin[], now: number, day: string, unnamed: string): DayBand {
  const linked = new Set(entries.filter(entry => entry.order_id).map(entry => `${entry.staff.id}:${entry.order_id}`))
  const raw = [
    ...entries.map(entry => ({
      key: entry.id,
      staff: entry.staff,
      title: entry.kind === 'block' ? entry.note || '占位' : entry.customer?.name || unnamed,
      detail: entry.items.map(item => item.name).join(' + '),
      state: appointmentState(entry, now),
      startsAt: entry.starts_at,
      endsAt: entry.ends_at,
      orderId: entry.order_id
    })),
    ...walkIns.filter(walk => !linked.has(`${walk.staff.id}:${walk.order_id}`)).map(walk => ({
      key: `walk-${walk.order_id}-${walk.staff.id}-${walk.starts_at}`,
      staff: walk.staff,
      title: walk.customer ? walk.customer.name || unnamed : '散客',
      detail: '',
      state: 'serving' as BandState,
      startsAt: walk.starts_at,
      endsAt: walk.ends_at,
      orderId: walk.order_id
    }))
  ]
  if (!raw.length) return { rows: [], hours: [], now: null }

  // 钟点按营业日那天的 0 点起算；做到后半夜的算 24 点以后，不折回到最左边。
  const minutesOf = (at: string | number) => {
    const clock = storeClock(at)
    const days = Math.round((Date.parse(clock.day) - Date.parse(day)) / 86_400_000)
    return days * 1440 + clock.minutes
  }
  const spans = raw.map(item => ({ ...item, start: minutesOf(item.startsAt), end: Math.max(minutesOf(item.endsAt), minutesOf(item.startsAt) + 15) }))
  const nowMinutes = minutesOf(now)
  const today = nowMinutes >= 0 && nowMinutes < 1440 + 360
  // 整点起止，「现在」总在画面里；不足 6 小时的往前补：做过的时间比打烊以后的空白有用。
  const starts = Math.floor(Math.min(...spans.map(span => span.start), ...(today ? [nowMinutes] : [])) / 60) * 60
  const to = Math.ceil(Math.max(...spans.map(span => span.end), ...(today ? [nowMinutes + 1] : [])) / 60) * 60
  const from = Math.max(Math.min(0, starts), Math.min(starts, to - 360))
  const percent = (minutes: number) => ((minutes - from) / (to - from)) * 100

  const rows = new Map<string, BandRow & { spans: typeof spans }>()
  for (const span of spans.sort((a, b) => a.start - b.start)) {
    const row = rows.get(span.staff.id) ?? { staff: { id: span.staff.id, name: span.staff.name }, lanes: 1, blocks: [], spans: [] }
    row.spans.push(span)
    rows.set(span.staff.id, row)
  }
  const step = to - from > 720 ? 120 : 60
  const hours = []
  for (let minutes = from; minutes < to; minutes += step) hours.push({ label: `${String((minutes / 60) % 24).padStart(2, '0')}:00`, left: percent(minutes) })

  return {
    rows: [...rows.values()].map(({ staff, spans: own }) => {
      const layout = laneLayout(own)
      return {
        staff,
        lanes: Math.max(1, ...own.map(span => layout.get(span.key)?.lanes ?? 1)),
        blocks: own.map(span => ({
          key: span.key, title: span.title, detail: span.detail, state: span.state, startsAt: span.startsAt, endsAt: span.endsAt, orderId: span.orderId,
          progress: span.state === 'serving' ? serviceProgress(span.startsAt, span.endsAt, now) : 0,
          left: percent(span.start),
          width: percent(span.end) - percent(span.start),
          lane: layout.get(span.key)?.lane ?? 0
        }))
      }
    }),
    hours,
    now: today ? percent(nowMinutes) : null
  }
}
