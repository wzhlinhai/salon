import { describe, expect, it, vi } from 'vitest'
import { ref } from 'vue'
import {
  createStaffRosterState,
  EMPTY_STAFF_LABEL,
  formatStaffName,
  INACTIVE_STAFF_SUFFIX,
  staffOptionLabel,
  staffRosterSession,
  staffSelectItems,
  UNKNOWN_STAFF_LABEL,
  type StaffOption,
  type StaffOptionListResult
} from '../../app/utils/staffRoster'

const activeAlice: StaffOption = { id: 's1', name: '小美', active: true }
const inactiveBob: StaffOption = { id: 's2', name: '老王', active: false }
const roster: StaffOption[] = [activeAlice, inactiveBob]

function deferred<T>() {
  let resolve!: (value: T) => void
  const promise = new Promise<T>((r) => {
    resolve = r
  })
  return { promise, resolve }
}

describe('staffRoster helpers', () => {
  it('空 id 返回「未填」，找不到返回「未知员工」，找到返回姓名（可选标注离职）', () => {
    expect(formatStaffName(roster, null)).toBe(EMPTY_STAFF_LABEL)
    expect(formatStaffName(roster, undefined)).toBe(EMPTY_STAFF_LABEL)
    expect(formatStaffName(roster, '')).toBe(EMPTY_STAFF_LABEL)
    expect(formatStaffName(roster, 'missing')).toBe(UNKNOWN_STAFF_LABEL)
    expect(formatStaffName(roster, 's1')).toBe('小美')
    expect(formatStaffName(roster, 's2')).toBe('老王')
    expect(formatStaffName(roster, 's2', { showInactive: true })).toBe(`老王${INACTIVE_STAFF_SUFFIX}`)
  })

  it('在职标注与下拉选项支持含/不含离职员工', () => {
    expect(staffOptionLabel(activeAlice)).toBe('小美')
    expect(staffOptionLabel(inactiveBob)).toBe('老王（离职）')

    expect(staffSelectItems(roster)).toEqual([
      { label: '小美', value: 's1' },
      { label: '老王（离职）', value: 's2' }
    ])
    expect(staffSelectItems(roster, { includeInactive: true })).toEqual([
      { label: '小美', value: 's1' },
      { label: '老王（离职）', value: 's2' }
    ])
    expect(staffSelectItems(roster, { includeInactive: false })).toEqual([
      { label: '小美', value: 's1' }
    ])
  })
})

describe('staffRosterSession', () => {
  it('并发 load 共享一次请求，loaded 后默认复用，force 才重新读取', async () => {
    const gate = deferred<StaffOptionListResult>()
    const fetch = vi.fn(() => gate.promise)
    const session = staffRosterSession(ref(createStaffRosterState()), fetch, () => 'u1')

    const p1 = session.load()
    const p2 = session.load()
    expect(fetch).toHaveBeenCalledTimes(1)

    gate.resolve({ data: { staff: roster } })
    await Promise.all([p1, p2])

    expect(session.loaded.value).toBe(true)
    expect(session.name('s1')).toBe('小美')
    expect(session.name('s2', { showInactive: true })).toBe('老王（离职）')
    expect(session.name('missing')).toBe(UNKNOWN_STAFF_LABEL)
    expect(session.name('')).toBe(EMPTY_STAFF_LABEL)
    expect(session.options({ includeInactive: false })).toEqual([{ label: '小美', value: 's1' }])

    await session.load()
    expect(fetch).toHaveBeenCalledTimes(1)

    fetch.mockResolvedValueOnce({ data: { staff: [activeAlice] } })
    await session.load({ force: true })
    expect(fetch).toHaveBeenCalledTimes(2)
    expect(session.list.value).toEqual([activeAlice])
  })

  it('换人登录后丢弃旧员工迟到的结果并隔离名册', async () => {
    let who: string | null = 'u1'
    const gate = deferred<StaffOptionListResult>()
    const session = staffRosterSession(ref(createStaffRosterState()), () => gate.promise, () => who)

    const pending = session.load()
    who = 'u2'
    gate.resolve({ data: { staff: roster } })
    await pending

    expect(session.loaded.value).toBe(false)
    expect(session.list.value).toEqual([])
    expect(session.name('s1')).toBe(UNKNOWN_STAFF_LABEL)
  })
})
