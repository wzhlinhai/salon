import type { Lane } from './lanes'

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
