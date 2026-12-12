import { addDays } from '~/utils/datetime'

// 已结、挂单上换人、撤单、改价能不能做：和后端 checkEdit（backend/internal/orders/change.go）同一条规则。
// 时间窗口按营业日算（今天往前 windowDays 天以内，含当天）；本人范围只能改自己开的或自己在岗位上的单。
// 这个文件不用 Nuxt 的自动导入，单元测试（test/unit）能直接引。
export interface OrderGrant {
  scope: 'self' | 'store'
  windowDays: number | null
}

export interface GrantedOrder {
  business_date: string
  opened_by: string
  items: { positions: { staff_id?: string | null }[] }[]
}

export function mayChangeOrder(grant: OrderGrant | null, order: GrantedOrder | null, today: string, staffID: string | undefined) {
  if (!grant || !order) return false
  // 营业日还没读到就不知道窗口到哪天，先不给改。
  if (grant.windowDays !== null && (!today || order.business_date < addDays(today, -grant.windowDays))) return false
  if (grant.scope === 'self') {
    return order.opened_by === staffID || order.items.some(item => item.positions.some(p => p.staff_id === staffID))
  }
  return true
}
