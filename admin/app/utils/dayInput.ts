import { parseDate } from '@internationalized/date'

// 是不是一个写完整、真实存在的日子（2026-11-22）。
export function isDay(value: string): boolean {
  if (!/^\d{4}-\d{2}-\d{2}$/.test(value)) return false
  try {
    parseDate(value)
    return true
  } catch {
    return false
  }
}

// 键盘打开月历时焦点落在选中的那天（没选就今天；今天超出可选范围就照弹层默认），方向键直接挪日子。弹层默认聚焦第一个能按的东西，UCalendar 的 initial-focus 被它抢先。
export function focusCalendarDay(e: Event) {
  const root = e.target as HTMLElement
  const day = '[data-reka-calendar-cell-trigger]:not([data-disabled]):not([data-outside-view])'
  const cell = root.querySelector<HTMLElement>(`${day}[data-selected]`) ?? root.querySelector<HTMLElement>(`${day}[data-today]`)
  if (!cell) return
  e.preventDefault()
  cell.focus()
}
