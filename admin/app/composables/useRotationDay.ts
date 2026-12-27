import type { components } from '~/utils/api'
import { rotationRounds } from '~/utils/rotationLog'

// 一条队列今天的牌和流水。照片点开的面板、墙下的接客记录各取各的，打开才读。
export function useRotationDay(orders: DayOrders) {
  const api = useApi()
  const guard = useRequestGuard()
  const rotation = ref<components['schemas']['Rotation'] | null>(null)
  // 按发生先后。
  const events = ref<components['schemas']['RotationEvent'][]>([])
  const failed = ref('')

  async function load(queueId: string) {
    const current = guard.next()
    failed.value = ''
    const { data, error } = await api.POST('/api/ops/get_rotation', { body: { queue_id: queueId } })
    if (!current()) return
    if (!data) {
      failed.value = errorText(error)
      return
    }
    const log = await api.POST('/api/ops/list_rotation_events', { body: { queue_id: queueId, from: data.business_date, to: data.business_date } })
    if (!current()) return
    if (!log.data) {
      failed.value = errorText(log.error)
      return
    }
    rotation.value = data
    events.value = log.data.entries
  }

  const rounds = computed(() => rotationRounds(events.value, rotation.value?.entries ?? [], [...orders.open.value, ...orders.settled.value]))
  return { rotation, events, rounds, failed, load }
}
