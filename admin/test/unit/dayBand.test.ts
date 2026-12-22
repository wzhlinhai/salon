import { describe, expect, it } from 'vitest'
import { dayBand, serviceProgress } from '../../app/utils/dayBand'

type Entries = Parameters<typeof dayBand>[0]
type WalkIns = Parameters<typeof dayBand>[1]

const DAY = '2026-12-22'
const at = (time: string, day = DAY) => `${day}T${time}:00+08:00`
const ms = (time: string, day = DAY) => new Date(at(time, day)).getTime()
const entry = (over: object) => ({
  id: 'a', kind: 'appointment', status: 'confirmed', staff: { id: 's1', name: '阿一' }, customer: { id: 'c', name: '甲' },
  items: [], note: null, order: null, order_id: null, starts_at: at('14:00'), ends_at: at('15:00'), ...over
}) as unknown as Entries[number]
const walk = (over: object) => ({ order_id: 'o1', staff: { id: 's1', name: '阿一' }, customer: null, conflicts: [], starts_at: at('13:00'), ends_at: at('14:00'), ...over }) as unknown as WalkIns[number]
const band = (entries: Entries, walkIns: WalkIns, now: string) => dayBand(entries, walkIns, ms(now), DAY, '未留姓名')

describe('服务进度', () => {
  it('按已过时间算，没开始是 0，超时停在 100', () => {
    expect(serviceProgress(at('14:00'), at('16:00'), ms('14:30'))).toBe(25)
    expect(serviceProgress(at('14:00'), at('16:00'), ms('13:00'))).toBe(0)
    expect(serviceProgress(at('14:00'), at('16:00'), ms('17:00'))).toBe(100)
  })
})

describe('今日色带', () => {
  it('没有预约也没有到店时整条不画', () => {
    expect(band([], [], '14:00')).toEqual({ rows: [], hours: [], now: null })
  })

  it('不足 6 小时往前补，现在线在画面里', () => {
    const view = band([entry({ starts_at: at('19:00'), ends_at: at('21:00') })], [], '18:00')
    expect(view.hours[0]!.label).toBe('15:00')
    expect(view.now).toBeCloseTo(50)
  })

  it('状态按预约和单子来分', () => {
    const state = (over: object, now = '13:00') => band([entry(over)], [], now).rows[0]!.blocks[0]!.state
    expect(state({})).toBe('waiting')
    expect(state({ status: 'pending' })).toBe('pending')
    expect(state({}, '14:10')).toBe('late')
    expect(state({}, '16:00')).toBe('missed')
    expect(state({ kind: 'block' })).toBe('hold')
    expect(state({ status: 'completed', order_id: 'o', order: { status: 'open' } })).toBe('serving')
    expect(state({ status: 'completed', order_id: 'o', order: { status: 'settled' } })).toBe('done')
  })

  it('预约到店开的单不再重复画一块', () => {
    const view = band([entry({ status: 'completed', order_id: 'o1', order: { status: 'open' } })], [walk({}), walk({ order_id: 'o2' })], '14:10')
    expect(view.rows[0]!.blocks.map(block => block.key)).toHaveLength(2)
  })

  it('时间重叠的分两道，做过零点的接着往右画', () => {
    const view = band([], [walk({}), walk({ order_id: 'o2', starts_at: at('13:30'), ends_at: at('14:30') }), walk({ order_id: 'o3', starts_at: at('23:00'), ends_at: at('01:00', '2026-12-23') })], '13:40')
    expect(view.rows[0]!.lanes).toBe(2)
    const last = view.rows[0]!.blocks.at(-1)!
    expect(last.left + last.width).toBeCloseTo(100)
    expect(last.width).toBeGreaterThan(0)
  })
})
