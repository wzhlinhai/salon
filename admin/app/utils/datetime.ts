import { storeCalendarDay, storeClock, storeDateTime } from '~/utils/storeClock'

const WEEKDAYS = ['周日', '周一', '周二', '周三', '周四', '周五', '周六']

// 时间点的显示：今天只写钟点「14:30」，其他日子和 storeDateTime 一样写「11月20日 14:30」。按门店时钟（utils/storeClock.ts），不随浏览器所在时区变。

export function formatStamp(value: string, now = new Date()) {
  const at = storeClock(new Date(value))
  if (at.day === storeClock(now).day) return at.time
  return storeDateTime(value, now)
}

// 列表里的短时间（AI 历史对话）：今天写时分，其他日子写"11月20日"，按门店时区。
export function formatShortStamp(value: string, now = new Date()) {
  const at = storeClock(new Date(value))
  if (at.day === storeClock(now).day) return at.time
  return `${at.month}月${at.date}日`
}

// 按门店时区分组：今天、近 7 天（不含今天）、更早。
export function recencyOf(value: string, now = new Date()): 'today' | 'week' | 'older' {
  const serial = (date: Date) => {
    const [year, month, day] = storeClock(date).day.split('-').map(Number)
    return Date.UTC(year ?? 0, (month ?? 1) - 1, day ?? 1) / 86400000
  }
  const days = serial(now) - serial(new Date(value))
  if (days <= 0) return 'today'
  return days < 7 ? 'week' : 'older'
}

// 表格里的日期：门店时区的 2026-11-20（DESIGN.md 组件约定）。
export function formatDate(value: string) {
  return storeCalendarDay(value)
}

// 结算月 YYYY-MM 写成「2026年11月」。
export function monthLabel(value: string) {
  if (!value) return ''
  const [year, month] = value.split('-')
  return `${year}年${Number(month)}月`
}

// 正文和标题里的营业日：2026-12-15 写成「12月15日」。
export function dayLabel(value: string) {
  const [, month, day] = value.split('-')
  return `${Number(month)}月${Number(day)}日`
}

// 只给图表刻度用的短写法：12/15。别处一律 dayLabel。
export function chartDay(value: string) {
  const [, month, day] = value.split('-')
  return `${Number(month)}/${Number(day)}`
}

// 营业日 YYYY-MM-DD 加减天数，按日历算，不受时区影响。
export function addDays(value: string, delta: number) {
  const [year, month, day] = value.split('-').map(Number)
  return new Date(Date.UTC(year ?? 0, (month ?? 1) - 1, (day ?? 1) + delta)).toISOString().slice(0, 10)
}

// 营业日的星期：周一……周日。
export function weekdayOf(value: string) {
  const [year, month, day] = value.split('-').map(Number)
  return WEEKDAYS[new Date(Date.UTC(year ?? 0, (month ?? 1) - 1, day ?? 1)).getUTCDay()]!
}

// 钟点框（TimeInput）里键入的字认成 09:30：9:30、930、1430、全角冒号、后端给的 09:30:00 都认；不是真实钟点的是空。
export function normalizeTime(text: string) {
  const v = text.trim().replace('：', ':')
  const m = /^(\d{1,2}):(\d{2})(?::\d{2})?$/.exec(v) ?? /^(\d{1,2})(\d{2})$/.exec(v)
  if (!m) return ''
  const hour = Number(m[1])
  const minute = Number(m[2])
  if (hour > 23 || minute > 59) return ''
  return `${String(hour).padStart(2, '0')}:${m[2]}`
}

// 钟点框里写了认不出的字（25:00、下午三点）时，框把原样的字交出来，表单用这句挡住保存，不悄悄当成没填。
export function timeError(value: string | null | undefined) {
  return value && normalizeTime(value) !== value ? '时间格式须为 14:30' : undefined
}

// 钟点框下拉里的档：从 00:00 起每 step 分钟一档。
export function timeSlots(step: number) {
  const out: string[] = []
  for (let m = 0; m < 24 * 60; m += step) out.push(`${String(Math.floor(m / 60)).padStart(2, '0')}:${String(m % 60).padStart(2, '0')}`)
  return out
}
