import { describe, expect, it } from 'vitest'
import { cleanPageContext, contextualStarters } from '~/utils/pageContext'

const id = '0b6f3c1e-5d1a-4c47-9a8e-2f1d3b4c5a6e'

describe('cleanPageContext', () => {
  it('格式对的原样带上', () => {
    expect(cleanPageContext({ page: '预约看板', date: '2026-12-11', kind: 'appointment', id }))
      .toEqual({ page: '预约看板', date: '2026-12-11', kind: 'appointment', id })
  })

  it('格式不对的部分丢掉，不让整句话发不出去', () => {
    expect(cleanPageContext({ page: '顾客档案', kind: 'customer', id: 'new' })).toEqual({ page: '顾客档案' })
    expect(cleanPageContext({ page: '<b>页面</b>', date: '12/11' })).toBeUndefined()
    expect(cleanPageContext({ page: '收银台', id })).toEqual({ page: '收银台' })
  })

  it('没有内容就不带', () => {
    expect(cleanPageContext(undefined)).toBeUndefined()
    expect(cleanPageContext({})).toBeUndefined()
  })
})

describe('contextualStarters', () => {
  const allowAll = () => true

  it('顾客详情页给出配方偏好、帮预约、查卡余额', () => {
    const labels = contextualStarters({ page: '顾客档案', kind: 'customer', id }, `/customers/${id}`, allowAll).map(s => s.label)
    expect(labels).toEqual(['上次配方与偏好', '为该顾客预约', '查看卡余额'])
  })

  it('收银、预约、日结、报表页各自给出对应上下文建议', () => {
    expect(contextualStarters({ page: '收银台' }, '/cashier', allowAll)[0]?.label).toBe('本单最优结账方式')
    expect(contextualStarters({ page: '预约看板' }, '/bookings', allowAll)[0]?.label).toBe('今日预约冲突与空档')
    expect(contextualStarters({ page: '日结' }, '/cashier', allowAll)[0]?.label).toBe('核对今日异常单据')
    expect(contextualStarters(undefined, '/reports/business', allowAll)[0]?.label).toBe('本周与上周营收对比')
  })

  it('无专属上下文或无对应权限时退回常用入口', () => {
    const labels = contextualStarters(undefined, '/', p => p === 'order.create').map(s => s.label)
    expect(labels).toEqual(['开单'])
  })
})
