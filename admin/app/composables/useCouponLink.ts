import type { components } from '~/utils/api'
import type { CouponOrderOption } from '~/utils/cashier'

type Deal = components['schemas']['Deal']
type Redemption = components['schemas']['Redemption']

// 团购券关联挂单与撤销核销的共用状态与接口调用（CashierCoupon 与 CashierUnlinkedCoupons 共用）。
export function useCouponLink(orderOptions: () => CouponOrderOption[]) {
  const NONE = '__none__'
  const api = useApi()
  const toast = useToast()
  const deals = ref<Deal[]>([])
  const dealsGuard = useRequestGuard()
  const selectedDealID = ref(NONE)
  const linkOrderID = ref(NONE)

  const activeDeals = computed(() => deals.value.filter(d => d.active))
  const dealItems = computed(() => dealChoice(deals.value, NONE).items)
  const dealPicked = computed(() => activeDeals.value.some(d => d.id === selectedDealID.value))
  const orderPicked = computed(() => orderOptions().some(o => o.value === linkOrderID.value))

  function reset() {
    dealsGuard.invalidate()
    deals.value = []
    selectedDealID.value = NONE
    linkOrderID.value = NONE
  }

  function applyDeals(all: Deal[], platform: string) {
    deals.value = all.filter(d => d.platform === platform)
    selectedDealID.value = dealChoice(deals.value, NONE).initial
  }

  async function loadDeals(platform: string, isCurrent?: () => boolean) {
    const current = isCurrent ?? dealsGuard.next()
    const { data, error } = await api.POST('/api/ops/list_groupbuy_deals', { body: {} })
    if (!current()) return false
    if (!data) {
      toast.add({ title: errorText(error), color: 'error' })
      return false
    }
    applyDeals(data.items, platform)
    return true
  }

  function callLink(redemptionID: string) {
    return api.POST('/api/ops/link_coupon_order', {
      body: { redemption_id: redemptionID, deal_id: selectedDealID.value, order_id: linkOrderID.value }
    })
  }

  function callRevoke(row: Redemption) {
    return api.POST('/api/ops/revoke_coupon', { body: { key: row.key } })
  }

  return {
    deals,
    selectedDealID,
    linkOrderID,
    activeDeals,
    dealItems,
    dealPicked,
    orderPicked,
    reset,
    loadDeals,
    callLink,
    callRevoke
  }
}
