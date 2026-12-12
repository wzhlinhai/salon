import { describe, expect, it } from 'vitest'
import { mayChangeOrder } from '../../app/utils/orderGrant'

const order = (day: string, openedBy = 'desk', staff: string[] = ['stylist']) => ({
  business_date: day,
  opened_by: openedBy,
  items: [{ positions: staff.map(id => ({ staff_id: id })) }]
})

describe('mayChangeOrder', () => {
  it('窗口按营业日算：今天往前 N 天以内能改，再早一天不能', () => {
    const grant = { scope: 'store' as const, windowDays: 7 }
    expect(mayChangeOrder(grant, order('2026-12-06'), '2026-12-13', 'boss')).toBe(true)
    expect(mayChangeOrder(grant, order('2026-12-05'), '2026-12-13', 'boss')).toBe(false)
  })

  it('窗口 0 天只能改当天', () => {
    const grant = { scope: 'store' as const, windowDays: 0 }
    expect(mayChangeOrder(grant, order('2026-12-13'), '2026-12-13', 'desk')).toBe(true)
    expect(mayChangeOrder(grant, order('2026-12-12'), '2026-12-13', 'desk')).toBe(false)
  })

  it('营业日还没读到时有窗口的权限先不给改', () => {
    expect(mayChangeOrder({ scope: 'store', windowDays: 7 }, order('2026-12-13'), '', 'boss')).toBe(false)
  })

  it('不限天数（老板）什么时候的单都能改', () => {
    expect(mayChangeOrder({ scope: 'store', windowDays: null }, order('2025-01-01'), '2026-12-13', 'boss')).toBe(true)
  })

  it('本人范围只能改自己开的或自己在岗位上的单', () => {
    const grant = { scope: 'self' as const, windowDays: 0 }
    expect(mayChangeOrder(grant, order('2026-12-13', 'me', []), '2026-12-13', 'me')).toBe(true)
    expect(mayChangeOrder(grant, order('2026-12-13', 'desk', ['me']), '2026-12-13', 'me')).toBe(true)
    expect(mayChangeOrder(grant, order('2026-12-13', 'desk', ['other']), '2026-12-13', 'me')).toBe(false)
  })

  it('没有这项权限或没有单就不能改', () => {
    expect(mayChangeOrder(null, order('2026-12-13'), '2026-12-13', 'boss')).toBe(false)
    expect(mayChangeOrder({ scope: 'store', windowDays: null }, null, '2026-12-13', 'boss')).toBe(false)
  })
})
