import { describe, expect, it } from 'vitest'
import type { components } from '../../app/utils/api'
import { rotationEventText, rotationRounds, roundTally } from '../../app/utils/rotationLog'

type RotationEvent = components['schemas']['RotationEvent']
type Turn = components['schemas']['Turn']
type Order = components['schemas']['Order']

let seq = 0
const event = (staff: string, kind: RotationEvent['kind'], extra: Partial<RotationEvent> = {}) => ({
  id: `e${++seq}`, staff: { id: staff, name: staff }, kind, created_at: `2026-12-26T10:${String(seq).padStart(2, '0')}:00+08:00`, order_id: null, designated: null, ...extra
}) as RotationEvent
const serving = (staff: string, orderId: string | null = null) => ({ staff: { id: staff, name: staff }, status: 'serving', serving_order_id: orderId }) as Turn
const open = (id: string, staff: string) => ({ id, status: 'open', opened_at: '2026-12-26T10:59:00+08:00', items: [{ removed_at: null, positions: [{ staff_id: staff }] }] }) as unknown as Order

describe('rotationRounds', () => {
  it('撤销整段服务，穿插的点客一起抵掉，上一段已结清的不动', () => {
    const rounds = rotationRounds([
      event('甲', 'assign'), event('甲', 'advance_whole', { order_id: 'o1' }),
      event('甲', 'assign'), event('甲', 'assign_parallel'), event('甲', 'release')
    ], [], [])
    expect(rounds.map(r => r.orderId)).toEqual(['o1'])
    expect(roundTally(rounds, '甲')).toBe('今日接客 1 位，轮牌 1')
    expect(roundTally(rounds, '乙')).toBe('今日未接客')
  })

  it('单上换了人，那次接客不算；点客分开数', () => {
    const rounds = rotationRounds([
      event('甲', 'assign', { order_id: 'o1' }), event('甲', 'assign_parallel', { order_id: 'o2' }), event('甲', 'release_on_checkout', { order_id: 'o1' })
    ], [serving('甲')], [])
    expect(rounds.map(r => r.orderId)).toEqual(['o2'])
    expect(roundTally(rounds, '甲')).toBe('今日接客 1 位，点客 1')
  })

  it('还在做的配他名下的挂单，已经认过的不再配给别人', () => {
    const events = [event('甲', 'assign', { order_id: 'o1' }), event('乙', 'assign')]
    expect(rotationRounds(events, [serving('甲'), serving('乙')], [open('o1', '乙'), open('o2', '乙')]).map(r => [r.staff.id, r.orderId])).toEqual([['乙', 'o2'], ['甲', 'o1']])
  })
})

it('变动写清原因和方向', () => {
  expect(rotationEventText(event('甲', 'skip', { reason: '其他', note: '接电话' }))).toBe('被跳过（其他：接电话）')
  expect(rotationEventText(event('甲', 'drag', { reason: '员工协商', from_position: 3, to_position: 1 }))).toBe('顺序提前（员工协商）')
})
