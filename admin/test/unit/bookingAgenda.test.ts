import { describe, expect, it } from 'vitest'
import { agendaRows } from '../../app/utils/bookingAgenda'

const at = (key: string, start: number, end: number) => ({ key, start, end })
const shape = (rows: ReturnType<typeof agendaRows>) => rows.map(r => `${r.kind} ${r.start}-${r.end}`)

describe('预约清单', () => {
  it('按开始时间排，看全店时不插空档', () => {
    expect(shape(agendaRows([at('b', 700, 760), at('a', 600, 660)], null))).toEqual(['entry 600-660', 'entry 700-760'])
  })

  it('只看一位时插上半小时以上的空档，头尾也算', () => {
    expect(shape(agendaRows([at('a', 600, 660), at('b', 680, 740)], { from: 540, to: 900 })))
      .toEqual(['gap 540-600', 'entry 600-660', 'entry 680-740', 'gap 740-900'])
  })

  it('重叠的单不重复算空档，早于起点的单不产生空档', () => {
    expect(shape(agendaRows([at('a', 500, 700), at('b', 600, 640)], { from: 650, to: 720 }))).toEqual(['entry 500-700', 'entry 600-640'])
  })

  it('一整天没有约就是一整段空档；过了营业时间没有空档', () => {
    expect(shape(agendaRows([], { from: 540, to: 1200 }))).toEqual(['gap 540-1200'])
    expect(agendaRows([], { from: 1200, to: 1200 })).toEqual([])
  })
})
