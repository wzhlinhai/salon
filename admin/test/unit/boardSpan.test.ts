import { describe, expect, it } from 'vitest'
import { boardSpan } from '~/utils/bookingBoard'

const open = 9 * 60
const close = 22 * 60
const span = (start: number, end: number) => boardSpan({ start, end }, open, close)

describe('boardSpan', () => {
  it('营业时间里的照原样画', () => {
    expect(span(600, 690)).toEqual({ start: 600, end: 690 })
    expect(span(1290, 1305)).toEqual({ start: 1290, end: 1305 })
  })

  it('超出营业时间的部分夹掉', () => {
    expect(span(500, 600)).toEqual({ start: 540, end: 600 })
    expect(span(1260, 1400)).toEqual({ start: 1260, end: 1320 })
  })

  it('打烊后开的、跨过零点的贴着右边沿，留出半小时宽', () => {
    expect(span(1370, 1460)).toEqual({ start: 1290, end: 1320 })
    expect(span(1315, 1375)).toEqual({ start: 1290, end: 1320 })
  })

  it('开门前就做完的贴着左边沿，留出半小时宽', () => {
    expect(span(480, 525)).toEqual({ start: 540, end: 570 })
    expect(span(500, 550)).toEqual({ start: 540, end: 570 })
  })
})
