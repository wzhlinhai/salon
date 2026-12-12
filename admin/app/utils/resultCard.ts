import type { components } from '~/utils/api'

// AI 对话里的结果卡片（工单 #616 第三部分，ADR-0020）：AI 调成功一个只读工具，回答下面另显示一张卡片。
// 卡片只带操作名和参数，不带结果：这里按本人权限用同样的参数再调一次，显示真名和卡片上的几项数，和报表页、档案页取的是同一个接口。
// 只认下面这几个操作，参数也只取认得的字段；认不得的卡片不显示（后端以后加了种类，旧页面不报错）。
export type ResultCard = components['schemas']['ResultCard']
type BusinessReportInput = components['schemas']['BusinessReportInput']
type SearchCustomersInput = components['schemas']['SearchCustomersInput']

export type ResultCardRequest
  = | { op: 'get_business_report', body: BusinessReportInput }
    | { op: 'get_customer', body: { id: string } }
    | { op: 'search_customers', body: SearchCustomersInput }

const uuidPattern = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i
const dayPattern = /^\d{4}-\d{2}-\d{2}$/
const monthPattern = /^\d{4}-\d{2}$/

function object(value: unknown): Record<string, unknown> | null {
  return value && typeof value === 'object' && !Array.isArray(value) ? value as Record<string, unknown> : null
}

// 卡片要调的接口和参数；操作不认得、参数不像样就返回 null，卡片不显示。
export function resultCardRequest(card: ResultCard): ResultCardRequest | null {
  const params = object(card.params)
  if (!params) return null
  switch (card.op) {
    case 'get_business_report': {
      const { from, to, granularity } = params
      const pattern = granularity === 'month' ? monthPattern : granularity === 'day' ? dayPattern : null
      if (!pattern || typeof from !== 'string' || typeof to !== 'string' || !pattern.test(from) || !pattern.test(to)) return null
      return { op: card.op, body: { from, to, granularity: granularity as BusinessReportInput['granularity'] } }
    }
    case 'get_customer':
      return typeof params.id === 'string' && uuidPattern.test(params.id) ? { op: card.op, body: { id: params.id } } : null
    case 'search_customers': {
      const body: SearchCustomersInput = {}
      if (typeof params.query === 'string') body.query = params.query
      if (typeof params.include_unidentified === 'boolean') body.include_unidentified = params.include_unidentified
      if (typeof params.responsible_staff_id === 'string' && uuidPattern.test(params.responsible_staff_id)) body.responsible_staff_id = params.responsible_staff_id
      if (Number.isInteger(params.limit) && (params.limit as number) > 0) body.limit = params.limit as number
      if (Number.isInteger(params.offset) && (params.offset as number) >= 0) body.offset = params.offset as number
      return { op: card.op, body }
    }
  }
  return null
}

// 营业报表卡片点开的报表页：同样的粒度和起止，报表页按地址栏还原范围。
export function businessReportLink(body: BusinessReportInput) {
  const query = new URLSearchParams({ g: body.granularity, from: body.from, to: body.to })
  return `/reports/business?${query.toString()}`
}

// 卡片标题上的时间段：同一天写一天，否则写起止。
export function periodText(body: BusinessReportInput) {
  return body.from === body.to ? body.from : `${body.from} 至 ${body.to}`
}
