import type { components } from './api'

type Item = components['schemas']['Item']

// 改一个项目要把整份资料带回去：照现有的值原样拼好，调用的地方只覆盖要改的那几项。
export function itemInput(item: Item): components['schemas']['UpdateItemInput'] {
  return {
    id: item.id,
    active: item.active,
    name: item.name,
    kind: item.kind,
    price: item.price,
    discountable: item.discountable,
    duration_minutes: item.duration_minutes,
    bookable: item.bookable,
    category_id: item.category?.id ?? null,
    labor_fee_amount: item.labor_fee_amount ?? null,
    labor_fee_percent: item.labor_fee_percent ?? null,
    positions: item.positions.map(p => ({ position_id: p.position_id, required: p.required, share_percent: p.share_percent ?? null })),
    member_prices: item.member_prices.map(m => ({ card_type_id: m.card_type_id, price: m.price })),
    level_prices: item.level_prices.map(l => ({ level_id: l.level_id, price: l.price })),
    aliases: [...item.aliases]
  }
}

// 岗位行里的比例是输入框的文字，空着就是不设。
export function positionInputs(rows: { position_id: string, required: boolean, share_percent: string | number }[]) {
  return rows.map(row => ({ position_id: row.position_id, required: row.required, share_percent: row.share_percent === '' ? null : Number(row.share_percent) }))
}
