import { describe, expect, it } from 'vitest'
import { monthBrief, presetOf, compareRange, rangeText } from '~/utils/report'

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

describe('经营页的时间范围', () => {
  const day = (from: string, to: string) => ({ granularity: 'day' as const, from, to })

  it('本月比上月同期，过完的整月比再上一个月，其余比前面同样长的一段', () => {
    expect(compareRange(day('2026-12-01', '2026-12-26'), '2026-12-26')).toEqual({ range: day('2026-11-01', '2026-11-26'), label: '比上月同期' })
    expect(compareRange(day('2026-11-01', '2026-11-30'), '2026-12-26')).toEqual({ range: day('2026-10-01', '2026-10-31'), label: '比 10 月' })
    expect(compareRange(day('2026-12-20', '2026-12-26'), '2026-12-26').range).toEqual(day('2026-12-13', '2026-12-19'))
  })

  it('写成字', () => {
    expect(rangeText(day('2026-10-01', '2026-10-31'), '2026-12-26')).toBe('10 月')
    expect(rangeText(day('2025-10-01', '2025-10-31'), '2026-12-26')).toBe('2025 年 10 月')
    expect(rangeText(day('2026-12-05', '2026-12-05'), '2026-12-26')).toBe('12 月 5 日')
    expect(rangeText(day('2026-12-01', '2026-12-10'), '2026-12-26')).toBe('12 月 1 日至 12 月 10 日')
  })
})
