import { describe, expect, it } from 'vitest'
import { staffItemPace, staffItemTimes } from '../../app/utils/staffHistory'

describe('staffItemTimes', () => {
  it('主做和协助分开写，没有的不写', () => {
    expect(staffItemTimes({ lead_count: 12, assist_count: 3 })).toBe('主做 12 次，协助 3 次')
    expect(staffItemTimes({ lead_count: 12, assist_count: 0 })).toBe('主做 12 次')
    expect(staffItemTimes({ lead_count: 0, assist_count: 3 })).toBe('协助 3 次')
    expect(staffItemTimes({ lead_count: 1097, assist_count: 0 })).toBe('主做 1,097 次')
  })
})

describe('staffItemPace', () => {
  it('写全店用时和自己前后的变化', () => {
    expect(staffItemPace({ minutes: 38, previous_minutes: 44, store_minutes: 42 })).toBe('全店 42 分钟，比之前快 6 分钟')
    expect(staffItemPace({ minutes: 38, previous_minutes: 36, store_minutes: null })).toBe('比之前慢 2 分钟')
    expect(staffItemPace({ minutes: 38, previous_minutes: 38, store_minutes: null })).toBe('和之前差不多')
  })
  it('没有可比的就不写', () => {
    expect(staffItemPace({ minutes: 38, previous_minutes: null, store_minutes: null })).toBe('')
    expect(staffItemPace({ minutes: null, previous_minutes: 40, store_minutes: 42 })).toBe('')
  })
})
