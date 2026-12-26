import type { components } from '~/utils/api'
import { formatStamp } from './datetime'
import { yuan, yuanFixed } from './money'

type Order = components['schemas']['Order']

// 收银页几块共用的小工具。金额按分算，免得小数相加出误差。
export function cents(value: string) {
  const n = Number(value || '0')
  return Number.isFinite(n) ? Math.round(n * 100) : 0
}

export function money(value: number) {
  const sign = value < 0 ? '-' : ''
  const absolute = Math.abs(value)
  return `${sign}${Math.trunc(absolute / 100)}.${String(absolute % 100).padStart(2, '0')}`
}

// 校验正在填写的收款，不代表已经收到钱。次卡、团购抵完时可以没有现场付款行；有行就要逐笔大于零。
export function paymentAmountIssue(payments: { amount: string }[], expected: string) {
  // 按接口的 money.Amount 校验原文，不能先四舍五入后误把 1.001 当成 1.00。
  const invalid = payments.findIndex(p => p.amount && !/^(0|[1-9]\d{0,7})(\.\d{1,2})?$/.test(p.amount))
  if (invalid !== -1) return `第 ${invalid + 1} 笔金额格式不正确，请填写正数，最多两位小数`
  const total = payments.reduce((sum, p) => sum + cents(p.amount), 0)
  const difference = cents(expected) - total
  if (difference) return `已录入 ${yuanFixed(money(total))}，${difference > 0 ? '尚差' : '超出'} ${yuanFixed(money(Math.abs(difference)))}`
  const empty = payments.findIndex(p => cents(p.amount) === 0)
  if (empty !== -1) return `请填写第 ${empty + 1} 笔金额，或删除该行`
  return ''
}

export function orderItemNames(order: Order) {
  return order.items.filter(i => !i.removed_at).map(i => i.item_name).join('、') || '无项目'
}

// 团购券的两个关联入口共用「进行中」的辨认线索。短单号仅用于核对，关联始终用完整 ID。
export function openOrderOption(order: Order, customer: string, staff: string, showID: boolean) {
  return {
    value: order.id,
    label: `${customer} · ${orderItemNames(order)}`,
    detail: [
      `${formatStamp(order.opened_at)} 开单`,
      staff,
      `应收 ${yuan(order.receivable)}`,
      order.backfill ? `补录 ${order.business_date}` : '',
      showID ? `单号 ${order.id.slice(0, 8)}` : ''
    ].filter(Boolean)
  }
}

export type CouponOrderOption = ReturnType<typeof openOrderOption>

// 每做完一步把光标放回扫码框，扫码枪接着就能扫下一张。手机宽度（设计审查 P2-20）
// 单子在扫码框下面，光标回去时不把页面拉回顶上，免得刚滚到的当前单又跑走。
export function focusScan() {
  const preventScroll = !window.matchMedia('(min-width: 1024px)').matches
  document.querySelector<HTMLInputElement>('input[aria-label="扫码或输入手机号、券码"]')?.focus({ preventScroll })
}

// 开单表单的项目行转成 open_order 的 items：只带选了人的岗位。
export function orderItemsInput(rows: { item_id: string, staff: Record<number, string> }[], items: { id: string, positions: { slot: number }[] }[]) {
  return rows.filter(r => r.item_id).map(row => ({
    item_id: row.item_id,
    staff: [...(items.find(i => i.id === row.item_id)?.positions ?? [])]
      .sort((a, b) => a.slot - b.slot)
      .filter(p => row.staff[p.slot])
      .map(p => ({ slot: p.slot, staff_id: row.staff[p.slot]! }))
  }))
}
