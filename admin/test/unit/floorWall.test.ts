import { describe, expect, it } from 'vitest'
import type { components } from '../../app/utils/api'
import type { ColorDay, DayBlock } from '../../app/utils/colorDay'
import { floorWall, withAbsent } from '../../app/utils/floorWall'

type StaffFloor = components['schemas']['StaffFloor']
type Turn = StaffFloor['queues'][number]['entries'][number]

const at = (clock: string) => `2026-12-26T${clock}:00+08:00`
const now = Date.parse(at('15:00'))

const minutes = (clock: string) => Number(clock.slice(0, 2)) * 60 + Number(clock.slice(3))

function block(staffId: string, state: DayBlock['state'], starts: string, ends: string, title: string): DayBlock {
  return {
    key: `${staffId}-${title}`, staffId, title, items: [], state, kind: 'cut', segments: [], startsAt: at(starts), endsAt: at(ends),
    start: minutes(starts), end: minutes(ends), lane: 0, lanes: 1, orderId: null, appointmentId: null, customerId: null, amount: null
  }
}

const turn = (id: string, status: Turn['status'], rest: string | null = null) => ({ staff_id: id, status, rest_until: rest }) as Turn

function wall(blocks: DayBlock[], entries: Turn[] = [], next: string | null = null, extra: { me?: string, idle?: string[] } = {}) {
  const ids = [...new Set([...blocks.map(row => row.staffId), ...entries.map(row => row.staff_id), ...extra.idle ?? []])]
  const floor = {
    staff: ids.map(id => ({ staff: { id, name: id }, position_id: 'p', position_name: 'p', next_appointment_at: null, open_orders: [] })),
    queues: entries.length ? [{ id: 'q', name: '牌', next_staff_id: next, entries }] : []
  } as unknown as StaffFloor
  const day: ColorDay = { columns: ids.map(id => ({ staff: { id, name: id }, blocks: blocks.filter(row => row.staffId === id) })), from: 600, to: 1320, now: 900 }
  return floorWall({ floor, day, now, me: extra.me, customerName: () => '顾客' })
}

describe('floorWall', () => {
  it('先排要处理的：顾客没到、超时，再按谁先空出来，没事的最后', () => {
    const people = wall([
      block('慢', 'serving', '14:00', '16:00', '甲'),
      block('快', 'serving', '14:00', '15:10', '乙'),
      block('超', 'serving', '13:00', '14:50', '丙'),
      block('等', 'late', '14:40', '15:30', '丁')
    ], [], null, { idle: ['闲'] })
    expect(people.map(row => [row.id, row.cover, row.hot])).toEqual([
      ['等', '顾客未到', true], ['超', '超时 10 分', true], ['快', '剩 10 分', false], ['慢', '剩 60 分', false], ['闲', '空闲', false]
    ])
  })

  it('同时做几位：照片上写最晚结束的那位，其余的和超时未到的列在后面', () => {
    const [person] = wall([
      block('阿杰', 'serving', '14:20', '15:40', '散客'),
      block('阿杰', 'serving', '14:00', '15:50', '王女士'),
      block('阿杰', 'late', '14:30', '15:30', '林小姐'),
      block('阿杰', 'waiting', '16:00', '17:00', '新客')
    ])
    expect(person).toMatchObject({ cover: '剩 50 分', line: '王女士，另 1 位', hot: false })
    expect(person!.current!.title).toBe('王女士')
    expect(person!.others.map(row => row.title)).toEqual(['散客', '林小姐'])
    expect(person!.next!.title).toBe('新客')
  })

  it('轮牌：轮到只认后端给的下一位，休息写几点回来，没到岗却有约的要处理', () => {
    const people = wall(
      [block('未到', 'waiting', '15:30', '16:30', '甲')],
      [turn('轮', 'waiting'), turn('歇', 'resting', at('15:20')), turn('未到', 'off'), turn('走', 'off')],
      '轮'
    )
    const of = (id: string) => people.find(row => row.id === id)
    expect(people[0]!.id).toBe('未到')
    expect(of('未到')).toMatchObject({ cover: '未到岗', line: '15:30 有约', hot: true })
    expect(of('走')).toMatchObject({ cover: '未到岗', hot: false, off: true })
    expect(of('轮')).toMatchObject({ cover: '轮到', line: '暂无预约', turn: false })
    expect(of('歇')).toMatchObject({ cover: '休息', line: '15:20 回来', off: true })
  })

  it('正在做的写做到几成：按开始和预计结束算，超时满格，空着的没有', () => {
    const people = wall([
      block('半', 'serving', '14:00', '16:00', '甲'),
      block('超', 'serving', '13:00', '14:50', '乙')
    ], [], null, { idle: ['闲'] })
    expect(people.map(row => [row.id, row.progress])).toEqual([['超', 1], ['半', 0.5], ['闲', undefined]])
  })

  it('轮到的人手上有事时，照片写眼前的事，另外标出轮到', () => {
    const late = wall([block('甲', 'late', '14:40', '15:30', '丁')], [turn('甲', 'waiting'), turn('乙', 'waiting')], '甲')
    expect(late.find(row => row.id === '甲')).toMatchObject({ cover: '顾客未到', line: '迟到 20 分，丁', turn: true, hot: true })
    expect(late.find(row => row.id === '乙')).toMatchObject({ turn: false })
    expect(wall([block('甲', 'serving', '14:00', '15:10', '乙客')], [turn('甲', 'waiting')], '甲')[0]).toMatchObject({ cover: '剩 10 分', line: '乙客', turn: true })
  })

  it('看自己时排第一，写排第几、轮到你', () => {
    const entries = [turn('甲', 'waiting'), turn('我', 'waiting')]
    expect(wall([], entries, '甲', { me: '我' })[0]).toMatchObject({ id: '我', cover: '第 2 位' })
    expect(wall([], entries, '我', { me: '我' })[0]).toMatchObject({ id: '我', cover: '轮到你' })
  })

  it('空着的按牌序排，写第几位', () => {
    const people = wall([block('乙', 'waiting', '18:00', '19:00', '甲客')], [turn('丙', 'serving'), turn('乙', 'waiting'), turn('甲', 'waiting')], null, { idle: ['丁'] })
    expect(people.filter(row => row.cover === '空闲').map(row => [row.id, row.line])).toEqual([['乙', '第 1 位，18:00 有约'], ['甲', '第 2 位'], ['丁', '暂无预约']])
    // 只有不在轮牌里、手上没事的才算空着，首页据此收起照片墙。
    expect(people.filter(row => row.idle).map(row => row.id)).toEqual(['丁'])
  })
})

it('还没到岗的队列成员按默认顺序补进牌面，已经在牌上的不重复', () => {
  const floor = { staff: [], queues: [{ id: 'q', name: '牌', next_staff_id: null, entries: [turn('甲', 'waiting')] }] } as StaffFloor
  const member = (id: string, order: number) => ({ staff: { id, name: id }, sort_order: order })
  const queues = [{ id: 'q', members: [member('丙', 3), member('甲', 1), member('乙', 2)] }] as unknown as components['schemas']['Queue'][]
  expect(withAbsent(floor, queues)!.queues[0]!.entries.map(row => [row.staff_id, row.status])).toEqual([['甲', 'waiting'], ['乙', 'off'], ['丙', 'off']])
})
