import { describe, expect, it } from 'vitest'
import { businessReportLink, periodText, resultCardRequest, type ResultCard } from '../../app/utils/resultCard'

const id = '0b5c3a3e-1f43-4c55-9a5c-1b2a3c4d5e6f'

function card(op: string, params: unknown): ResultCard {
  return { tool_call_id: 'c1', kind: 'report', op, params }
}

describe('resultCardRequest', () => {
  it('营业报表只取起止和粒度，格式不对就不显示', () => {
    expect(resultCardRequest(card('get_business_report', { from: '2026-12-01', to: '2026-12-12', granularity: 'day', extra: 1 })))
      .toEqual({ op: 'get_business_report', body: { from: '2026-12-01', to: '2026-12-12', granularity: 'day' } })
    expect(resultCardRequest(card('get_business_report', { from: '2026-11', to: '2026-12', granularity: 'month' }))?.body)
      .toEqual({ from: '2026-11', to: '2026-12', granularity: 'month' })
    expect(resultCardRequest(card('get_business_report', { from: '2026-11', to: '2026-12', granularity: 'day' }))).toBeNull()
    expect(resultCardRequest(card('get_business_report', { from: '2026-12-01', to: '2026-12-12', granularity: 'week' }))).toBeNull()
  })

  it('顾客档案只认编号', () => {
    expect(resultCardRequest(card('get_customer', { id }))).toEqual({ op: 'get_customer', body: { id } })
    expect(resultCardRequest(card('get_customer', { id: '王姐' }))).toBeNull()
  })

  it('查找顾客只带认得的参数', () => {
    expect(resultCardRequest(card('search_customers', { query: '王', limit: 5, offset: -1, responsible_staff_id: 'x', other: true })))
      .toEqual({ op: 'search_customers', body: { query: '王', limit: 5 } })
  })

  it('认不得的操作和不是对象的参数都不显示', () => {
    expect(resultCardRequest(card('void_order', { id }))).toBeNull()
    expect(resultCardRequest(card('get_customer', [id]))).toBeNull()
    expect(resultCardRequest(card('get_customer', null))).toBeNull()
  })
})

describe('营业报表卡片的链接和时间段', () => {
  it('点开报表页带上同样的范围', () => {
    expect(businessReportLink({ from: '2026-12-01', to: '2026-12-12', granularity: 'day' })).toBe('/reports/business?g=day&from=2026-12-01&to=2026-12-12')
    expect(periodText({ from: '2026-12-12', to: '2026-12-12', granularity: 'day' })).toBe('2026-12-12')
    expect(periodText({ from: '2026-11', to: '2026-12', granularity: 'month' })).toBe('2026-11 至 2026-12')
  })
})
