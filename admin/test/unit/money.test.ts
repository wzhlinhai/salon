import { describe, expect, it } from 'vitest'
import { countText, moneyParts, priceText, tallyText, yuan, yuanCell, yuanFixed } from '~/utils/money'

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

describe('大号金额拆段', () => {
  it('拼回去和一整串写法一字不差', () => {
    for (const value of ['0', '2124', '860.4', '1234567.89', '-50', null]) {
      const whole = moneyParts(value, true)
      const fixed = moneyParts(value)
      expect(`${fixed.sign}¥${fixed.digits}${fixed.cents}`).toBe(yuanFixed(value))
      expect(`${whole.sign}¥${whole.digits}${whole.cents}`).toBe(yuan(value))
    }
  })

  it('整数不带小数时没有角分，有零头时留着', () => {
    expect(moneyParts('2124', true)).toEqual({ sign: '', digits: '2,124', cents: '' })
    expect(moneyParts('-860.4')).toEqual({ sign: '−', digits: '860', cents: '.40' })
  })
})

describe('没填和零、次数', () => {
  it('没填的标准价写未定价，填了的照常写', () => {
    for (const value of ['0', '0.00', null, undefined]) expect(priceText(value)).toBe('未定价')
    expect(priceText('68.00')).toBe('¥68')
    expect(priceText('68.00', yuanFixed)).toBe('¥68.00')
  })

  it('次数过千加逗号', () => {
    expect(countText(999)).toBe('999')
    expect(countText(1097)).toBe('1,097')
  })
})
