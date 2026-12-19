import type { components } from '~/utils/api'
import { PAYMENT_LABELS, paymentLabel } from './paymentLabels'

type Aftersale = components['schemas']['Aftersale']
type RefundMethod = components['schemas']['RefundLine']['method']

// 售后单的几种叫法，看板、详情、开单弹窗共用。
export const aftersaleTypeLabels: Record<Aftersale['type'], string> = {
  repair: '修补',
  redo: '重做',
  partial_refund: '部分退款',
  full_refund: '全额退款'
}

export const aftersaleStatusLabels: Record<Aftersale['status'], string> = {
  pending: '待审批',
  approved: '已批准',
  rejected: '已拒绝'
}

// 退款去向：现金/银联/微信/支付宝沿用收款方式名；卡本金写「退回卡本金」（paymethod 卡本金标签的退款语境）。
export const refundMethodLabels: Record<RefundMethod, string> = {
  cash: paymentLabel('cash'),
  unionpay: paymentLabel('unionpay'),
  wechat: paymentLabel('wechat'),
  alipay: paymentLabel('alipay'),
  card_principal: '退回' + paymentLabel('card_principal')
}

export function isRefundType(type: Aftersale['type']) {
  return type === 'partial_refund' || type === 'full_refund'
}

// 一张售后单要退的合计（按分加，免得小数误差）。
export function refundTotal(row: Pick<Aftersale, 'refund_lines'>) {
  return money(row.refund_lines.reduce((sum, line) => sum + cents(line.amount), 0))
}

// 原单的收款方式（详情里「原单」一行）：统一用 utils/paymentLabels 的收款方式名（card = 卡余额，#709）。
export const orderPaymentLabels: Record<string, string> = PAYMENT_LABELS
