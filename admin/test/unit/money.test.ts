import { describe, expect, it } from 'vitest'
import { tallyText, yuan, yuanCell, yuanFixed } from '~/utils/money'

describe('日结差额写成结论', () => {
  it('没填写一道横，对上写「对上了」，多了少了写方向和金额', () => {
    expect(tallyText(null)).toBe('—')
    expect(tallyText(0)).toBe('一致')
    expect(tallyText(5)).toBe('长款 ¥5')
    expect(tallyText(-12.5)).toBe('短款 ¥12.50')
  })
})

describe('表格里的金额', () => {
  it('一律两位小数，负号写在 ¥ 前面', () => {
    expect(yuanFixed('3000')).toBe('¥3,000.00')
    expect(yuanFixed('1234.5')).toBe('¥1,234.50')
    expect(yuanFixed('-50')).toBe('−¥50.00')
    expect(yuanFixed('0')).toBe('¥0.00')
  })

  it('整数不带小数的写法，负号也在 ¥ 前面', () => {
    expect(yuan('-1864.00')).toBe('−¥1,864')
    expect(yuan('-12.5')).toBe('−¥12.50')
    expect(yuan('18640')).toBe('¥18,640')
  })

  it('明细里的零写成一道长横', () => {
    expect(yuanCell('0.00')).toBe('—')
    expect(yuanCell('-100')).toBe('−¥100.00')
    expect(yuanCell('66')).toBe('¥66.00')
  })
})
