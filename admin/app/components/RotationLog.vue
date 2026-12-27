<script setup lang="ts">
import { rotationEventText, type Round } from '~/utils/rotationLog'

// 照片墙下面收着的接客记录：谁接了谁、轮到的还是点的；到岗、跳过、休息、调顺序和结账计轮在「变动」里。打开才读。
const props = defineProps<{ queues: { id: string, name: string }[], orders: DayOrders }>()
const { can } = useMe()
const SHORT = 8

const open = ref(false)
const all = ref(false)
const view = ref<'rounds' | 'events'>('rounds')
const picked = ref('')
const queueId = computed(() => props.queues.some(q => q.id === picked.value) ? picked.value : props.queues[0]?.id ?? '')
const { rotation, events, rounds, failed, load } = useRotationDay(props.orders)

// 牌一动（queues 换了新的一份）就跟着重读。
watch([open, queueId, () => props.queues], () => {
  if (open.value && queueId.value) void load(queueId.value)
})
watch([view, queueId], () => {
  all.value = false
})

const latest = computed(() => events.value.toReversed())
const total = computed(() => view.value === 'rounds' ? rounds.value.length : latest.value.length)
const orderOf = (round: Round) => [...props.orders.open.value, ...props.orders.settled.value].find(order => order.id === round.orderId)
const rows = computed(() => rounds.value.slice(0, all.value ? undefined : SHORT).map((round) => {
  const order = orderOf(round)
  const known = order && props.orders.identified.value[order.customer_id]
  return {
    round,
    items: order ? orderItemNames(order) : '',
    // 认得出的顾客点名字弹小卡片；未识别顾客没有档案可看。
    customerId: known && can('customer.view') ? order.customer_id : null,
    customer: known ? props.orders.customerName(order.customer_id) : ''
  }
}))
</script>

<template>
  <div>
    <div class="flex flex-wrap gap-x-5">
      <slot />
      <button v-if="queues.length" type="button" class="flex h-10 items-center gap-1.5 text-sm text-muted hover:text-default" :aria-expanded="open" data-testid="rotation-log-toggle" @click="open = !open">{{ open ? '收起接客记录' : '接客记录' }}<UIcon name="i-lucide-chevron-down" class="size-4 transition-transform motion-reduce:transition-none" :class="open && 'rotate-180'" aria-hidden="true" /></button>
    </div>
    <div v-if="open && queues.length" class="max-w-180" data-testid="rotation-log">
      <LoadError v-if="failed && !rotation" title="接客记录加载失败" :hint="failed" @retry="load(queueId)" />
      <ListSkeleton v-else-if="!rotation" :rows="3" />
      <template v-else>
        <div class="flex flex-wrap items-center justify-between gap-x-8">
          <ViewTabs v-model="view" :items="[{ key: 'rounds', label: '接客', count: rounds.length }, { key: 'events', label: '变动', count: events.length }]" label="记录" />
          <ViewTabs v-if="queues.length > 1" :model-value="queueId" :items="queues.map(q => ({ key: q.id, label: q.name }))" label="轮牌队列" @update:model-value="picked = $event" />
        </div>
        <EmptyState v-if="!total" class="mt-1" title="今日暂无记录" />
        <ol v-else-if="view === 'rounds'" class="row-list mt-1" data-testid="rotation-rounds">
          <li v-for="row in rows" :key="row.round.id" class="flex min-h-12 items-center gap-4 text-sm">
            <span class="w-12 shrink-0 text-muted tabular-nums">{{ storeTime(row.round.at) }}</span>
            <span class="w-32 shrink-0 truncate text-base font-medium" :title="row.round.staff.name">{{ row.round.staff.name }}</span>
            <span class="min-w-0 flex-1 truncate">
              <CustomerPeek v-if="row.customerId" :customer-id="row.customerId"><button type="button" class="tap-area hover:underline focus-visible:underline" aria-haspopup="dialog">{{ row.customer }}</button></CustomerPeek>
              <template v-else>{{ row.customer }}</template>
              <span v-if="row.items" class="text-muted" :class="row.customer && 'ms-3'">{{ row.items }}</span>
            </span>
            <span class="shrink-0 text-meta text-muted">{{ row.round.designated ? '点客' : '轮牌' }}</span>
          </li>
        </ol>
        <ol v-else class="row-list mt-1" data-testid="rotation-events">
          <li v-for="e in all ? latest : latest.slice(0, SHORT)" :key="e.id" class="flex min-h-12 items-center gap-4 text-sm">
            <span class="w-12 shrink-0 text-muted tabular-nums">{{ storeTime(e.created_at) }}</span>
            <span class="w-32 shrink-0 truncate text-base font-medium" :title="e.staff.name">{{ e.staff.name }}</span>
            <span class="min-w-0 flex-1 wrap-anywhere">{{ rotationEventText(e) }}</span>
            <span v-if="e.kind === 'skip' || e.kind === 'drag'" class="shrink-0 text-meta text-muted">{{ e.actor.name }}操作</span>
          </li>
        </ol>
        <button v-if="total > SHORT" type="button" class="mt-1 flex h-10 items-center gap-1.5 text-sm text-muted hover:text-default" :aria-expanded="all" @click="all = !all">{{ all ? '收起' : `展开全部 ${total} 条` }}<UIcon name="i-lucide-chevron-down" class="size-4 transition-transform motion-reduce:transition-none" :class="all && 'rotate-180'" aria-hidden="true" /></button>
      </template>
    </div>
  </div>
</template>
