import type { components } from './api'
import { shortDate } from './customer'
import { addDays } from './datetime'

type AutoSeal = components['schemas']['AutoSealStatus']

// 还没封账的一天什么时候自动封：正常写日期；被过期的挂单挡住时写清是哪天的挂单。
export function autoSealText(day: string, today: string, auto: AutoSeal): { text: string, blocked: boolean } {
  const lastDue = addDays(today, -auto.days - 1)
  if (auto.open_order_date && auto.open_order_date <= day && auto.open_order_date <= lastDue) {
    return { text: `${shortDate(auto.open_order_date)}有未结挂单，结账或撤单后自动封账`, blocked: true }
  }
  let on = addDays(day, auto.days + 1)
  if (auto.resumes_on && auto.resumes_on > on) on = auto.resumes_on
  return { text: on > today ? `${shortDate(on)}自动封账，封账后不可改价、撤单、补录` : '即将自动封账', blocked: false }
}
