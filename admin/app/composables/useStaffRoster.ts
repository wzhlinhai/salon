import { createStaffRosterState, staffRosterSession, type StaffRosterInFlight, type StaffRosterState } from '~/utils/staffRoster'

const inFlight: StaffRosterInFlight = { staffId: null, promise: null }

// 员工名册（见 utils/staffRoster.ts）：统一读取、离职标注、下拉选项与兜底说法；
// 同一页面内共享一次 list_staff_options 读取。
export function useStaffRoster() {
  const api = useApi()
  const { me } = useMe()
  const state = useState<StaffRosterState>('staff-roster', createStaffRosterState)

  return staffRosterSession(
    state,
    () => api.POST('/api/ops/list_staff_options', { body: {} }),
    () => me.value?.staff.id ?? null,
    inFlight
  )
}
