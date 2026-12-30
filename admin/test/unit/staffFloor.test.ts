import { describe, expect, it } from 'vitest'
import type { components } from '~/utils/api'
import { orderServing, servingRows, servingText, staffCandidates, staffStatus } from '~/utils/staffFloor'

type StaffFloor = components['schemas']['StaffFloor']
type FloorStaff = components['schemas']['FloorStaff']

const DESIGNER = 'pos-designer'
const ASSISTANT = 'pos-assistant'

function person(id: string, position: string | null, extra: Partial<FloorStaff> = {}): FloorStaff {
  return { staff: { id, name: id }, position_id: position, position_name: position, next_appointment_at: null, open_orders: [], ...extra }
}

function floor(overrides: Partial<StaffFloor> = {}): StaffFloor {
  return {
    staff: [
      person('甲', DESIGNER),
      person('乙', DESIGNER, { open_orders: [{ order_id: 'o1', customer_id: 'c1', starts_at: '2026-12-12T06:30:00Z', ends_at: '2026-12-12T07:15:00Z' }] }),
      person('丙', DESIGNER, { next_appointment_at: '2026-12-12T07:00:00Z' }),
      person('丁', ASSISTANT),
      person('店长', null)
    ],
    queues: [{
      id: 'q1',
      name: '剪发牌',
      next_staff_id: '甲',
      entries: [
        { staff_id: '丙', status: 'waiting', rest_until: null },
        { staff_id: '甲', status: 'waiting', rest_until: null },
        { staff_id: '乙', status: 'serving', rest_until: null },
        { staff_id: '丁', status: 'resting', rest_until: '2026-12-12T07:30:00Z' }
      ]
    }],
    ...overrides
  }
}

describe('staffStatus', () => {
  it('轮到只认后端给的下一位', () => {
    expect(staffStatus(floor(), '甲')).toEqual({ text: '轮到', strong: true })
    expect(staffStatus(floor(), '丙')).toEqual({ text: '15:00 有预约', strong: false })
  })

  it('有挂单写服务中、做谁、至几点（门店钟点）', () => {
    expect(staffStatus(floor(), '乙', { customerName: () => '黄梓涵' })).toEqual({ text: '服务中·黄梓涵·至 15:15', strong: true })
    expect(staffStatus(floor(), '乙')).toEqual({ text: '服务中·至 15:15', strong: true })
  })

  it('轮到的人手上有单时写「轮到·在忙」，不替前台换人', () => {
    const f = floor()
    f.queues[0]!.next_staff_id = '乙'
    expect(staffStatus(f, '乙')).toEqual({ text: '轮到·在忙', strong: true })
  })

  it('休息写到几点，没在牌上也没事的人不写', () => {
    expect(staffStatus(floor(), '丁')).toEqual({ text: '休息到 15:30', strong: false })
    expect(staffStatus(floor(), '店长')).toBeNull()
    expect(staffStatus(null, '甲')).toBeNull()
  })

  it('给了轮牌视图的下一位就用它，不用在岗状态里旧的那份', () => {
    expect(staffStatus(floor(), '甲', { next: '丙' })).toEqual({ text: '等待中', strong: false })
    expect(staffStatus(floor(), '丙', { next: '丙' })).toEqual({ text: '轮到', strong: true })
    expect(staffStatus(floor(), '甲', { next: null })).toEqual({ text: '等待中', strong: false })
  })

  it('只看指定的轮牌', () => {
    expect(staffStatus(floor(), '甲', { queueID: 'other' })).toBeNull()
  })
})

describe('staffCandidates', () => {
  const options = ['店长', '丁', '乙', '甲', '丙', '离职的'].map(id => ({ id, name: id }))

  it('能做这个岗位的人按轮牌顺序在前，其他人在后', () => {
    const got = staffCandidates(floor(), DESIGNER, options)
    expect(got.fit.map(c => c.id)).toEqual(['丙', '甲', '乙'])
    expect(got.others.map(c => c.id)).toEqual(['丁', '店长', '离职的'])
  })

  it('在岗状态还没读到时全部按原顺序放在其他人里', () => {
    expect(staffCandidates(null, DESIGNER, options)).toEqual({ fit: [], others: options })
  })
})

describe('servingText', () => {
  const ends = '2026-12-12T07:50:00Z' // 店里 15:50
  it('不走钟时只写谁做到几点', () => {
    expect(servingText('阿杰', ends)).toBe('阿杰 预计 15:50 完成')
  })
  it('走钟时写还要多久，过了点超时写在最前，正好到点不写', () => {
    expect(servingText('阿杰', ends, Date.parse('2026-12-12T07:00:00Z'))).toBe('阿杰 预计 15:50 完成，剩余 50 分钟')
    expect(servingText('阿杰', ends, Date.parse('2026-12-12T08:00:30Z'))).toBe('超时 10 分钟，阿杰')
    expect(servingText('', ends, Date.parse('2026-12-12T07:50:20Z'))).toBe('预计 15:50 完成')
  })
})

describe('servingRows', () => {
  const now = Date.parse('2026-12-12T08:00:00Z')
  it('同一时间做完的并成一行，时间不同的各一行，超时的在最前，没有时间的只列姓名', () => {
    expect(servingRows([{ name: '甲', endsAt: '2026-12-12T08:30:00Z' }, { name: '乙', endsAt: '2026-12-12T08:30:00Z' }], now)).toEqual(['甲、乙 预计 16:30 完成'])
    expect(servingRows([{ name: '甲', endsAt: '2026-12-12T08:30:00Z' }, { name: '丙' }, { name: '乙', endsAt: '2026-12-12T07:54:00Z' }, { name: '丁', endsAt: '2026-12-12T07:54:00Z' }], now))
      .toEqual(['超时 6 分钟，乙、丁', '甲 预计 16:30 完成', '丙'])
    expect(servingRows([{ name: '甲' }, { name: '乙' }], now)).toEqual(['甲、乙'])
    expect(servingRows([], now)).toEqual([])
  })
})

describe('orderServing', () => {
  it('只取这张单，一人几段取最晚的', () => {
    const data = floor({
      staff: [
        person('乙', DESIGNER, { open_orders: [
          { order_id: 'o1', customer_id: 'c1', starts_at: '2026-12-12T07:15:00Z', ends_at: '2026-12-12T07:45:00Z' },
          { order_id: 'o1', customer_id: 'c1', starts_at: '2026-12-12T06:30:00Z', ends_at: '2026-12-12T07:15:00Z' },
          { order_id: 'o2', customer_id: 'c2', starts_at: '2026-12-12T08:00:00Z', ends_at: '2026-12-12T09:00:00Z' }
        ] }),
        person('丁', ASSISTANT, { open_orders: [{ order_id: 'o1', customer_id: 'c1', starts_at: '2026-12-12T06:30:00Z', ends_at: '2026-12-12T07:00:00Z' }] }),
        person('甲', DESIGNER)
      ]
    })
    expect([...orderServing(data, 'o1')]).toEqual([['乙', '2026-12-12T07:45:00Z'], ['丁', '2026-12-12T07:00:00Z']])
    expect(orderServing(null, 'o1').size).toBe(0)
  })
})
