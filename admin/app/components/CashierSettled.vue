<script setup lang="ts">
import type { components } from '~/utils/api'

type Order = components['schemas']['Order']
const props = defineProps<{
  refreshKey: number
  customerName: (id: string) => string
  resolveNames: (orders: Order[]) => Promise<void>
  canVoid: (order: Order) => boolean
  canChangeStaff: (order: Order) => boolean
  staffItems: { label: string, value: string }[]
  staffName: (id: string | null | undefined) => string
}>()
const emit = defineEmits<{ voided: [order: Order] }>()
const api = useApi()
const toast = useToast()
const orders = ref<Order[]>([])
const total = ref(0)
const loading = ref(false)
const loadError = ref('')
const listGuard = useRequestGuard()

function failed(error: unknown) {
  if (orders.value.length) toast.add({ title: errorText(error), color: 'error' })
  else loadError.value = errorText(error)
}

async function load() {
  const current = listGuard.next()
  loading.value = true
  loadError.value = ''
  try {
    const { data, error } = await api.POST('/api/ops/list_orders', { body: {} })
    if (!current()) return
    if (!data) return failed(error)
    orders.value = data.items
    total.value = data.total
    await props.resolveNames(data.items)
  } catch (error) {
    if (current()) failed(error)
  } finally {
    if (current()) loading.value = false
  }
}

watch(() => props.refreshKey, load)

const expanded = ref(false)
// 列表只取了最近一批时不知道全天合计，只写单数。
const summary = computed(() => {
  if (loading.value && !orders.value.length) return '今日已结订单…'
  const paid = orders.value.filter(order => order.status === 'paid')
  if (loadError.value) return '今日已结订单加载失败'
  if (!total.value) return '今天还没有结账'
  // total 含撤掉的单，所以这里说「张单」不说「结了」。
  if (total.value > orders.value.length) return `今天 ${total.value} 张单`
  return `今日已结 ${paid.length} 单 · ${yuan(money(paid.reduce((sum, order) => sum + cents(order.net), 0)))}`
})
onMounted(load)

async function onVoided(order: Order) {
  emit('voided', order)
  await load()
}
</script>

<template>
  <section data-testid="settled-orders">
    <!-- 收成一行（样稿 02）：结了几单、收了多少；点开才列明细，撤单、改做的人、收款记录都在明细里。 -->
    <div class="-mx-2">
      <button
        type="button"
        class="flex min-h-9 w-full items-center gap-2 rounded-md px-2 text-left text-sm text-muted hover:bg-hover"
        :aria-expanded="expanded"
        aria-controls="settled-list"
        data-testid="settled-toggle"
        @click="expanded = !expanded"
      >
        <span class="tabular-nums">{{ summary }}</span>
        <UIcon name="i-lucide-chevron-right" class="ms-auto size-4 transition-transform" :class="expanded && 'rotate-90'" aria-hidden="true" />
      </button>
    </div>
    <div v-show="expanded" id="settled-list" class="mt-1 border-y border-default">
      <ListSkeleton v-if="loading && !orders.length" :rows="3" />
      <LoadError v-else-if="loadError" title="今日已结订单没读出来" :hint="loadError" @retry="load()" />
      <EmptyState v-else-if="!orders.length" class="px-3" title="今天还没有结账的单。" hint="结过账的单会列在这里，结错了可以撤单。" />
      <SettledOrders
        :orders="orders"
        :customer-name="customerName"
        :can-void="canVoid"
        :can-change-staff="canChangeStaff"
        :staff-items="staffItems"
        :staff-name="staffName"
        @changed="load"
        @voided="onVoided"
      />
      <p class="flex items-center gap-2 border-t border-default px-3 py-2 text-meta text-muted">
        <span v-if="total > orders.length">只显示最近 {{ orders.length }} 张</span>
        <NuxtLink to="/orders" class="tap-area ms-auto inline-flex items-center underline-offset-2 hover:text-default hover:underline">看全部单据</NuxtLink>
      </p>
    </div>
  </section>
</template>
