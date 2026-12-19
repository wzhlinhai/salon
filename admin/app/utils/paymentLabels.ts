// 收款方式的显示名只有这一张表（#709）；收银台、小票、售后、日结、报表和还款共用。
// 叫法按术语表：card 统一叫「卡余额」（不再叫「储值卡」）；卡本金/卡赠送金沿用 paymethod 的标签。
export const PAYMENT_LABELS: Record<string, string> = {
  cash: '现金',
  unionpay: '银联',
  wechat: '微信',
  alipay: '支付宝',
  groupbuy: '团购',
  debt: '挂账',
  card: '卡余额',
  count: '扣次',
  red_packet: '红包',
  card_principal: '卡本金',
  card_bonus: '卡赠送金'
}

export function paymentLabel(method: string): string {
  return PAYMENT_LABELS[method] ?? method
}

// 收银台可录入的现场收款方式（不含系统生成的团购、卡余额/挂账/红包等特殊方式）。
export const CASHIER_METHOD_LABELS = ['cash', 'unionpay', 'wechat', 'alipay'] as const
export const cashierMethodItems = CASHIER_METHOD_LABELS.map(value => ({ label: paymentLabel(value), value }))
