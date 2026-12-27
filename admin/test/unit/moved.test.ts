import { describe, expect, it } from 'vitest'
import { movedTo, redirectFor } from '~/utils/moved'

describe('旧网址转到新页面', () => {
  it.each([
    ['/rotation', '/', undefined],
    ['/inbox', '/', '#inbox'],
    ['/payroll', '/staff', undefined],
    ['/reports/wages', '/staff', undefined],
    ['/groupbuy-month', '/reports', '#groupbuy'],
    ['/reports/business', '/reports', undefined],
    ['/reports/stored-value', '/reports', '#cards'],
    ['/reports/debts/', '/reports', '#debts'],
    ['/items', '/settings/items', undefined],
    ['/ai-runs', '/settings', undefined],
    ['/rules', '/settings', undefined],
    ['/settings/performance', '/settings/commission', undefined],
    ['/settings/business', '/settings/store', undefined],
    ['/settings/trends', '/settings', undefined]
  ])('%s 到 %s', (from, path, hash) => {
    const moved = movedTo(from)
    expect(moved?.path).toBe(path)
    expect(moved?.hash).toBe(hash)
  })

  it('带上还用得着的查询参数', () => {
    expect(movedTo('/closing', { date: '2026-12-25' })?.query).toEqual({ date: '2026-12-25', view: 'close' })
    expect(movedTo('/aftersales', { order: 'o1' })?.query).toEqual({ aftersale: 'o1' })
    expect(movedTo('/aftersales')).toEqual({ path: '/cashier', query: {}, hash: '#aftersales' })
    expect(movedTo('/reports/items', { from: '2026-12-01' })?.query).toEqual({ from: '2026-12-01' })
  })

  it('新页面自己不再跳转', () => {
    for (const path of ['/', '/bookings', '/cashier', '/customers', '/staff', '/reports', '/settings', '/settings/items']) expect(movedTo(path)).toBeNull()
  })

  it('目标页没重做好时，旧页面照常打开', () => {
    expect(redirectFor('/payroll', {}, [])).toBeNull()
    expect(redirectFor('/payroll', {}, ['/staff'])?.path).toBe('/staff')
    expect(redirectFor('/inbox', {}, ['/staff'])).toBeNull()
    expect(redirectFor('/inbox', {}, ['/'])?.hash).toBe('#inbox')
  })
})
