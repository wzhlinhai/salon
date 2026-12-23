import { describe, expect, it } from 'vitest'
import { spreadLabels } from '../../app/utils/chartLabels'

describe('spreadLabels', () => {
  it('离得够远就对着各自的线尾', () => {
    expect(spreadLabels([20, 80], 16, 10, 200)).toEqual([20, 80])
  })
  it('挤在一起时错开，上下顺序不变', () => {
    expect(spreadLabels([55, 50], 16, 10, 200)).toEqual([66, 50])
  })
  it('两条都落在底线时往上让，不出图', () => {
    expect(spreadLabels([200, 200], 16, 10, 200)).toEqual([184, 200])
  })
  it('贴着顶时往下让', () => {
    expect(spreadLabels([5, 8, 12], 16, 10, 200)).toEqual([10, 26, 42])
  })
})
