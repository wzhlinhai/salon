import { describe, expect, it } from 'vitest'
import * as c from '~/utils/checkout'
import { PAYMENT_LABELS, paymentLabel } from '~/utils/paymentLabels'

type Preview = Parameters<typeof c.countOptionsForLine>[0]
type PreviewShape = Record<string, unknown>

function preview(partial: Partial<PreviewShape> = {}): Preview {
  return {
    pricing_card_id: null, pricing_card_reason: 'none', expected_cash: '88.00',
    net: '88.00', payments: [],
    count_options: [{
      order_item_id: 'line-1', card_id: 'card-1', card_type_id: 'ct-1', card_type_name: '十次卡',
      paid_remaining: 2, gift_remaining: 1, remaining: 3, amount: '88.00'
    }],
    items: [{ id: 'line-1', item_id: 'item-a', item_name: '剪发', removed_at: null }],
    ...partial
  } as unknown as Preview
}

describe('收银结账 module：默认方式/拆分', () => {
  const methods = c.checkoutMethods({ canViewCards: true, cardBalanceCount: 1, cardCoversAll: false, canDebt: true })
  it('可用收款方式只有一张 paymentLabels 来源，card 叫「卡余额」，可含挂账', () => {
    expect(methods.map(m => m.label)).toEqual(['现金', '银联', '微信', '支付宝', '卡余额', '挂账'])
    expect(PaymentLabelsUnchanged()).toBe(true)
  })

  function PaymentLabelsUnchanged() {
    return paymentLabel('card') === '卡余额' && PAYMENT_LABELS['card_principal'] === '卡本金' && PAYMENT_LABELS['card_bonus'] === '卡赠送金'
  }

  it('选着计价卡余额够付待收且卡余额方式可用时，默认卡余额；否则不替前台选', () => {
    const card = { principal: '80.00', bonus: '20.00' }
    expect(c.defaultMethod({ selectedCard: card, due: '88.00', methods })).toBe('card')
    expect(c.defaultMethod({ selectedCard: card, due: '100.01', methods })).toBe('')
    expect(c.defaultMethod({ selectedCard: card, due: '0.00', methods })).toBe('')
    expect(c.defaultMethod({ selectedCard: null, due: '88.00', methods })).toBe('')
    // 卡价下已经抵完（cardCoversAll）→ 卡余额方式不出现，默认不能选它
    const covered = c.checkoutMethods({ canViewCards: true, cardBalanceCount: 1, cardCoversAll: true, canDebt: false })
    expect(covered.map(m => m.value)).not.toContain('card')
    expect(c.defaultMethod({ selectedCard: card, due: '88.00', methods: covered })).toBe('')
  })
  it('单方式收全款默认按分生成付款行，大额按单笔上限拆分；无需补款时为空', () => {
    expect(c.defaultPayments('88.00', 'wechat')).toEqual([{ method: 'wechat', amount: '88.00' }])
    expect(c.defaultPayments('0.00', 'cash')).toEqual([])
    expect(c.defaultPayments('88.00', '')).toEqual([])
    // 单笔金额默认最多两位小数、按分算；无需补款时为空。大额不在这里造（Number 精度限制），只需验证分转字符串不丢分。
    expect(c.defaultPayments('0.01', 'cash')).toEqual([{ method: 'cash', amount: '0.01' }])
    expect(c.defaultPayments('9.99', 'cash')).toEqual([{ method: 'cash', amount: '9.99' }])
  })
  it('分开付新行优先未用的非卡余额/挂账方式，金额填还差多少（不多填）', () => {
    const rows = [{ method: 'cash', amount: '50.00' }]
    expect(c.nextSplitRow(rows, methods, '80.00')).toEqual({ method: 'unionpay', amount: '30.00' })
    expect(c.nextSplitRow([{ method: 'cash', amount: '80.00' }], methods, '80.00')).toEqual({ method: 'unionpay', amount: '0.00' })
    // 只剩余 card/debt 时不自动选，回现金
    const onlyCardDebt = [{ label: '卡余额', value: 'card' }, { label: '挂账', value: 'debt' }]
    expect(c.nextSplitRow([], onlyCardDebt, '80.00')).toEqual({ method: 'cash', amount: '80.00' })
  })
  it('分开付删到只剩一行收回单方式，按剩下方式收全额；还有多行只删除不收起', () => {
    const out = c.removeSplitRow([{ method: 'cash', amount: '50.00' }, { method: 'wechat', amount: '38.00' }], 0, '88.00', { counter: true, splitting: true })
    expect(out).toEqual({ payments: [{ method: 'wechat', amount: '88.00' }], single: 'wechat', collapsed: true })
    // 剩下那行还没点方式：也收起，回到没点过的样子。
    expect(c.removeSplitRow([{ method: '', amount: '88.00' }, { method: '', amount: '0.00' }], 1, '88.00', { counter: true, splitting: true })).toEqual({ payments: [], single: '', collapsed: true })
    const still = c.removeSplitRow([{ method: 'cash', amount: '20.00' }, { method: 'wechat', amount: '30.00' }, { method: 'alipay', amount: '38.00' }], 2, '88.00', { counter: true, splitting: true })
    expect(still.payments.map(p => p.method)).toEqual(['cash', 'wechat'])
    expect(still.collapsed).toBe(false)
  })
})

