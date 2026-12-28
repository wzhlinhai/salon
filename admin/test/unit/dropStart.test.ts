import { describe, expect, it } from 'vitest'
import { dropStart } from '~/utils/bookingBoard'

const drop = (start: number, minutes: number, wanted: number) => dropStart({ start, minutes }, wanted, 540, 1320)

describe('dropStart', () => {
  it('对齐到最近的一刻钟', () => {
    expect(drop(600, 60, 668)).toBe(675)
    expect(drop(600, 60, 662)).toBe(660)
  })

  it('左右没怎么动就保持原来的钟点', () => {
    expect(drop(890, 60, 894)).toBe(890)
    expect(drop(890, 60, 883)).toBe(890)
  })

  it('不早于开门，做完不晚于打烊', () => {
    expect(drop(600, 60, 300)).toBe(540)
    expect(drop(600, 90, 1400)).toBe(1230)
  })
})
