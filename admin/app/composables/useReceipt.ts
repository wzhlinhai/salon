import type { components } from '~/utils/api'

type Receipt = components['schemas']['Receipt']

// 结完账打小票：取回来、放上屏、叫浏览器打印。收银台和「今天」的客人画面共用；last 留着给「补打」。
export function useReceipt() {
  const api = useApi()
  const { can } = useMe()
  const receipt = ref<Receipt | null>(null)
  const last = ref<Receipt | null>(null)
  const action = useGuardedAction()

  async function show(checkoutID: string) {
    if (!can('payment.collect')) return
    await action.post(
      () => api.POST('/api/ops/get_receipt', { body: { checkout_id: checkoutID } }),
      async (data) => {
        receipt.value = data
        last.value = data
        await nextTick()
        window.print()
      }
    )
  }

  function close() {
    action.invalidate()
    receipt.value = null
  }

  return { receipt, last, show, close }
}
