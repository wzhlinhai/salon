import { describe, expect, it } from 'vitest'
import { minutesLate, probablyNotComing, storeCalendarDay, storeClock, storeDateTime, storeDateTimeCell, storeInstant, storeMonth, storeTime } from '~/utils/storeClock'
import { formatDate, formatStamp, monthLabel, normalizeTime, recencyOf, timeError, timeSlots } from '~/utils/datetime'

const start = '2026-11-27T14:00:00+08:00'
const after = (minutes: number, seconds = 0) => new Date(start).getTime() + minutes * 60_000 + seconds * 1000

describe('门店时钟', () => {
  it('按门店时区算日子和钟点，不看浏览器时区', () => {
    // UTC 16:05 是门店第二天 0:05
    expect(storeClock('2026-11-27T16:05:00Z')).toEqual({ day: '2026-11-28', month: 11, date: 28, weekday: 6, time: '00:05', minutes: 5 })
    expect(storeCalendarDay('2026-03-04T16:00:00Z')).toBe('2026-03-05')
    expect(storeTime('2026-03-05T01:02:03Z')).toBe('09:02')
    expect(storeMonth('2026-11-30T16:30:00Z')).toBe('2026-12')
  })

  it('门店的日子和钟点拼成时刻，再读回来不变', () => {
    const at = storeInstant('2026-11-27', '09:30')
    expect(at).toBe('2026-11-27T09:30:00+08:00')
    expect(new Date(at).toISOString()).toBe('2026-11-27T01:30:00.000Z')
    expect(storeClock(at)).toMatchObject({ day: '2026-11-27', time: '09:30' })
  })

  it('显示用的 datetime 也按门店时钟', () => {
    expect(formatDate('2026-11-27T16:05:00Z')).toBe('2026-11-28')
    expect(formatStamp('2026-11-27T16:05:00Z', new Date('2026-11-27T17:00:00Z'))).toBe('00:05')
    expect(formatStamp('2026-11-27T06:30:00Z', new Date('2026-11-27T17:00:00Z'))).toBe('11月27日 14:30')
    expect(recencyOf('2026-11-27T15:59:00Z', new Date('2026-11-27T16:01:00Z'))).toBe('week')
    expect(monthLabel('2026-03')).toBe('2026年3月')
    expect(monthLabel('')).toBe('')
  })
})

describe('全站一种时间写法（DESIGN.md 日期和金额）', () => {
  const now = new Date('2026-12-12T06:00:00Z')

  it('钟点一律两位小时、两位分钟，不写秒', () => {
    expect(storeTime('2026-03-05T01:02:03Z')).toBe('09:02')
    expect(storeTime('2026-11-27T16:05:00Z')).toBe('00:05')
  })

  it('带日子的时刻写「12月7日 13:37」，不是今年才加年份，不写秒', () => {
    expect(storeDateTime('2026-12-07T05:37:09Z', now)).toBe('12月7日 13:37')
    expect(storeDateTime('2025-03-05T01:02:03Z', now)).toBe('2025年3月5日 09:02')
    // 门店时区跨了年：UTC 12-31 16:30 是门店 1 月 1 日
    expect(storeDateTime('2025-12-31T16:30:00Z', new Date('2026-01-02T00:00:00Z'))).toBe('1月1日 00:30')
  })

  it('表格和小票里写成「2026-03-05 09:02」', () => {
    expect(storeDateTimeCell('2026-03-05T01:02:03Z')).toBe('2026-03-05 09:02')
  })

  it('今天的时刻只写钟点，别的日子和 storeDateTime 一样', () => {
    expect(formatStamp('2026-12-12T01:02:00Z', now)).toBe('09:02')
    expect(formatStamp('2026-12-07T05:37:09Z', now)).toBe('12月7日 13:37')
    expect(formatStamp('2025-03-05T01:02:03Z', now)).toBe('2025年3月5日 09:02')
  })
})

describe('到点没来', () => {
  it('过了 5 分钟才提醒', () => {
    expect(minutesLate(start, after(-10))).toBe(0)
    expect(minutesLate(start, after(5, 59))).toBe(0)
    expect(minutesLate(start, after(6))).toBe(6)
  })

  it('过了 90 分钟多半不来了，不再提醒', () => {
    expect(minutesLate(start, after(90, 59))).toBe(90)
    expect(probablyNotComing(start, after(90, 59))).toBe(false)
    expect(minutesLate(start, after(91))).toBe(0)
    expect(probablyNotComing(start, after(91))).toBe(true)
  })
})

describe('钟点框认得的写法', () => {
  it('补齐成两位小时、两位分钟', () => {
    expect(normalizeTime('9:30')).toBe('09:30')
    expect(normalizeTime('09:30')).toBe('09:30')
    expect(normalizeTime('930')).toBe('09:30')
    expect(normalizeTime('1430')).toBe('14:30')
    expect(normalizeTime('14：30')).toBe('14:30')
    expect(normalizeTime('09:30:00')).toBe('09:30')
  })

  it('钟点框交出的认不出的字挡住保存，空着和写对了不挡', () => {
    expect(timeError('')).toBeUndefined()
    expect(timeError(undefined)).toBeUndefined()
    expect(timeError('14:30')).toBeUndefined()
    expect(timeError('25:00')).toBe('写成 14:30 这样的钟点')
    expect(timeError('下午三点')).toBe('写成 14:30 这样的钟点')
    expect(timeError('930')).toBe('写成 14:30 这样的钟点')
  })

  it('不是钟点的写成空', () => {
    expect(normalizeTime('')).toBe('')
    expect(normalizeTime('24:00')).toBe('')
    expect(normalizeTime('9:60')).toBe('')
    expect(normalizeTime('abc')).toBe('')
    expect(normalizeTime('9:3')).toBe('')
  })

  it('下拉里每 15 分钟一档', () => {
    const slots = timeSlots(15)
    expect(slots[0]).toBe('00:00')
    expect(slots[1]).toBe('00:15')
    expect(slots.at(-1)).toBe('23:45')
    expect(slots).toHaveLength(96)
  })
})
