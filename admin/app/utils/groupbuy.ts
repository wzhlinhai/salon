import type { components } from '~/utils/api'

type Platform = components['schemas']['CreateDealInput']['platform']

// 团购平台：收银验券、团购商品登记共用一份名字。
export const platformItems: { label: string, value: Platform }[] = [{ label: '美团', value: 'meituan' }, { label: '抖音', value: 'douyin' }]

export function platformLabel(value: string) {
  return platformItems.find(p => p.value === value)?.label ?? value
}

// 券和核销单的状态（验券结果 unused / redeemed / revoked / invalid，核销单 pending / unknown / redeemed / revoked / failed）。
const couponStatusLabels: Record<string, string> = {
  unused: '未使用',
  redeemed: '已核销',
  revoked: '已撤销',
  invalid: '券无效',
  pending: '核销中',
  unknown: '结果未知',
  failed: '核销失败'
}

export function couponStatusLabel(value: string) {
  return couponStatusLabels[value] ?? value
}

// 核销后选团购商品（设计审查 P0-3）：这个平台只有一个启用的商品时替前台选上；两个及以上不默认，
// 下拉第一行是「选择团购商品」，选了才能开单或关联，免得默认第一个开错价。收银团购面板和「关联团购券到挂单」共用。
export function dealChoice<D extends { id: string, name: string, purchase_price: string, active: boolean }>(deals: D[], none: string) {
  const active = deals.filter(d => d.active)
  return {
    initial: active.length === 1 ? (active[0]?.id ?? none) : none,
    items: [
      ...(active.length > 1 ? [{ label: '选择团购商品', value: none }] : []),
      ...active.map(d => ({ label: `${d.name}（购买价 ${d.purchase_price}）`, value: d.id }))
    ]
  }
}