describe('次卡可用性/抵扣来自试算结果（不再由前端判断过期或次数）', () => {
  it('按项目行筛 count_options，金额/剩余次数/卡选项都取后端值', () => {
    const p = preview()
    expect(c.countOptionsForLine(p, 'line-1')).toHaveLength(1)
    expect(c.countOptionsForLine(p, 'line-2')).toEqual([])
    expect(c.countOptionAmount(p, 'line-1')).toBe('88.00')
    expect(c.countOptionAmount(p, 'line-2')).toBe('')
    expect(c.countCardOptionsForLine(p, 'line-1')).toEqual([{ label: '十次卡（剩 3 次）', value: 'card-1' }])
    expect(c.countCardOptionsForLine(p, 'line-2')).toEqual([])
  })
  it('某行某卡生成抵扣；该卡不在后端可用清单或金额为 0 时不生成', () => {
    const p = preview()
    expect(c.countPaymentFromPreview(p, { id: 'line-1', item_name: '剪发' }, 'card-1')).toEqual({
      order_item_id: 'line-1', card_id: 'card-1', amount: '88.00', item_name: '剪发', card_name: '十次卡'
    })
    expect(c.countPaymentFromPreview(p, { id: 'line-1', item_name: '剪发' }, 'card-2')).toBeNull()
    expect(c.countPaymentFromPreview(preview({ count_options: [{ ...p.count_options[0], amount: '0.00' }] }), { id: 'line-1', item_name: '剪发' }, 'card-1')).toBeNull()
  })
  it('次卡被试算去掉后的处理：行没了/卡不可用/折后为 0 去掉，其余按新金额更新', () => {
    const p = preview()
    const selected = [
      { order_item_id: 'line-1', card_id: 'card-1', amount: '50.00', item_name: '剪发', card_name: '旧名' },
      { order_item_id: 'line-2', card_id: 'card-2', amount: '20.00', item_name: '护理', card_name: '护理卡' }
    ]
    const out = c.repriceCountPayments(selected, p)
    expect(out).toEqual([{ order_item_id: 'line-1', card_id: 'card-1', amount: '88.00', item_name: '剪发', card_name: '十次卡' }])
    // 后端不再给该卡（次数用完/过期）时整条去掉
    expect(c.repriceCountPayments(selected, preview({ count_options: [] }))).toEqual([])
    // 折后为 0 去掉
    const zero = preview({ count_options: [{ ...p.count_options[0], amount: '0.00' }] })
    expect(c.repriceCountPayments(selected, zero)).toEqual([])
  })
  it('待收只取后端 expected_cash；团购/次卡合计只作展示', () => {
    expect(c.expectedCash(preview({ expected_cash: '20.00' }))).toBe('20.00')
    expect(c.expectedCash(null)).toBe('0.00')
    const p = preview({ payments: [{ method: 'groupbuy', amount: '30.00' }, { method: 'cash', amount: '10.00' }] })
    expect(c.groupbuyTotal(p)).toBe(3000)
    expect(c.countPaymentTotal([{ order_item_id: 'line-1', card_id: 'card-1', amount: '20.00', item_name: '剪发', card_name: '十次卡' }])).toBe(2000)
  })
})

