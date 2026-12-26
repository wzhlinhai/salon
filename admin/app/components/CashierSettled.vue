<script setup lang="ts">
import type { components } from '~/utils/api'

type Order = components['schemas']['Order']
const props = defineProps<{
  refreshKey: number
  customerName: (id: string) => string
  resolveNames: (orders: Order[]) => Promise<void>
  staffItems: { label: string, value: string }[]
  staffName: (id: string | null | undefined) => string
}>()
const emit = defineEmits<{ voided: [order: Order] }>()
const api = useApi()
const toast = useToast()
const orders = ref<Order[]>([])
const total = ref(0)
const loadError = ref('')
const listAction = useGuardedAction()
const { busy: loading } = listAction

function failed(error: unknown) {
  if (orders.value.length) toast.add({ title: errorText(error), color: 'error' })
  else loadError.value = errorText(error)
}

async function load() {
  loadError.value = ''
  await listAction.run(async (current) => {
    try {
      const { data, error } = await api.POST('/api/ops/list_orders', { body: { include_actions: true } })
      if (!current()) return
      if (!data) return failed(error)
      orders.value = data.items
      total.value = data.total
      await props.resolveNames(data.items)
    } catch (error) {
      if (current()) failed(error)
    }
  })
}

watch(() => props.refreshKey, load)

const expanded = ref(false)
// 列表只取了最近一批时不知道全天合计，只写单数。
const summary = computed(() => {
  if (loading.value && !orders.value.length) return '今日已结订单…'
  const paid = orders.value.filter(order => order.status === 'paid')
  if (loadError.value) return '今日已结订单加载失败'
  if (!total.value) return '今日暂无结账'
  // total 含撤掉的单，所以这里说「张单」不说「结了」。
  if (total.value > orders.value.length) return `今日 ${total.value} 单`
  return `今日已结 ${paid.length} 单，${yuan(money(paid.reduce((sum, order) => sum + cents(order.net), 0)))}`
})
onMounted(load)

async function onVoided(order: Order) {
  emit('voided', order)
  await load()
}
</script>

<template>
  <section data-testid="settled-orders">
    <!-- 收成一行：结了几单、收了多少；点开才列明细，撤单、改做的人、收款记录都在明细里。 -->
    <button
      type="button"
      class="inline-flex min-h-8 items-center gap-1 text-sm text-muted hover:text-default"
      :aria-expanded="expanded"
      aria-controls="settled-list"
      data-testid="settled-toggle"
      @click="expanded = !expanded"
    >
      <span class="tabular-nums">{{ summary }}</span>
      <UIcon name="i-lucide-chevron-down" class="size-4" :class="expanded && 'rotate-180'" aria-hidden="true" />
    </button>
    <div v-show="expanded" id="settled-list" class="mt-2">
      <ListView :loading="loading" :error="loadError" :empty="!orders.length" :rows="3" error-title="今日已结订单加载失败" empty-title="今日暂无已结账订单" @retry="load()">
        <SettledOrders
          :orders="orders"
          :customer-name="customerName"
          :staff-items="staffItems"
          :staff-name="staffName"
          @changed="load"
          @voided="onVoided"
        />
      </ListView>
      <p class="flex items-center gap-2 pt-3 text-meta text-muted">
        <span v-if="total > orders.length">只显示最近 {{ orders.length }} 张</span>
        <UButton to="/orders" size="sm" color="neutral" variant="ghost">全部单据</UButton>
      </p>
    </div>
  </section>
</template>
