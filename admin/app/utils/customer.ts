import type { components } from '~/utils/api'
import { storeCalendarDay, storeClock } from '~/utils/storeClock'

// 名册、档案、搜索和首页共用的顾客概况。
export type CustomerOverview = components['schemas']['CustomerOverview']

// visit_count 数的是已结订单：同日两单也算两单，不能据此推断到店次数。
export function settledOrderCount(row: CustomerOverview) {
  return row.visit_count ? `已结 ${row.visit_count} 单` : '暂无已结订单'
}

export function shortDate(value: string) {
  const [, m, d] = value.split('-')
  return `${Number(m)}月${Number(d)}日`
}

// 最近有结账记录的营业日，合并展示当天的项目和员工。
export function lastOrderMeta(row: CustomerOverview) {
  if (!row.last_visit_date) return ''
  const days = row.days_since_last_visit
  const when = days === 0 ? '今天' : days === 1 ? '昨天' : shortDate(row.last_visit_date)
  return [when, row.last_visit_items.join('、'), row.last_visit_staff.map(s => s.name).join('、')].filter(Boolean).join(' ')
}

const DAY = 24 * 60 * 60 * 1000

export function nextText(startsAt: string) {
  const at = new Date(startsAt)
  const { day, time } = storeClock(at)
  const now = new Date()
  if (day === storeCalendarDay(now)) return `今天 ${time}`
  if (day === storeCalendarDay(now.getTime() + DAY)) return `明天 ${time}`
  return `${shortDate(day)} ${time}`
}

export function averageSpend(row: CustomerOverview) {
  return row.visit_count ? Number(row.total_spend) / row.visit_count : 0
}
