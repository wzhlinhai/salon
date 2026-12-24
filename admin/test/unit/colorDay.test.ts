import { describe, expect, it } from 'vitest'
import type { components } from '../../app/utils/api'
import { blockPath, colorDay, kindOf, segmentsOf, serviceProgress, staffItems, type ColorDayInput, moneyByKind } from '../../app/utils/colorDay'

type Appointment = components['schemas']['Appointment']
type Walkin = components['schemas']['WalkinOccupancyView']
type Order = components['schemas']['Order']

const DAY = '2026-12-22'
const at = (time: string) => `${DAY}T${time}:00+08:00`
const lin = { id: 's1', name: '林一' }
const zhou = { id: 's2', name: '周南' }

function appointment(patch: Partial<Appointment> = {}): Appointment {
  return {
    id: 'a1', kind: 'appointment', status: 'confirmed', staff: lin, starts_at: at('14:00'), ends_at: at('15:00'),
    items: [{ item_id: 'i1', name: '剪发', duration_minutes: 45, position: 1 }], customer: { id: 'c1', name: '苏晴', phone: null, phone_masked: false },
    note: null, order: null, order_id: null, events: [], created_at: at('09:00'), created_by: { id: 's1', kind: 'staff', name: '林一' }, ...patch
  } as Appointment
}

function order(patch: Partial<Order> = {}): Order {
  return {
    id: 'o1', status: 'paid', customer_id: 'c2', opened_at: at('11:00'), net: '88.00', receivable: '100.00', backfill: false,
    items: [{ item_id: 'i1', item_name: '剪发', removed_at: null, positions: [{ staff_id: 's1' }] }], ...patch
  } as Order
}

function build(patch: Partial<ColorDayInput> = {}) {
  return colorDay({
    day: DAY, now: Date.parse(at('14:30')), entries: [], walkIns: [], open: [], settled: [], durations: { i1: 45, i2: 120 }, kinds: { i1: 'cut', i2: 'dye', i3: 'care' },
    staff: [lin, zhou], hours: { open: 600, close: 1320 }, customerName: () => '江宁', unnamed: '未留姓名的顾客', ...patch
  })
}

describe('kindOf', () => {
  it('按项目 id 查，查不到的先算剪吹', () => {
    expect([kindOf({ i1: 'care' }, 'i1'), kindOf({ i1: 'care' }, 'i9'), kindOf({}, undefined)]).toEqual(['care', 'cut', 'cut'])
  })
})

describe('segmentsOf', () => {
  it('按时长分段，外形跟最长的那段走，没有项目时整块算剪吹', () => {
    const { kind, segments } = segmentsOf([{ kind: 'cut', minutes: 30 }, { kind: 'dye', minutes: 90 }])
    expect(kind).toBe('dye')
    expect(segments).toEqual([{ kind: 'cut', share: 0.25 }, { kind: 'dye', share: 0.75 }])
    expect(segmentsOf([]).segments).toEqual([{ kind: 'cut', share: 1 }])
  })
})

