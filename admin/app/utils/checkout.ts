// 收银结账的纯前端收款状态（#709）：默认方式、拆分/删行、什么时候重新试算、次卡被试算去掉后的处理。
// 计价、待收、次卡可用性/剩余次数、计价卡都由 preview_checkout 给出；这个 module 只决定「怎么填收款」。
import type { components } from '~/utils/api'
import { paymentAmountIssue, cents, money } from './cashier'
import { yuanFixed } from './money'
import { paymentLabel } from './paymentLabels'

export type Preview = components['schemas']['PreviewCheckout']
export type PaymentRow = { method: string, amount: string }
export type CountPayment = { order_item_id: string, card_id: string, amount: string, item_name: string, card_name: string }
export type MethodItem = { label: string, value: string }

export interface MethodContext {
  canViewCards: boolean
  cardBalanceCount: number
  cardCoversAll: boolean
  canDebt: boolean
}

// 收银台可用的收款方式：现金/银联/微信/支付宝 + 卡余额（有卡可付且没被卡价抵完）+ 挂账（认出顾客）。
// 显示名统一来自 paymentLabels，不再在收银台另写一份。
export function checkoutMethods(ctx: MethodContext): MethodItem[] {
  return [
    { label: paymentLabel('cash'), value: 'cash' },
    { label: paymentLabel('unionpay'), value: 'unionpay' },
    { label: paymentLabel('wechat'), value: 'wechat' },
    { label: paymentLabel('alipay'), value: 'alipay' },
    ...(ctx.canViewCards && ctx.cardBalanceCount > 0 && !ctx.cardCoversAll ? [{ label: paymentLabel('card'), value: 'card' }] : []),
    ...(ctx.canDebt ? [{ label: paymentLabel('debt'), value: 'debt' }] : [])
  ]
}

// 还没点收款方式时，结账按钮和提示都写这一句。
export const PICK_METHOD = '先选收款方式'

// 默认收款方式：选着的计价卡余额够付当前待收（且卡余额方式可用）时默认卡余额；否则返回空，由前台自己点。
// 不默认现金：顾客扫了微信、前台直接点结账，就会记成现金，日结才对不上。
export function defaultMethod(opts: {
  selectedCard: { principal: string, bonus: string } | null | undefined
  due: string
  methods: MethodItem[]
}): string {
  const card = opts.selectedCard
  const usable = opts.methods.some(m => m.value === 'card')
  const due = cents(opts.due)
  return card && usable && due > 0 && cents(card.principal) + cents(card.bonus) >= due ? 'card' : ''
}

// 单方式收全款（默认/收起状态）的付款行；方式还没选（空）时没有付款行。大额按单笔上限拆多行，和原先一致。
export function defaultPayments(expected: string, method: string): PaymentRow[] {
  if (!method) return []
  let left = cents(expected)
  const out: PaymentRow[] = []
  while (left > 0) {
    const part = Math.min(left, 9_999_999_999)
    out.push({ method, amount: money(part) })
    left -= part
  }
  return out
}

// 点「分开付」/「添加收款方式」时新加的一行：默认一种本次还没用过、且不自动选的常见方式（优先非卡余额/挂账），金额是还差的待收。
export function nextSplitRow(payments: PaymentRow[], methods: MethodItem[], expected: string, opts?: { preferNonCard?: boolean }): PaymentRow {
  const used = new Set(payments.map(p => p.method))
  const total = payments.reduce((sum, p) => sum + cents(p.amount), 0)
  const left = cents(expected) - total
  const preferred = opts?.preferNonCard === false ? methods[0] : methods.find(m => !used.has(m.value) && m.value !== 'card' && m.value !== 'debt')
  const method = preferred?.value ?? 'cash'
  return { method, amount: left > 0 ? money(left) : '0.00' }
}

// 删掉一行分开付：只剩一行时收回「单方式收全款」，按剩下那种方式收全额。
export function removeSplitRow(payments: PaymentRow[], index: number, expected: string, opts?: { counter: boolean, splitting: boolean }): { payments: PaymentRow[], single?: string, collapsed: boolean } {
  const next = payments.filter((_, i) => i !== index)
  const last = next[0]
  if (opts?.counter && opts.splitting && next.length === 1 && last) {
    return { payments: defaultPayments(expected, last.method), single: last.method, collapsed: true }
  }
  return { payments: next, collapsed: false }
}

// 次卡可用清单直接取后端结论（#709）；这里不再判断卡是否过期/次数是否用完，只按项目行筛出 preview.count_options。
export function countOptionsForLine(preview: Preview | null | undefined, orderItemID: string) {
  if (!preview) return []
  return preview.count_options.filter(o => o.order_item_id === orderItemID)
}

// 某行用次卡可抵扣的金额（后端按当前计价给出的折后价）；行没有可用次卡时为空字符串。
export function countOptionAmount(preview: Preview | null | undefined, orderItemID: string): string {
  return countOptionsForLine(preview, orderItemID)[0]?.amount ?? ''
}

// 次卡弹窗的卡选项：每张可用卡显示剩多少次（后端给的 remaining）。
export function countCardOptionsForLine(preview: Preview | null | undefined, orderItemID: string): { label: string, value: string }[] {
  return countOptionsForLine(preview, orderItemID).map(o => ({ label: `${o.card_type_name}（剩 ${o.remaining} 次）`, value: o.card_id }))
}

// 从试算结论里为「某行 + 某张次卡」生成一条次卡抵扣；该卡对该行已不可用（过期/用完/行已去掉）时返回 null。
export function countPaymentFromPreview(preview: Preview, item: { id: string, item_name: string }, cardID: string): CountPayment | null {
  const option = countOptionsForLine(preview, item.id).find(o => o.card_id === cardID)
  if (!option || cents(option.amount) <= 0) return null
  return { order_item_id: item.id, card_id: option.card_id, amount: option.amount, item_name: item.item_name, card_name: option.card_type_name }
}

