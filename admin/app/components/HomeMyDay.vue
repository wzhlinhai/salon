<script setup lang="ts">
import type { components } from '~/utils/api'

// 个人首页的"我今天"：本人今天的项目业绩、售卡业绩、提成和单数，业绩和上周同日比。
// 点提成从右侧滑出今天每一笔提成怎么算出来的。
type PerformanceList = components['schemas']['PerformanceList']
type CommissionList = components['schemas']['CommissionList']

const props = defineProps<{ date: string, staffId: string }>()

const api = useApi()
const today = ref<PerformanceList | null>(null)
const lastWeek = ref<PerformanceList | null>(null)
const commissions = ref<CommissionList | null>(null)
const showCommissions = ref(false)
const guard = useRequestGuard()

async function load() {
  if (!props.date) return
  const current = guard.next()
  const previous = addDays(props.date, -7)
  const [now, before, earned] = await Promise.all([
    api.POST('/api/ops/list_performance', { body: { date_from: props.date, date_to: props.date, staff_id: props.staffId, limit: 200 } }),
    api.POST('/api/ops/list_performance', { body: { date_from: previous, date_to: previous, staff_id: props.staffId, limit: 1 } }),
    api.POST('/api/ops/list_commissions', { body: { date_from: props.date, date_to: props.date, staff_id: props.staffId, limit: 200 } })
  ])
  if (!current()) return
  today.value = now.data ?? null
  lastWeek.value = before.data ?? null
  commissions.value = earned.data ?? null
}

watch(() => [props.date, props.staffId], load, { immediate: true })

function total(list: PerformanceList | null, kind: string) {
  return Number(list?.totals.find(row => row.kind === kind)?.amount ?? 0)
}

const itemAmount = computed(() => total(today.value, 'item'))
const change = computed(() => {
  const before = total(lastWeek.value, 'item')
  if (!before) return null
  return Math.round(((itemAmount.value - before) / before) * 100)
})
const tiered = computed(() => commissions.value?.entries.some(c => c.explanation.tier) ?? false)
const orders = computed(() => {
  const ids = new Set<string>()
  for (const entry of today.value?.entries ?? []) {
    if (entry.kind === 'item' && !entry.reversal && entry.order_id) ids.add(entry.order_id)
  }
  return ids.size
})
</script>

<template>
  <HomeWidget v-if="today" title="今日业绩" data-testid="home-my-day">
    <p class="mt-2 text-amount font-semibold tracking-tight tabular-nums"><MoneyText :value="itemAmount" whole /></p>
    <p class="text-base text-dimmed tabular-nums">{{ orders ? `${orders} 单` : '暂无结账' }}<template v-if="change !== null">，较上周同日{{ change >= 0 ? '多' : '少' }} {{ Math.abs(change) }}%</template></p>
    <ul class="mt-6 text-base tabular-nums">
      <li v-if="commissions" class="border-b border-line">
        <p v-if="commissions.scheme_missing && zeroText(commissions.total)" class="flex items-baseline justify-between py-2.5" data-testid="commission-unset"><span class="text-dimmed">提成</span><span class="text-dimmed">未设置</span></p>
        <button v-else type="button" data-testid="home-my-commission" class="flex w-full items-baseline gap-3 py-2.5 text-start" @click="showCommissions = true">
          <span class="text-dimmed">提成</span>
          <small v-if="tiered" class="text-meta text-dimmed">含阶梯提成，月末确定</small>
          <b class="ms-auto font-medium">{{ yuan(commissions.total) }}</b>
          <UIcon name="i-lucide-chevron-right" class="size-4 shrink-0 self-center text-dimmed" aria-hidden="true" />
        </button>
      </li>
      <li class="flex items-baseline justify-between py-2.5"><span class="text-dimmed">售卡</span><b class="font-medium">{{ yuan(total(today, 'sale')) }}</b></li>
    </ul>

    <USlideover v-model:open="showCommissions" :title="`今日提成 ${commissions ? yuan(commissions.total) : ''}`">
      <template #body>
        <EmptyState v-if="!commissions?.entries.length" title="今日暂无提成" />
        <ul v-else class="text-base" data-testid="home-commission-list">
          <li v-for="c in commissions.entries" :key="c.id" class="border-b border-line py-2.5 last:border-0">
            <p class="flex items-baseline gap-2">
              <span class="font-medium">{{ commissionSourceNames[c.source] }}</span>
              <span v-if="c.explanation.origin.item" class="truncate text-muted">{{ c.explanation.origin.item.name }}</span>
              <span v-if="c.reversal" class="text-meta text-dimmed">冲回</span>
              <span class="ms-auto tabular-nums">{{ yuanFixed(c.amount) }}</span>
            </p>
            <p class="text-meta text-dimmed">{{ commissionExplanation(c) }}</p>
          </li>
        </ul>
      </template>
    </USlideover>
  </HomeWidget>
</template>
