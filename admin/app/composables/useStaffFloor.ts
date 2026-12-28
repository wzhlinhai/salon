import type { components } from '~/utils/api'
import { staffStatus, type StaffStatusOptions } from '~/utils/staffFloor'

// 在岗状态（get_staff_floor）：首页「在岗」、轮牌页、开单派人下拉各建一份，说法由 utils/staffFloor.ts 统一。
// 没有 queue.view 的人不读，下拉照原样、不标状态。读失败不弹提示：状态只是辅助，派人照常能选。
export function useStaffFloor() {
  const api = useApi()
  const { can } = useMe()
  const floor = ref<components['schemas']['StaffFloor'] | null>(null)
  // 一次都没读到时的原因：今天页据此写加载失败，不一直画占位。
  const failed = ref('')
  const guard = useRequestGuard()
  const roster = useCustomerRoster()
  const kept = useKept('staff-floor', { floor, names: roster.entries })

  async function load() {
    if (!can('queue.view')) return
    const current = guard.next()
    try {
      const { data, error } = await api.POST('/api/ops/get_staff_floor', { body: {} })
      if (!current()) return
      if (!data) {
        kept.drop()
        if (!floor.value) failed.value = errorText(error)
        return
      }
      failed.value = ''
      await roster.resolve(data.staff.flatMap(s => s.open_orders.map(o => o.customer_id)))
      if (!current()) return
      floor.value = data
      kept.save()
    } catch (error) {
      if (current() && !floor.value) failed.value = errorText(error)
      // 断网等：留着上一份，下次轮询或牌面变了再读。
    }
  }

  // 做谁只写认出来的顾客；没认出来或没有 customer.view 时只写服务中、至几点。
  function customerName(id: string) {
    return roster.identified(id) ? roster.label(id, '') : ''
  }

  function statusOf(staffID: string, options: Omit<StaffStatusOptions, 'customerName'> = {}) {
    return staffStatus(floor.value, staffID, { ...options, customerName })
  }

  return { floor, failed, load, statusOf }
}
