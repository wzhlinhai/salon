import { describe, expect, it } from 'vitest'
import { presetOf } from '~/utils/report'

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
