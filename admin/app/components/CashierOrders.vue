<script setup lang="ts">
import type { components } from '~/utils/api'

// 一天里已结和已撤的单：先列最近几张，展开看全部，50 张一批往下取。点一张在原位看明细，更换服务人员、撤单、售后都在里面。
type Order = components['schemas']['Order']
type Status = 'all' | 'voided'
const props = defineProps<{ day: string, today: string, refreshKey: number, windowDays: number }>()
const emit = defineEmits<{ voided: [order: Order], changed: [], aftersale: [order: Order] }>()

const PAGE = 50
// 后端一次最多给这么多；改了一张单重读时，已经翻出来的都留着。
const MAX = 100
const SHORT = 8
const api = useApi()
const roster = useCustomerRoster()
const staffRoster = useStaffRoster()
const orders = ref<Order[]>([])
const total = ref(0)
const ready = ref(false)
const failed = ref('')
const all = ref(false)
const status = ref<Status>('all')
// 今天还没有结账时往回找最近有单的一天（最多一周）：早上来查昨天的单、退款不用先翻日期。
const LOOK_BACK = 7
const listedDay = ref(props.day)
const action = useGuardedAction()
const { busy } = action
const kept = useKept('cashier-orders', { orders, total, listedDay, ready, names: roster.entries }, () => [props.day, status.value])
const staffItems = computed(() => [...staffRoster.map.value].map(([value, s]) => ({ label: s.name, value })))

async function load(more = false) {
  failed.value = ''
  await action.run(async (current) => {
    const read = (day: string) => api.POST('/api/ops/list_orders', { body: { business_date: day, status: status.value, limit: more ? PAGE : Math.min(MAX, Math.max(PAGE, orders.value.length)), offset: more ? orders.value.length : 0, include_actions: true } })
    let day = more ? listedDay.value : props.day
    const [first] = await Promise.all([read(day), staffRoster.load()])
    let list = first
    for (let back = 1; !more && props.day === props.today && status.value === 'all' && back <= LOOK_BACK && list.data?.total === 0; back++) {
      if (!current()) return
      const earlier = await read(addDays(props.today, -back))
      if (!earlier.data) break
      if (earlier.data.total) {
        list = earlier
        day = addDays(props.today, -back)
      }
    }
    if (!current()) return
    if (!list.data) {
      kept.drop()
      failed.value = errorText(list.error)
      return
    }
    // 顾客名和单一起出来，不先写「顾客」再换。
    await roster.resolve(list.data.items.map(o => o.customer_id))
    if (!current()) return
    const known = new Set(more ? orders.value.map(o => o.id) : [])
    orders.value = [...(more ? orders.value : []), ...list.data.items.filter(o => !known.has(o.id))]
    total.value = list.data.total
    listedDay.value = day
    ready.value = true
    kept.save()
  })
}

onMounted(() => load())
watch(() => props.refreshKey, () => load())
watch(status, () => {
  ready.value = false
  orders.value = []
  all.value = false
  void load()
})

const shown = computed(() => all.value ? orders.value : orders.value.slice(0, SHORT))
const customerName = (id: string) => roster.label(id, '顾客')
const staffName = (id: string | null | undefined) => formatStaffName(staffRoster.map.value, id)
const emptyTitle = computed(() => status.value === 'voided' ? '暂无撤单' : props.day === props.today ? '今日暂无结账' : '当日无单据')
</script>

<template>
  <section class="min-w-0" data-testid="settled-orders" :aria-busy="busy">
    <HomeWidget title="已结账">
      <template #aside>
        <span class="flex gap-4" role="group" aria-label="单据状态"><button v-for="[key, label] in ([['all', '全部'], ['voided', '已撤单']] as const)" :key="key" type="button" class="tap-area hover:text-default" :class="status === key && 'text-default'" :aria-pressed="status === key" @click="status = key">{{ label }}</button></span>
      </template>
      <LoadError v-if="failed && !ready" whole title="单据加载失败" :hint="failed" @retry="load()" />
      <ListSkeleton v-else-if="!ready" :rows="4" />
      <EmptyState v-else-if="!orders.length" :title="emptyTitle" />
      <p v-if="ready && orders.length && listedDay !== day" class="mt-1 text-base text-muted" data-testid="settled-earlier">今日未结账，以下是 {{ dayLabel(listedDay) }}</p>
      <div v-if="ready && orders.length" class="mt-1" :class="busy && 'opacity-60'">
        <SettledOrders :orders="shown" :customer-name="customerName" :staff-items="staffItems" :staff-name="staffName" :aftersale-since="addDays(today, -windowDays)" @changed="emit('changed')" @voided="order => emit('voided', order)" @aftersale="order => emit('aftersale', order)" />
        <div v-if="total > SHORT" class="mt-1 flex items-center gap-4">
          <button type="button" class="flex h-10 items-center gap-1.5 text-sm text-muted hover:text-default" :aria-expanded="all" data-testid="settled-toggle" @click="all = !all">{{ all ? '收起' : `展开全部 ${total} 单` }}<UIcon name="i-lucide-chevron-down" class="size-4 transition-transform motion-reduce:transition-none" :class="all && 'rotate-180'" aria-hidden="true" /></button>
          <UButton v-if="all && total > orders.length" size="sm" color="neutral" variant="ghost" :loading="busy" data-testid="settled-more" @click="load(true)">再看 {{ Math.min(PAGE, total - orders.length) }} 单</UButton>
        </div>
      </div>
    </HomeWidget>
  </section>
</template>
