import { describe, expect, it } from 'vitest'
import { paymentAmountIssue } from '~/utils/cashier'

describe('付款区金额校验', () => {
  it('无需补款时允许不填付款行；填了零元行不等于没有付款行', () => {
    expect(paymentAmountIssue([], '0.00')).toBe('')
    expect(paymentAmountIssue([{ amount: '0.00' }], '0.00')).toContain('请填写第 1 笔金额')
    expect(paymentAmountIssue([], '88.00')).toContain('还差 ¥88.00')
  })

  it('总额相等也必须逐笔有效，不接受零元、空白或被四舍五入的金额', () => {
    for (const amount of ['0.00', '', '0.001', '1e-4', '-0.00']) {
      expect(paymentAmountIssue([{ amount: '88' }, { amount }], '88.00')).toContain('第 2 笔金额')
    }
  })

  it('按分比较，填少、填多都有差额，正好填满才放行', () => {
    const first = { amount: '50.01' }
    expect(paymentAmountIssue([first, { amount: '37.99' }], '88.00')).toBe('')
    expect(paymentAmountIssue([first, { amount: '37.98' }], '88.00')).toContain('还差 ¥0.01')
    expect(paymentAmountIssue([first, { amount: '38' }], '88.00')).toContain('多了 ¥0.01')
  })
})
