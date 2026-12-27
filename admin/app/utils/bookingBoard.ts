import type { Lane } from './lanes'

// 预约排班表：一人一行，横着是营业时间。色块的状态只有这几种，颜色见 components/BookingBoard.vue。
export type BoardTone = 'settled' | 'serving' | 'late' | 'booked' | 'pending' | 'gone' | 'hold'

export interface BoardBlock {
  key: string
  start: number
  end: number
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
}

export interface BoardRow {
  id: string
  name: string
  active: boolean
  note: string
  urgent: boolean
  blocks: BoardBlock[]
}