// 试算回来（或次卡被去掉/过期/次数用完）后重算已选的次卡抵扣：行不在了、后端不再给出该卡或折后为 0 的去掉；
// 否则用后端新给的抵扣金额更新。这就是「次卡被试算去掉后的处理」。
export function repriceCountPayments(selected: CountPayment[], preview: Preview): CountPayment[] {
  return selected.flatMap((payment) => {
    const option = preview.count_options.find(o => o.order_item_id === payment.order_item_id && o.card_id === payment.card_id)
    if (!option || cents(option.amount) <= 0) return []
    return [{ ...payment, amount: option.amount, card_name: option.card_type_name }]
  })
}

// 待收金额只取后端 preview.expected_cash（实收减团购、再减已提交的次卡抵扣）。预览没回来时按空态处理。
export function expectedCash(preview: Preview | null | undefined): string {
  return preview?.expected_cash ?? '0.00'
}

// 团购抵扣合计（来自后端返回的团购支付行）与已选次卡抵扣合计；只用于分行展示，不参与待收计算。
export function groupbuyTotal(preview: Preview | null | undefined): number {
  return (preview?.payments ?? []).filter(p => p.method === 'groupbuy').reduce((sum, p) => sum + cents(p.amount), 0)
}
export function countPaymentTotal(countPayments: CountPayment[]): number {
  return countPayments.reduce((sum, p) => sum + cents(p.amount), 0)
}

// 下一次 preview_checkout 该带哪张计价卡（undefined 表示不带卡、按原价试算）：
// 只有这次会用卡余额付款（且有卡余额付款行）、卡价下还没被次卡/团购抵完时带选中的卡；否则不带卡。
// pricingCardMismatch 的「期望卡」与重新试算/次卡变化刷新时实际发给后端的卡都用这一个函数，避免两处漂移。
export function requestedPricingCardID(opts: { selectedCardID: string | null | undefined, cardCoversAll: boolean, payments: PaymentRow[], none: string }): string | undefined {
  if (!opts.selectedCardID || opts.selectedCardID === opts.none || opts.cardCoversAll) return undefined
  return opts.payments.some(row => row.method === 'card') ? opts.selectedCardID : undefined
}

// 计价卡不一致判断：只有用卡余额付款时才按计价卡折价；选了计价卡却改用现金/微信，或次卡/团购已抵完没有卡余额付款，
// 试算按哪张卡算（后端 pricing_card_id）应与眼下的收款对不上，需要按收款重新试算。
// 待收 > 0 却还没有收款行：默认方式是卡余额时，是刚试算完、收款区还没填上的一瞬间，不算对不上；
// 默认方式为空时是等前台自己选，按原价算，免得先报了卡价、点了微信又涨回原价。
export function pricingCardMismatch(opts: { preview: Preview | null | undefined, selectedCardID: string | null | undefined, cardCoversAll: boolean, payments: PaymentRow[], defaultMethod: string, due: string, none: string }): boolean {
  const p = opts.preview
  if (!p || opts.selectedCardID === opts.none || !opts.selectedCardID) return false
  const want = requestedPricingCardID(opts) ?? null
  return (opts.payments.length > 0 || cents(opts.due) === 0 || !opts.defaultMethod) && (p.pricing_card_id ?? null) !== want
}

// 试算回来后：若后端仍按某张计价卡算且待收为 0（卡价下已被次卡/团购抵完），记住卡已覆盖全部，
// 收款方式里不再出现卡余额，免得按原价补差时又默认点上卡余额、来回试算。
export function cardCoversAllAfterPreview(opts: { preview: Preview | null | undefined, due: string }): boolean {
  return !!opts.preview?.pricing_card_id && cents(opts.due) === 0
}

// 提交/付款区的提示：计价未更新 → 卡余额支付没选计价卡 → 没选收款方式 → 金额录入校验。组件只显示这个结果。
export function paymentIssueFor(opts: { mismatch: boolean, usesCardBalance: boolean, selectedCardID: string | null | undefined, none: string, payments: PaymentRow[], due: string }): string {
  if (opts.mismatch) return '计价未更新，点「重新计价」再算一次'
  if (opts.usesCardBalance && (!opts.selectedCardID || opts.selectedCardID === opts.none)) return '卡余额支付请先选择计价卡'
  if (!opts.payments.length && cents(opts.due) > 0) return PICK_METHOD
  const unpicked = opts.payments.findIndex(row => !row.method)
  if (unpicked !== -1) return `第 ${unpicked + 1} 笔${PICK_METHOD}`
  return paymentAmountIssue(opts.payments, opts.due)
}

// 结账按钮上的字：没选方式写「先选收款方式」，选了一种写明收的是哪种、多少，点下去之前就能看出记错没有。
// compact：手机底部那条旁边已经有待收金额，按钮不再写。
export function checkoutLabel(opts: { payments: PaymentRow[], due: string, stale: boolean, compact: boolean }): string {
  if (opts.stale) return '重新计价'
  const amount = opts.compact ? '' : ` ${yuanFixed(opts.due)}`
  if (cents(opts.due) > 0 && (!opts.payments.length || opts.payments.some(row => !row.method))) return PICK_METHOD
  const [method, ...rest] = [...new Set(opts.payments.map(row => row.method))]
  if (!method || rest.length) return `结账${amount}`
  if (method === 'card') return `扣卡余额${amount}`
  if (method === 'debt') return `挂账${amount}`
  return `${paymentLabel(method)}${opts.compact ? '收款' : '收'}${amount}`
}