describe('colorDay', () => {
  it('没事的人也有一列，有事的排在前面', () => {
    expect(build({ entries: [appointment({ staff: zhou })] }).columns.map(column => column.staff.name)).toEqual(['周南', '林一'])
  })

  it('时间按营业时间起止，早到晚走的往外撑到整点', () => {
    expect(build()).toMatchObject({ from: 600, to: 1320, now: 870 })
    const day = build({ entries: [appointment({ starts_at: at('09:20'), ends_at: at('10:00') }), appointment({ id: 'a2', starts_at: at('22:00'), ends_at: at('22:40') })] })
    expect([day.from, day.to]).toEqual([540, 1380])
  })

  it('过了零点还算在前一个营业日的最下面', () => {
    const day = build({ now: Date.parse('2026-12-23T00:30:00+08:00') })
    expect(day.now).toBe(1470)
    expect(day.to).toBe(1500)
  })

  it('预约的几种状态', () => {
    const state = (patch: Partial<Appointment>) => build({ entries: [appointment(patch)] }).columns[0]!.blocks[0]!.state
    expect(state({ starts_at: at('16:00'), ends_at: at('17:00') })).toBe('waiting')
    expect(state({ starts_at: at('16:00'), ends_at: at('17:00'), status: 'pending' })).toBe('pending')
    expect(state({})).toBe('late')
    expect(state({ starts_at: at('12:00'), ends_at: at('13:00') })).toBe('missed')
    expect(state({ order_id: 'o9' })).toBe('serving')
    expect(state({ order_id: 'o9', status: 'completed', order: { id: 'o9', status: 'open' } })).toBe('serving')
    expect(state({ order_id: 'o9', status: 'completed', order: { id: 'o9', status: 'paid' } })).toBe('done')
    expect(state({ kind: 'block', customer: null, note: '接孩子' })).toBe('hold')
  })

  it('过了预计时间还没结的一直画到现在，已约的不拉长', () => {
    const block = build({ entries: [appointment({ order_id: 'o9', starts_at: at('13:00'), ends_at: at('14:00') })] }).columns[0]!.blocks[0]!
    expect([block.start, block.end]).toEqual([780, 870])
    const booked = build({ entries: [appointment({ starts_at: at('13:30'), ends_at: at('14:00') })] }).columns[0]!.blocks[0]!
    expect(booked.end).toBe(840)
  })

  it('预约开出来的单不再叠一块散客，项目以单上的为准', () => {
    const open = order({ id: 'o9', status: 'open', items: [{ item_id: 'i2', item_name: '全头染发', removed_at: null, positions: [{ staff_id: 's1' }] }] as Order['items'] })
    const walk = { order_id: 'o9', staff: lin, starts_at: at('14:00'), ends_at: at('15:00'), customer: null, conflicts: [] } as Walkin
    const blocks = build({ entries: [appointment({ order_id: 'o9' })], walkIns: [walk], open: [open] }).columns.flatMap(column => column.blocks)
    expect(blocks).toHaveLength(1)
    expect(blocks[0]).toMatchObject({ kind: 'dye', items: ['全头染发'], amount: '100.00' })
  })

  it('颜色看项目归在哪类，不看名字', () => {
    const entry = appointment({ items: [{ item_id: 'i3', name: '业内顶级修护', duration_minutes: 60, position: 1 }] as Appointment['items'] })
    expect(build({ entries: [entry] }).columns[0]!.blocks[0]!.kind).toBe('care')
  })

  it('散客两个人做：各人一块，只算自己做的项目', () => {
    const items = [
      { item_id: 'i1', item_name: '剪发', removed_at: null, positions: [{ staff_id: 's1' }] },
      { item_id: 'i2', item_name: '全头染发', removed_at: null, positions: [{ staff_id: 's2' }] },
      { item_id: 'i3', item_name: '发膜', removed_at: at('14:10'), positions: [{ staff_id: 's1' }] }
    ] as Order['items']
    const walk = (staff: typeof lin) => ({ order_id: 'o9', staff, starts_at: at('14:00'), ends_at: at('15:00'), customer: null, conflicts: [] }) as Walkin
    const day = build({ walkIns: [walk(lin), walk(zhou)], open: [order({ id: 'o9', status: 'open', items })] })
    expect(day.columns.map(column => column.blocks.map(block => [block.title, block.items, block.kind]))).toEqual([[['散客', ['剪发'], 'cut']], [['散客', ['全头染发'], 'dye']]])
  })

  it('已结的散客从开单起按项目时长画，不超过现在；撤了的、补录的不画', () => {
    const day = build({ settled: [order(), order({ id: 'o2', opened_at: at('14:10') }), order({ id: 'o3', status: 'voided' }), order({ id: 'o4', backfill: true })] })
    expect(day.columns[0]!.blocks.map(block => [block.start, block.end, block.title, block.amount])).toEqual([[660, 705, '江宁', '88.00'], [850, 870, '江宁', '88.00']])
  })

  it('时间重叠的并排', () => {
    const blocks = build({ entries: [appointment(), appointment({ id: 'a2', starts_at: at('14:30'), ends_at: at('15:30') })] }).columns[0]!.blocks
    expect(blocks.map(block => [block.lane, block.lanes])).toEqual([[0, 2], [1, 2]])
  })
})

describe('serviceProgress', () => {
  it('按已过时间算，超时是 100', () => {
    expect(serviceProgress(at('14:00'), at('15:00'), Date.parse(at('14:15')))).toBe(25)
    expect(serviceProgress(at('14:00'), at('15:00'), Date.parse(at('16:00')))).toBe(100)
    expect(serviceProgress(at('14:00'), at('15:00'), Date.parse(at('13:00')))).toBe(0)
  })
})

describe('blockPath', () => {
  it('四种外形都画在宽高以内，很矮的也不出错', () => {
    for (const kind of ['cut', 'dye', 'perm', 'care'] as const) {
      for (const h of [12, 40, 400]) {
        for (const corner of [0, 14]) {
          const path = blockPath(kind, 160, h, corner)
          expect(path).toMatch(/^M.*Z$/)
          expect(path).not.toMatch(/NaN|Infinity|-\d/)
        }
      }
    }
  })
})

describe('staffItems', () => {
  it('只取这个人做的、没移除的；单上没写他时取整张单', () => {
    const row = (id: string, staff: string, removed: string | null = null) => ({ item_id: id, item_name: id, removed_at: removed, positions: [{ staff_id: staff }] })
    const shared = order({ items: [row('i1', 's1'), row('i2', 's2'), row('i3', 's1', at('11:05'))] as Order['items'] })
    expect(staffItems(shared, 's1').map(item => item.item_id)).toEqual(['i1'])
    expect(staffItems(shared, 's9').map(item => item.item_id)).toEqual(['i1', 'i2'])
  })
})

describe('moneyByKind', () => {
  it('同类项目合成一段，卖品单列，冲减成负数的不画', () => {
    expect(moneyByKind([
      { item_id: 'i1', item_kind: 'service', paid: '88.00' },
      { item_id: 'i9', item_kind: 'service', paid: '128.00' },
      { item_id: 'i2', item_kind: 'service', paid: '-468.00' },
      { item_id: 'g1', item_kind: 'goods', paid: '99.00' }
    ], { i1: 'cut', i2: 'dye' })).toEqual([{ kind: 'cut', value: 216 }, { kind: 'goods', value: 99 }])
  })
})
