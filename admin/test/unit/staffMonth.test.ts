import { describe, expect, it } from 'vitest'
import { attendanceOdds, monthRange, staffJobs, staffMonthRows, type StaffMonthSources } from '~/utils/staffMonth'

const ref = (id: string) => ({ id, name: id })
const attendance = (id: string, extra = {}) => ({ staff: ref(id), active: true, attendance_days: 0, late_count: 0, late_minutes: 0, early_count: 0, early_minutes: 0, missing_count: 0, approved_count: 0, ...extra })
const sources = (value: object) => value as StaffMonthSources

describe('员工页每人一行', () => {
  it('把档案、业绩、考勤、工资并到同一个人', () => {
    const rows = staffMonthRows(sources({
      staff: [{ ...ref('a'), active: true, position: ref('大工'), roles: [ref('发型师'), ref('店长')] }],
      report: { rows: [{ staff: ref('a'), item_performance: '100.00' }, { staff: null, item_performance: '9.00' }] },
      attendance: [attendance('a', { attendance_days: 20 })],
      payroll: { lines: [{ staff: ref('a'), active: true, total: '3000.00' }] }
    }))
    expect(rows).toHaveLength(1)
    expect(rows[0]).toMatchObject({ id: 'a', performance: '100.00', pay: '3000.00', jobs: ['岗位 大工', '角色 发型师、店长'] })
  })

  it('看不到档案时名单从工资和考勤里来', () => {
    const rows = staffMonthRows(sources({ payroll: { lines: [{ staff: ref('a'), active: true, total: '0.00' }] }, attendance: [attendance('b')] }))
    expect(rows.map(r => r.id)).toEqual(['a', 'b'])
  })

  it('停用的员工这个月有工资才列', () => {
    const staff = [{ ...ref('a'), active: false, roles: [] }, { ...ref('b'), active: false, roles: [] }]
    const lines = [{ staff: ref('a'), active: false, total: '500.00' }, { staff: ref('b'), active: false, total: '0.00' }]
    expect(staffMonthRows(sources({ staff, payroll: { lines } })).map(r => r.id)).toEqual(['a'])
  })

  it('身兼几职全列出来，同名的只写一次', () => {
    const staff = { ...ref('a'), level: ref('首席'), position: ref('助理'), roles: [ref('助理'), ref('收银')] }
    expect(staffJobs(staff as unknown as Parameters<typeof staffJobs>[0])).toEqual(['岗位 助理', '级别 首席', '角色 收银'])
    // 只有一样时不带前缀。
    expect(staffJobs({ ...staff, level: null, roles: [] } as unknown as Parameters<typeof staffJobs>[0])).toEqual(['助理'])
  })

  it('业绩高的在前', () => {
    const report = { rows: [{ staff: ref('a'), item_performance: '1.00' }, { staff: ref('b'), item_performance: '20.00' }] }
    expect(staffMonthRows(sources({ report })).map(r => r.id)).toEqual(['b', 'a'])
  })

  it('只写有的异常', () => {
    expect(attendanceOdds(attendance('a', { missing_count: 1, late_count: 2 }))).toBe('缺卡 1 次，迟到 2 次')
    expect(attendanceOdds(attendance('a'))).toBe('')
  })

  it('当月只到今天，过去的月份到月底', () => {
    expect(monthRange('2026-12', '2026-12-26')).toEqual({ from: '2026-12-01', to: '2026-12-26' })
    expect(monthRange('2026-02', '2026-12-26').to).toBe('2026-02-28')
  })
})
