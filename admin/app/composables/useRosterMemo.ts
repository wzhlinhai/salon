import type { components, paths } from '~/utils/api'

// 点进一位顾客的档案前，名册当时的样子；回来时照原样摆出来。只放在内存里，刷新就没了。
interface RosterMemo {
  path: string
  viewer: string
  items: paths['/api/ops/list_customer_overview']['post']['responses']['200']['content']['application/json']['items']
  total: number
  segments: paths['/api/ops/get_customer_segments']['post']['responses']['200']['content']['application/json'] | null
  staff: components['schemas']['StaffOption'][]
  query: string
  sort: string
  responsible: string
  offset: number
  scroll: number
}

const memo = shallowRef<RosterMemo | null>(null)

export const useRosterMemo = () => memo
