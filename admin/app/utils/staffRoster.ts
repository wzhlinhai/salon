import { computed, type Ref } from 'vue'
import type { components } from './api'

// 员工名册：后台各页和弹窗用到的员工名单、在职标注、下拉选项与兜底说法统一在这里。
// 这个文件不用 Nuxt 的自动导入，单元测试（test/unit）能直接引；页面和组件用 composables/useStaffRoster.ts。
export type StaffOption = components['schemas']['StaffOption']
export type StaffOptionListResult = { data?: { staff: StaffOption[] }, error?: unknown }

// 统一说法：没有员工（id 为空）写「未填」；有 id 但名册里找不到写「未知员工」；不在职一律写「（离职）」。
export const EMPTY_STAFF_LABEL = '未填'
export const UNKNOWN_STAFF_LABEL = '未知员工'
export const INACTIVE_STAFF_SUFFIX = '（离职）'

export function staffOptionLabel(staff: Pick<StaffOption, 'name' | 'active'>): string {
  return staff.active ? staff.name : `${staff.name}${INACTIVE_STAFF_SUFFIX}`
}

export function staffSelectItems(
  list: readonly StaffOption[],
  options: { includeInactive?: boolean } = {}
): { label: string, value: string }[] {
  const { includeInactive = true } = options
  return list
    .filter(s => includeInactive || s.active)
    .map(s => ({ label: staffOptionLabel(s), value: s.id }))
}

export function formatStaffName(
  list: readonly StaffOption[] | ReadonlyMap<string, Pick<StaffOption, 'name' | 'active'>>,
  id: string | null | undefined,
  options: { showInactive?: boolean } = {}
): string {
  if (!id) return EMPTY_STAFF_LABEL
  const found = Array.isArray(list) ? list.find(s => s.id === id) : (list as ReadonlyMap<string, Pick<StaffOption, 'name' | 'active'>>).get(id)
  if (!found) return UNKNOWN_STAFF_LABEL
  return options.showInactive ? staffOptionLabel(found) : found.name
}

export interface StaffRosterState {
  staffId: string | null
  staff: StaffOption[]
  loaded: boolean
}

export function createStaffRosterState(): StaffRosterState {
  return {
    staffId: null,
    staff: [],
    loaded: false
  }
}

export interface StaffRosterInFlight {
  staffId: string | null
  promise: Promise<StaffOptionListResult> | null
}

// 员工名册状态：并发读取共享一次在途请求；按登录员工隔离，换人登录不会带出上一个人的名册。
export function staffRosterSession(
  stateRef: Ref<StaffRosterState>,
  fetch: () => Promise<StaffOptionListResult>,
  currentStaffId: () => string | null = () => 'default',
  inFlight: StaffRosterInFlight = { staffId: null, promise: null }
) {
  const list = computed<StaffOption[]>(() => (
    stateRef.value.staffId === currentStaffId() ? stateRef.value.staff : []
  ))
  const loaded = computed<boolean>(() => (
    stateRef.value.staffId === currentStaffId() && stateRef.value.loaded
  ))
  const map = computed(() => new Map(list.value.map(s => [s.id, s])))

  async function load(opts: { force?: boolean } = {}): Promise<StaffOptionListResult> {
    const staffId = currentStaffId()
    if (!staffId) return { data: { staff: [] } }
    if (!opts.force && loaded.value) return { data: { staff: list.value } }
    if (!opts.force && inFlight.promise && inFlight.staffId === staffId) return inFlight.promise
    let promise: Promise<StaffOptionListResult> | null = null
    promise = (async () => {
      try {
        const result = await fetch()
        if (currentStaffId() === staffId && result.data) {
          stateRef.value = { staffId, staff: result.data.staff, loaded: true }
        }
        return result
      } finally {
        if (inFlight.promise === promise) {
          inFlight.promise = null
          inFlight.staffId = null
        }
      }
    })()
    inFlight.staffId = staffId
    inFlight.promise = promise
    return promise
  }

  function name(id: string | null | undefined, opts?: { showInactive?: boolean }): string {
    return formatStaffName(map.value, id, opts)
  }

  function options(opts?: { includeInactive?: boolean }): { label: string, value: string }[] {
    return staffSelectItems(list.value, opts)
  }

  function reset() {
    stateRef.value = createStaffRosterState()
    inFlight.staffId = null
    inFlight.promise = null
  }

  return { list, loaded, map, load, name, options, reset }
}