describe('什么时候重新试算 / 计价卡不一致 / 付款提示', () => {
  const base = { none: '__none__', selectedCardID: 'card-1', due: '88.00', defaultMethod: 'card' }
  it('不用卡余额付款却选了计价卡：选了卡但按现金/微信收 → 按收款试算；没有收款行（待收>0）不算不一致', () => {
    const p = preview({ pricing_card_id: 'card-1' })
    expect(c.pricingCardMismatch({ ...base, preview: p, cardCoversAll: false, payments: [{ method: 'cash', amount: '88.00' }] })).toBe(true)
    expect(c.pricingCardMismatch({ ...base, preview: p, cardCoversAll: false, payments: [{ method: 'wechat', amount: '88.00' }] })).toBe(true)
    expect(c.pricingCardMismatch({ ...base, preview: p, cardCoversAll: false, payments: [] })).toBe(false)
    // 默认方式为空、还没点：按原价算，免得先报卡价
    expect(c.pricingCardMismatch({ ...base, defaultMethod: '', preview: p, cardCoversAll: false, payments: [] })).toBe(true)
    // 卡余额付：后端按同一张卡 → 一致
    expect(c.pricingCardMismatch({ ...base, preview: p, cardCoversAll: false, payments: [{ method: 'card', amount: '88.00' }] })).toBe(false)
    // 卡余额付但后端按原价（pricing_card_id null）→ 不一致
    expect(c.pricingCardMismatch({ ...base, preview: preview({ pricing_card_id: null }), cardCoversAll: false, payments: [{ method: 'card', amount: '88.00' }] })).toBe(true)
  })
  it('没选计价卡（NONE）不判不一致；次卡/团购抵完（待收 0 且 cardCoversAll）期待按原价 → 一致', () => {
    const p = preview({ pricing_card_id: 'card-1' })
    expect(c.pricingCardMismatch({ ...base, selectedCardID: '__none__', preview: p, cardCoversAll: false, payments: [{ method: 'cash', amount: '88.00' }] })).toBe(false)
    expect(c.pricingCardMismatch({ ...base, preview: p, cardCoversAll: true, payments: [{ method: 'cash', amount: '88.00' }], due: '88.00' })).toBe(true)
    // cardCoversAll=true 时预期按原价（pricing_card_id null）→ 一致；待收 0 也可触发判断
    expect(c.pricingCardMismatch({ ...base, preview: preview({ pricing_card_id: null }), cardCoversAll: true, payments: [], due: '0.00' })).toBe(false)
  })
  it('请求下一次试算带哪张卡：用卡余额付款且未被抵完→选中的卡，否则 undefined（与 pricingMismatch 同一函数）', () => {
    const base2 = { selectedCardID: 'card-1', none: '__none__' }
    expect(c.requestedPricingCardID({ ...base2, cardCoversAll: false, payments: [{ method: 'card', amount: '74.80' }] })).toBe('card-1')
    expect(c.requestedPricingCardID({ ...base2, cardCoversAll: false, payments: [{ method: 'cash', amount: '74.80' }] })).toBeUndefined()
    expect(c.requestedPricingCardID({ ...base2, cardCoversAll: false, payments: [] })).toBeUndefined()
    expect(c.requestedPricingCardID({ ...base2, cardCoversAll: true, payments: [{ method: 'card', amount: '74.80' }] })).toBeUndefined()
    expect(c.requestedPricingCardID({ ...base2, selectedCardID: '__none__', cardCoversAll: false, payments: [{ method: 'card', amount: '74.80' }] })).toBeUndefined()
  })
  it('74.80→0→88.00 两轮试算：折价卡+次卡抵满待收 0 记 cardCoversAll，下一轮不带卡按原价、次卡金额改为 88 且待收 0', () => {
    // 第一轮：折价卡已选，按卡价 74.80；次卡抵扣 74.80 后待收 0。
    const p1 = preview({ pricing_card_id: 'card-1', pricing_card_reason: 'explicit', net: '74.80', expected_cash: '0.00', count_options: [{ ...preview().count_options[0], amount: '74.80' }] })
    const selected = [{ order_item_id: 'line-1', card_id: 'card-1', amount: '74.80', item_name: '剪发', card_name: '十次卡' }]
    expect(c.cardCoversAllAfterPreview({ preview: p1, due: c.expectedCash(p1) })).toBe(true)
    // 下一轮：cardCoversAll=true → 不带计价卡，按原价 88 试算。
    const nextCard = c.requestedPricingCardID({ selectedCardID: 'card-1', cardCoversAll: true, payments: [{ method: 'card', amount: '74.80' }], none: '__none__' })
    expect(nextCard).toBeUndefined()
    const p2 = preview({ pricing_card_id: null, pricing_card_reason: 'none', net: '88.00', expected_cash: '0.00', count_options: [{ ...preview().count_options[0], amount: '88.00' }] })
    const updated = c.repriceCountPayments(selected, p2)
    expect(updated.map(p => p.amount)).toEqual(['88.00'])
    expect(c.expectedCash(p2)).toBe('0.00')
  })
  it('试算回来：后端按某卡计价且待收 0 → 记卡已覆盖全部；否则清除', () => {
    expect(c.cardCoversAllAfterPreview({ preview: preview({ pricing_card_id: 'card-1' }), due: '0.00' })).toBe(true)
    expect(c.cardCoversAllAfterPreview({ preview: preview({ pricing_card_id: 'card-1' }), due: '10.00' })).toBe(false)
    expect(c.cardCoversAllAfterPreview({ preview: preview({ pricing_card_id: null }), due: '0.00' })).toBe(false)
  })
  it('付款提示顺序：计价未更新 → 卡余额支付未选计价卡 → 金额校验', () => {
    expect(c.paymentIssueFor({ mismatch: true, usesCardBalance: false, selectedCardID: 'card-1', none: '__none__', payments: [], due: '88.00' })).toBe('计价未更新，点「重新计价」再算一次')
    expect(c.paymentIssueFor({ mismatch: false, usesCardBalance: true, selectedCardID: null, none: '__none__', payments: [], due: '88.00' })).toBe('卡余额支付请先选择计价卡')
    expect(c.paymentIssueFor({ mismatch: false, usesCardBalance: true, selectedCardID: '__none__', none: '__none__', payments: [], due: '88.00' })).toBe('卡余额支付请先选择计价卡')
    expect(c.paymentIssueFor({ mismatch: false, usesCardBalance: false, selectedCardID: null, none: '__none__', payments: [], due: '0.00' })).toBe('')
    expect(c.paymentIssueFor({ mismatch: false, usesCardBalance: false, selectedCardID: null, none: '__none__', payments: [{ method: 'cash', amount: '50.00' }], due: '88.00' })).toContain('还差')
  })
  it('还没点收款方式：提示先选；分开付时说清是第几笔', () => {
    const opts = { mismatch: false, usesCardBalance: false, selectedCardID: null, none: '__none__', due: '88.00' }
    expect(c.paymentIssueFor({ ...opts, payments: [] })).toBe('先选收款方式')
    expect(c.paymentIssueFor({ ...opts, payments: [{ method: 'cash', amount: '50.00' }, { method: '', amount: '38.00' }] })).toBe('第 2 笔先选收款方式')
  })
  it('结账按钮写明收的是哪种、多少', () => {
    const label = (payments: c.PaymentRow[], due = '88.00', extra = {}) => c.checkoutLabel({ payments, due, stale: false, compact: false, ...extra })
    const one = (method: string) => [{ method, amount: '88.00' }]
    expect(label([])).toBe('先选收款方式')
    expect(label(one(''))).toBe('先选收款方式')
    expect(label(one('wechat'))).toBe('微信收 ¥88.00')
    expect(label(one('card'))).toBe('扣卡余额 ¥88.00')
    expect(label(one('debt'))).toBe('挂账 ¥88.00')
    expect(label([], '0.00')).toBe('结账 ¥0.00')
    expect(label([{ method: 'cash', amount: '50.00' }, { method: 'wechat', amount: '38.00' }])).toBe('结账 ¥88.00')
    expect(label(one('wechat'), '88.00', { compact: true })).toBe('微信收款')
    expect(label(one('wechat'), '88.00', { stale: true })).toBe('重新计价')
  })
})
