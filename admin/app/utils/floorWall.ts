import type { components } from './api'
import type { ColorDay, DayBlock } from './colorDay'
import { storeTime } from './storeClock'

// 今天页的照片墙：每位员工此刻在做什么。要管的排最前（顾客没到、超时、没到岗却有约），其余按谁先空出来。
// 轮到谁只认后端的 next_staff_id。不碰接口、不碰 Vue，单元测试直接引。
type StaffFloor = components['schemas']['StaffFloor']

// 名字下面这句没有别的可说时写它；墙上不显示，点开才写。
export const NO_BOOKING = '暂无预约'

export interface WallPerson {
  id: string
  name: string
  // 照片左下角那句，和名字下面那句。
  cover: string
  line: string
  // 轮到接下一位散客，但照片上写的是别的（在忙、约的顾客没到）：另外标在名字旁边。
  turn: boolean
  // 要马上处理的。
  hot: boolean
  // 不在岗、在休息。
  off: boolean
  // 只是空着：没在做、没人迟到、也不在轮牌里，照片上没有别的可说。
  idle: boolean
  // 正在做的这位走到哪了，0 到 1；没在做就没有。照片底色按它从下往上涨。
  progress?: number
  current: DayBlock | null
  // 同时在做的其他几位，和过了点还没到的。
  others: DayBlock[]
  next: DayBlock | null
  rank: number
}

export interface WallInput {
  floor: StaffFloor | null
  day: ColorDay
  now: number
  // 本人只看自己时排第一，写「轮到你」「第几位」。
  me?: string
  customerName: (id: string) => string
}

// 在等的人里排第几。
function spot({ queue, turn }: { queue: StaffFloor['queues'][number], turn: StaffFloor['queues'][number]['entries'][number] }) {
  return queue.entries.filter(entry => entry.status === 'waiting').indexOf(turn) + 1
}

const minutesUntil = (at: string, now: number) => Math.ceil((Date.parse(at) - now) / 60_000)

// 牌面里只有今天上过牌的人；队列里还没到岗的成员按默认顺序补在后面，记作未到岗。
export function withAbsent(floor: StaffFloor | null, queues: components['schemas']['Queue'][]): StaffFloor | null {
  if (!floor) return null
  return { ...floor, queues: floor.queues.map((queue) => {
    const listed = new Set(queue.entries.map(turn => turn.staff_id))
    const absent = (queues.find(row => row.id === queue.id)?.members ?? [])
      .filter(member => !listed.has(member.staff.id))
      .toSorted((a, b) => a.sort_order - b.sort_order)
      .map(member => ({ staff_id: member.staff.id, status: 'off' as const, rest_until: null }))
    return { ...queue, entries: [...queue.entries, ...absent] }
  }) }
}

// 上墙的人：设了岗位的，和没设岗位但排进了轮牌的。
export function onWall(floor: StaffFloor | null) {
  const queued = new Set((floor?.queues ?? []).flatMap(queue => queue.entries.map(turn => turn.staff_id)))
  return (floor?.staff ?? []).filter(person => person.position_id || queued.has(person.staff.id))
}

export function floorWall({ floor, day, now, me, customerName }: WallInput): WallPerson[] {
  const blocksOf = new Map(day.columns.map(column => [column.staff.id, column.blocks]))
  const people = onWall(floor).map(person => ({ ...person.staff, floor: person }))
  // 名单读不到、或今天做过单但没设岗位的人，照着排班补上。
  for (const column of day.columns) {
    if (!people.some(person => person.id === column.staff.id)) people.push({ ...column.staff, floor: undefined as never })
  }

  return people.map((person): WallPerson => {
    const blocks = blocksOf.get(person.id) ?? []
    const servings = blocks.filter(block => block.state === 'serving').sort((a, b) => b.end - a.end)
    const serving = servings[0]
    const late = blocks.find(block => block.state === 'late')
    const current = serving ?? late ?? null
    const others = [...servings, ...blocks.filter(block => block.state === 'late')].filter(block => block !== current)
    const next = blocks.filter(block => (block.state === 'waiting' || block.state === 'pending') && block !== late).sort((a, b) => a.start - b.start)[0] ?? null
    const order = person.floor?.open_orders.toSorted((a, b) => Date.parse(b.ends_at) - Date.parse(a.ends_at))[0]
    const turns = (floor?.queues ?? []).flatMap(queue => queue.entries.filter(turn => turn.staff_id === person.id).map(turn => ({ queue, turn })))
    const turn = (floor?.queues ?? []).some(queue => queue.next_staff_id === person.id)
    const upcoming = next?.startsAt ?? person.floor?.next_appointment_at ?? null
    const later = upcoming ? `${storeTime(upcoming)} 有约` : NO_BOOKING
    const base = { id: person.id, name: person.name, current, others, next, turn, hot: false, off: false, idle: false }
    const mine = person.id === me
    const place = (rank: number) => mine ? -1 : rank

    if (late && !serving) {
      return { ...base, cover: '顾客未到', line: `${late.title}，过点 ${-minutesUntil(late.startsAt, now)} 分`, hot: true, rank: place(0) }
    }
    const endsAt = serving?.endsAt ?? order?.ends_at
    if (endsAt) {
      const left = minutesUntil(endsAt, now)
      const from = serving ? Date.parse(serving.startsAt) : now
      const whole = Date.parse(endsAt) - from
      const progress = whole > 0 ? Math.min(1, Math.max(0, (now - from) / whole)) : 1
      const more = servings.length > 1 ? `，另 ${servings.length - 1} 位` : ''
      const who = (serving?.title || (order && customerName(order.customer_id)) || '服务中') + more
      return left < 0
        ? { ...base, progress: 1, cover: `超时 ${-left} 分`, line: who, hot: true, rank: place(1) }
        : { ...base, progress, cover: `剩 ${left} 分`, line: who, rank: place(100 + left) }
    }
    if (turn) return { ...base, turn: false, cover: mine ? '轮到你' : '轮到', line: later, rank: place(700) }
    const resting = turns.find(entry => entry.turn.status === 'resting')
    if (resting) return { ...base, cover: '休息', line: resting.turn.rest_until ? `${storeTime(resting.turn.rest_until)} 回来` : later, off: true, rank: place(900) }
    if (turns.some(entry => entry.turn.status === 'serving')) return { ...base, cover: '服务中', line: later, rank: place(600) }
    if (turns.some(entry => entry.turn.status === 'covered')) return { ...base, cover: '盖牌', line: later, off: true, rank: place(910) }
    const waiting = turns.find(entry => entry.turn.status === 'waiting')
    if (turns.length && !waiting) return { ...base, cover: '未到岗', line: later, hot: !!upcoming, off: true, rank: place(upcoming ? 2 : 950) }
    if (mine && waiting) {
      return { ...base, cover: `第 ${spot(waiting)} 位`, line: later, rank: -1 }
    }
    // 空着的按牌序排，写排第几。
    if (waiting) return { ...base, cover: '空闲', line: `第 ${spot(waiting)} 位${upcoming ? `，${later}` : ''}`, rank: place(800 + spot(waiting) / 100) }
    return { ...base, cover: '空闲', line: later, idle: true, rank: place(890) }
  }).sort((a, b) => a.rank - b.rank)
}
