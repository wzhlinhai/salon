<script setup lang="ts">
import type { components } from '~/utils/api'

// 这天一个预约都没有时，排班表上面放几位超过平时间隔还没来、也没约下一次的顾客，点一位直接约。
// 口径和顺序同顾客名册的「待回访」。读不出来就不出，不影响排班表。
type Row = components['schemas']['CustomerOverview']
const emit = defineEmits<{ pick: [customer: Row['customer']] }>()
const SHOWN = 4
// 间隔不到一周的多半是连着来补做，不是平时的习惯。
const MIN_CYCLE = 7
const api = useApi()
const rows = ref<Row[]>([])
const total = ref(0)
const state = ref<'loading' | 'ready' | 'failed'>('loading')
const guard = useRequestGuard()
const kept = useKept('booking-due', { rows, total, state })

async function load() {
  const current = guard.next()
  const { data } = await api.POST('/api/ops/list_customer_overview', { body: { segment: 'due', sort: 'overdue', limit: 20, offset: 0 } })
  if (!current()) return
  if (!data) {
    kept.drop()
    if (state.value === 'loading') state.value = 'failed'
    return
  }
  rows.value = data.items.filter(row => !row.next_appointment && (row.cycle_days ?? 0) >= MIN_CYCLE).slice(0, SHOWN)
  total.value = data.total
  state.value = 'ready'
  kept.save()
}

onMounted(load)
onDataChanged(['appointments', 'orders', 'customers'], load)
</script>

<template>
  <div class="mt-5">
    <div class="flex items-baseline justify-between gap-4 text-sm">
      <!-- empty-state-exempt: 下面的表还要能点，这里只说一句 -->
      <p class="text-dimmed" data-testid="booking-day-empty">暂无预约<template v-if="rows.length">，这几位到了该来的时候，点一位直接约</template></p>
      <NuxtLink v-if="rows.length" to="/customers?segment=due" class="tap-area shrink-0 text-muted hover:text-default">全部待回访 {{ countText(total) }} 位</NuxtLink>
    </div>
    <!-- 读的时候先占住位置，下面的排班表不跳。 -->
    <div v-if="state === 'loading'" class="mt-2 h-15" aria-hidden="true" />
    <ul v-else-if="rows.length" class="-mx-3 mt-2 grid grid-cols-2 lg:grid-cols-4" aria-label="待回访的顾客" data-testid="booking-due">
      <li v-for="row in rows" :key="row.customer.id" class="min-w-0">
        <button type="button" class="w-full rounded-md px-3 py-2 text-start transition-colors hover:bg-row-hover" @click="emit('pick', row.customer)">
          <span class="block truncate text-base font-medium">{{ row.customer.name || row.customer.phone || '未填姓名' }}</span>
          <span class="mt-0.5 block truncate text-meta text-dimmed tabular-nums">{{ row.days_since_last_visit }} 天没来，平时 {{ row.cycle_days }} 天一次</span>
        </button>
      </li>
    </ul>
  </div>
</template>
