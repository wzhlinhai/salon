import { addDays } from './datetime'
import type { Lane } from './lanes'
import { storeInstant } from './storeClock'

const DAY = 24 * 60

export const clockMinutes = (time: string) => {
  const [hour, minute] = time.split(':').map(Number)
  return (hour ?? 0) * 60 + (minute ?? 0)
}
export const clockText = (minutes: number) => `${String(Math.floor(minutes / 60) % 24).padStart(2, '0')}:${String(minutes % 60).padStart(2, '0')}`

// 预约页的钟点都按营业日 day 的零点数分钟：凌晨 1 点还算前一天时是 25 点，不折回最左边。
export const dayMinutes = (day: string, at: string | number) => Math.floor((new Date(at).getTime() - Date.parse(storeInstant(day, '00:00'))) / 60_000)
export const dayInstant = (day: string, minutes: number) => storeInstant(addDays(day, Math.floor(minutes / DAY)), clockText(minutes))

// 表单里填的钟点：比「跨日时间」早的是后半夜，算到 24 点以后；结束填 00:00 就是半夜 12 点。
export function formMinutes(time: string, dayEnd: string, isEnd = false) {
  const minutes = clockMinutes(time)
  return minutes < clockMinutes(dayEnd) || (isEnd && minutes === 0) ? minutes + DAY : minutes
}

// 一个时刻算哪个营业日。
export function businessDayOf(at: string, dayEnd: string) {
  return new Date(Date.parse(at) + 8 * 60 * 60_000 - clockMinutes(dayEnd) * 60_000).toISOString().slice(0, 10)
}

// 表画到几点：平时到关门；有超过关门的约、或人还没做完，延长到能放下的整点，最晚到营业日结束。
export function boardEnd(close: number, latest: number, dayEnd: string) {
  if (latest <= close) return close
  return Math.max(close, Math.min(Math.ceil(latest / 60) * 60, DAY + clockMinutes(dayEnd)))
}

// 预约排班表：一人一行，横着是营业时间。色块的状态只有这几种，颜色见 components/BookingBoard.vue。
export type BoardTone = 'settled' | 'serving' | 'late' | 'booked' | 'pending' | 'gone' | 'hold'

// 块画在哪：夹在营业时间里。开门前就做完的、快打烊或打烊后才开始的，贴着边沿留出半小时宽，不画到表外，也不窄得点不到。
const EDGE = 30
export function boardSpan(span: { start: number, end: number }, open: number, close: number) {
  if (span.start > close - EDGE) return { start: close - EDGE, end: close }
  if (span.start < open && span.end < open + EDGE) return { start: open, end: open + EDGE }
  return { start: Math.max(open, span.start), end: Math.min(close, span.end) }
}

// 能拖着改约的块：真实的开始时间和时长（分钟）。
export interface BlockMove { start: number, minutes: number }

// 拖到 wanted 分钟处松手，约到几点：对齐一刻钟，夹在营业时间里。
// 没怎么左右动（只想换人）就保持原来的钟点，14:50 不会变成 14:45。
export function dropStart(from: BlockMove, wanted: number, open: number, close: number, step = 15) {
  if (Math.abs(wanted - from.start) < step / 2) return from.start
  return Math.max(open, Math.min(Math.round(wanted / step) * step, close - from.minutes))
}

export interface BoardBlock {
  key: string
  start: number
  end: number
  // 真实的几点到几点；start、end 夹在营业时间里，只管画在哪。
  time: string
  title: string
  line: string
  // 过敏：写在姓名前面，做完的、取消的不写。
  allergy?: boolean
  tone: BoardTone
  // 给读屏和悬停：几点到几点、什么状态。
  hint: string
  lane: Lane
  // 该结束了还在做：从原定结束拖到现在的一截。
  over: boolean
  entry?: { id: string, status: string, kind: string }
  orderId?: string
  move?: BlockMove
}

export interface BoardRow {
  id: string
  name: string
  active: boolean
  note: string
  urgent: boolean
  blocks: BoardBlock[]
}
