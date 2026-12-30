import { describe, expect, it } from 'vitest'
import { boardEnd, businessDayOf, dayInstant, dayMinutes, formMinutes } from '~/utils/bookingBoard'

const day = '2026-12-24'

describe('预约页的钟点按营业日零点数', () => {
  it('过了零点接着往后数，换回时刻落在第二天', () => {
    expect(dayMinutes(day, '2026-12-24T22:30:00+08:00')).toBe(1350)
    expect(dayMinutes(day, '2026-12-24T17:30:00Z')).toBe(1530)
    expect(dayInstant(day, 1350)).toBe('2026-12-24T22:30:00+08:00')
    expect(dayInstant(day, 1530)).toBe('2026-12-25T01:30:00+08:00')
    expect(dayInstant('2026-12-31', 1440)).toBe('2027-01-01T00:00:00+08:00')
  })

  it('比跨日时间早的钟点算后半夜；结束填 00:00 是半夜 12 点', () => {
    expect(formMinutes('01:30', '05:00')).toBe(1530)
    expect(formMinutes('05:00', '05:00')).toBe(300)
    expect(formMinutes('01:30', '00:00')).toBe(90)
    expect(formMinutes('00:00', '00:00')).toBe(0)
    expect(formMinutes('00:00', '00:00', true)).toBe(1440)
  })

  it('凌晨的时刻归前一个营业日', () => {
    expect(businessDayOf('2026-12-25T01:30:00+08:00', '05:00')).toBe(day)
    expect(businessDayOf('2026-12-25T05:00:00+08:00', '05:00')).toBe('2026-12-25')
    expect(businessDayOf('2026-12-25T01:30:00+08:00', '00:00')).toBe('2026-12-25')
  })

  it('表平时画到关门，有加班延到整点，最晚到营业日结束', () => {
    expect(boardEnd(1320, 0, '05:00')).toBe(1320)
    expect(boardEnd(1320, 1320, '05:00')).toBe(1320)
    expect(boardEnd(1320, 1350, '05:00')).toBe(1380)
    expect(boardEnd(1320, 1530, '05:00')).toBe(1560)
    expect(boardEnd(1320, 2000, '05:00')).toBe(1740)
    expect(boardEnd(1320, 1500, '00:00')).toBe(1440)
  })
})
