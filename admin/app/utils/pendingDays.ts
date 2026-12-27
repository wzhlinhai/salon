import type { components } from './api'
import { addDays } from './datetime'

type List = components['schemas']['DayCloseList']

// 有营业、没日结也没封账的日子，早的在前。
export function pendingDays(list: Pick<List, 'items' | 'business_days' | 'sealed_through'>): string[] {
  const closed = new Set(list.items.map(c => c.business_date))
  return list.business_days.filter(d => !closed.has(d) && !(list.sealed_through && d <= list.sealed_through)).sort()
}

// 最近 31 天，不含今天（今天还没营业完，后端也只收昨天及以前）。
export async function fetchPendingDays(api: ReturnType<typeof useApi>, today: string): Promise<{ data?: string[], error?: unknown }> {
  const { data, error } = await api.POST('/api/ops/list_day_closes', { body: { date_from: addDays(today, -31), date_to: addDays(today, -1) } })
  return data ? { data: pendingDays(data) } : { error }
}
