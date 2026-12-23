import { describe, expect, it } from 'vitest'
import { monthBrief, presetOf } from '~/utils/report'

describe('presetOf', () => {
  it('月初第一天，今天和本月是同一段，认作本月', () => {
    expect(presetOf({ granularity: 'day', from: '2026-12-01', to: '2026-12-01' }, '2026-12-01')).toBe('本月')
  })

  it('平常日子照对应的快捷范围', () => {
    expect(presetOf({ granularity: 'day', from: '2026-12-15', to: '2026-12-15' }, '2026-12-15')).toBe('今天')
    expect(presetOf({ granularity: 'day', from: '2026-12-01', to: '2026-12-15' }, '2026-12-15')).toBe('本月')
  })

  it('自己填的起止不对应任何快捷范围时为空', () => {
    expect(presetOf({ granularity: 'day', from: '2026-12-03', to: '2026-12-09' }, '2026-12-15')).toBe('')
  })
})

describe('monthBrief 办卡充值', () => {
  const text = (parts: ReturnType<typeof monthBrief>) => parts.map(p => p.text).join('')

  it('实收多少大字已经写了，这里只说比上月怎么样', () => {
    expect(text(monthBrief({ revenue: '1200', lastRevenue: '1000', cardSales: '4500' }))).toBe('实收比上月同期多 20%；另有办卡充值 ¥4,500。')
    expect(text(monthBrief({ revenue: '1200' }))).toBe('')
  })

  it('有办卡充值时单独说，不算进实收', () => {
    const parts = monthBrief({ revenue: '1200', cardSales: '4500' })
    expect(text(parts)).toBe('另有办卡充值 ¥4,500。')
    expect(parts.find(p => p.figure === 'sales_revenue')?.text).toBe('¥4,500')
  })

  it('本月和上月同期都没有办卡充值时不说', () => {
    expect(text(monthBrief({ revenue: '1200', cardSales: '0', lastCardSales: '0' }))).not.toContain('办卡充值')
  })

  it('本月没有、上月同期有时照样说出来，看得到少了', () => {
    expect(text(monthBrief({ revenue: '1200', cardSales: '0', lastCardSales: '500' }))).toContain('另有办卡充值 ¥0')
  })
})
