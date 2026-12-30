import type { components } from '~/utils/api'
import { addDays } from '~/utils/datetime'
import { addMonths } from '~/utils/report'

type Schema = components['schemas']

// 员工页一行：一个人这个月的班次、业绩、出勤、工资放在一起。没有权限读的那几项就是空的。
export interface StaffMonthRow {
  id: string
  name: string
  active: boolean
  // 级别、主要岗位和各个角色：一个人可以身兼几职，全列出来。
  jobs: string[]
  shift?: string
  performance?: string
  attendance?: Schema['AttendanceSummary']
  pay?: string
}

export interface StaffMonthSources {
  staff?: Schema['Staff'][]
  report?: Schema['StaffReport']
  attendance?: Schema['AttendanceSummary'][]
  payroll?: Schema['Payroll']
  shifts?: Schema['StaffShiftEntry'][]
}

// 一个人的全部职位，写明哪个是岗位、级别、角色：「岗位 大工，级别 总监，角色 发型师、店长」。级别和岗位同名的不重复写。角色和岗位同名的（都叫「助理」）不重复写。
export function staffJobs(s: Schema['Staff']): string[] {
  const roles = s.roles.map(role => role.name).filter(name => name !== s.position?.name)
  const parts = [
    ['岗位', s.position?.name ?? ''],
    ['级别', s.level && s.level.name !== s.position?.name ? s.level.name : ''],
    ['角色', roles.join('、')]
  ].filter(([, name]) => name)
  // 只有一样时不写它是岗位还是角色，两样以上才需要分清。
  return parts.length === 1 ? [parts[0]![1]!] : parts.map(part => part.join(' '))
}

// 考勤里还没核准的异常，写成「缺卡 2 次，迟到 1 次」。
export function attendanceOdds(a: Schema['AttendanceSummary'] | undefined): string {
  if (!a) return ''
  return [
    a.missing_count ? `缺卡 ${a.missing_count} 次` : '',
    a.late_count ? `迟到 ${a.late_count} 次` : '',
    a.early_count ? `早退 ${a.early_count} 次` : ''
  ].filter(Boolean).join('，')
}

// 名单以员工档案为准；看不到档案的人（只管考勤或工资）由读得到的几份名单合并出来。
// 停用的员工这个月没有业绩、出勤和工资就不列；业绩高的在前。
export function staffMonthRows(from: StaffMonthSources): StaffMonthRow[] {
  const rows = new Map<string, StaffMonthRow>()
  const row = (ref: Schema['Ref'], active = true) => {
    if (!rows.has(ref.id)) rows.set(ref.id, { id: ref.id, name: ref.name, active, jobs: [] })
    return rows.get(ref.id)!
  }
  for (const s of from.staff ?? []) row(s, s.active).jobs = staffJobs(s)
  for (const line of from.payroll?.lines ?? []) row(line.staff, line.active).pay = line.total
  for (const entry of from.attendance ?? []) row(entry.staff, entry.active).attendance = entry
  for (const line of from.report?.rows ?? []) if (line.staff) row(line.staff).performance = line.item_performance
  for (const entry of from.shifts ?? []) if (entry.active) row(entry.staff).shift = entry.current?.shift?.name ?? ''
  return [...rows.values()]
    .filter(r => r.active || Number(r.pay ?? 0) !== 0 || Number(r.performance ?? 0) !== 0 || !!r.attendance?.attendance_days)
    .sort((a, b) => Number(b.performance ?? 0) - Number(a.performance ?? 0))
}

// 某月的营业日范围，当月只到今天。
export function monthRange(month: string, today: string) {
  const end = addDays(`${addMonths(month, 1)}-01`, -1)
  return { from: `${month}-01`, to: end > today ? today : end }
}
