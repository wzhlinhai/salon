import { describe, expect, it, vi } from 'vitest'
import { dataChangedBus, newActionChanges } from '~/utils/dataChanged'

describe('dataChangedBus', () => {
  it('只叫订阅了被改数据域的页面，一次通知只叫一次，退订后不再叫', () => {
    const bus = dataChangedBus()
    const bookings = vi.fn()
    const profile = vi.fn()
    const offBookings = bus.subscribe(['appointments'], bookings)
    bus.subscribe(['customers', 'cards'], profile)
    bus.notify(['orders'])
    expect(bookings).not.toHaveBeenCalled()
    expect(profile).not.toHaveBeenCalled()
    bus.notify(['customers', 'cards', 'appointments'])
    expect(bookings).toHaveBeenCalledTimes(1)
    expect(profile).toHaveBeenCalledTimes(1)
    offBookings()
    bus.notify(['appointments'])
    expect(bookings).toHaveBeenCalledTimes(1)
  })

  it('空通知什么都不叫', () => {
    const bus = dataChangedBus()
    const reload = vi.fn()
    bus.subscribe(['orders'], reload)
    bus.notify([])
    expect(reload).not.toHaveBeenCalled()
  })
})

describe('newActionChanges', () => {
  it('只算新出现的直接执行记录，数据域去重', () => {
    const known = new Set(['old'])
    expect(newActionChanges(known, [
      { id: 'old', changes: ['payroll'] },
      { id: 'a', changes: ['rotation'] },
      { id: 'b', changes: ['rotation', 'orders'] }
    ]).sort()).toEqual(['orders', 'rotation'])
    expect(newActionChanges(known, [{ id: 'old', changes: ['payroll'] }])).toEqual([])
  })
})
