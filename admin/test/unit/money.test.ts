import { describe, expect, it } from 'vitest'
import { tallyText } from '~/utils/money'

describe('日结差额写成结论', () => {
  it('没填写一道横，对上写「对上了」，多了少了写方向和金额', () => {
    expect(tallyText(null)).toBe('—')
    expect(tallyText(0)).toBe('对上了')
    expect(tallyText(5)).toBe('多 ¥5')
    expect(tallyText(-12.5)).toBe('少 ¥12.50')
  })
})
