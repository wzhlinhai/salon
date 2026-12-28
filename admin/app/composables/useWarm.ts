import { LOG_PAGE_SIZE } from '~/utils/paging'

// 鼠标在一行上停一下（扫过去的不算）就提前读，点下去时多半已经读到了。触屏没有悬停，不做。
const REST_MS = 100

export function useWarm<T>(read: (value: T) => void) {
  let timer: ReturnType<typeof setTimeout> | undefined
  const stop = () => clearTimeout(timer)
  onBeforeUnmount(stop)
  return (value: T) => ({
    onPointerenter: (event: PointerEvent) => {
      if (event.pointerType !== 'mouse') return
      stop()
      timer = setTimeout(read, REST_MS, value)
    },
    onPointerleave: stop
  })
}

// 下面两份只读详情第一屏要的，请求内容要和详情页里写的一模一样，不然接不上、会多读一遍（e2e 有查）。
export function warmStaff(id: string, month: string) {
  const { can } = useMe()
  warm('/api/ops/get_settings', { body: {} })
  if (can('staff.manage')) warm('/api/ops/list_staff', { body: {} })
  if (can('performance.view')) warm('/api/ops/get_staff_history', { body: { staff_id: id } })
  if (can('payroll.manage')) {
    warm('/api/ops/get_payroll', { body: { month } })
    warm('/api/ops/list_base_salaries', { body: { month } })
    warm('/api/ops/list_payroll_adjustments', { body: { month, staff_id: id, limit: LOG_PAGE_SIZE } })
  }
}

export function warmCustomer(id: string) {
  warm('/api/ops/get_settings', { body: {} })
  warm('/api/ops/get_customer', { body: { id } })
  warm('/api/ops/list_customer_overview', { body: { customer_id: id, limit: 1 } })
  warm('/api/ops/list_service_history', { body: { customer_id: id, limit: SERVICE_HISTORY_PAGE, offset: 0 } })
  warm('/api/ops/list_customer_cards', { body: { customer_id: id } })
}
