<script setup lang="ts">
import type { components } from '~/utils/api'

// 已过期和快到期的卡：截至今天，不跟时间范围走。默认看 30 天内到期（含已过期）的，也能看全部有余额的卡；点一行进顾客档案。
type Report = components['schemas']['CardBalanceReport']
type Row = components['schemas']['CardBalanceRow']
type Within = '30' | '90' | 'all'
const api = useApi()
const within = ref<Within>('30')
const choices: [Within, string][] = [['30', '30 天内'], ['90', '90 天内'], ['all', '全部']]
const report = shallowRef<Report>()
const failed = ref('')
const all = ref(false)
const action = useGuardedAction()
const { busy } = action
const SHORT = 3

async function load() {
  failed.value = ''
  await action.run(async (current) => {
    const { data, error } = await api.POST('/api/ops/get_card_balance_report', { body: within.value === 'all' ? {} : { expiring_within_days: Number(within.value) } })
    if (!current()) return
    // 换了筛选没读出来，不留着上一个筛选的卡冒充这一个的。
    report.value = data
    if (!data) failed.value = errorText(error)
  })
}

onMounted(load)
watch(within, () => {
  all.value = false
  void load()
})
onDataChanged(['cards', 'orders'], load)

const shown = computed(() => all.value ? report.value?.rows ?? [] : report.value?.rows.slice(0, SHORT) ?? [])
const title = computed(() => within.value === 'all' ? '有余额的卡' : '已过期和快到期的卡')

function expiry(row: Row) {
  if (row.days_left === null || !row.expires_on) return '不过期'
  if (row.days_left < 0) return `已过期 ${-row.days_left} 天`
  return row.days_left === 0 ? '今天到期' : `还有 ${row.days_left} 天`
}

function left(row: Row) {
  const items = row.items.filter(i => i.paid_remaining + i.gift_remaining > 0).map(i => `${i.item_name}剩 ${i.paid_remaining + i.gift_remaining} 次`)
  return [row.card_type.name, ...items, Number(row.bonus) ? `赠送 ${yuan(row.bonus)}` : ''].filter(Boolean).join('，')
}
</script>

<template>
  <HomeWidget id="expiring" :title="title" large data-testid="report-expiring" :aria-busy="busy">
    <template #aside>
      <span class="flex gap-4" role="group" aria-label="到期时间"><button v-for="[key, label] in choices" :key="key" type="button" class="tap-area hover:text-default" :class="within === key && 'text-default'" :aria-pressed="within === key" @click="within = key">{{ label }}</button></span>
    </template>
    <LoadError v-if="failed" title="持卡数据加载失败" :hint="failed" @retry="load()" />
    <ListSkeleton v-else-if="!report" :rows="5" />
    <EmptyState v-else-if="!report.rows.length" title="暂无到期的卡" />
    <div v-else :class="busy && 'opacity-60'">
      <p class="mt-1 text-item font-semibold tabular-nums"><span data-figure="cards">{{ report.totals.cards }}</span> 张</p>
      <p class="text-base text-dimmed tabular-nums">剩余价值 {{ yuan(report.totals.remaining_value) }}，不含赠送<template v-if="report.truncated">，仅列最近 {{ report.rows.length }} 张</template></p>
      <ul class="mt-6 border-t border-line text-base tabular-nums">
        <li v-for="row in shown" :key="row.card_id" class="border-b border-line">
          <NuxtLink :to="`/customers/${row.customer.id}`" class="-mx-3 flex items-center gap-4 rounded-md px-3 py-2.5 hover:bg-row-hover" data-testid="balance-row" :data-kind="row.card_type.kind">
            <span class="min-w-0 flex-1"><span class="block truncate font-medium">{{ row.customer.name || UNNAMED_CUSTOMER }}</span><span class="block truncate text-meta text-dimmed">{{ left(row) }}</span></span>
            <span class="shrink-0 text-right"><span class="block" data-col="remaining_value">{{ yuan(row.remaining_value) }}</span><span class="block text-meta" :class="row.days_left !== null && row.days_left <= 7 ? 'text-default' : 'text-dimmed'" data-col="expiry">{{ expiry(row) }}</span></span>
          </NuxtLink>
        </li>
      </ul>
      <button v-if="report.rows.length > SHORT" type="button" class="mt-1 flex h-10 items-center gap-1.5 text-sm text-muted hover:text-default" :aria-expanded="all" data-testid="show-all" @click="all = !all">{{ all ? '收起' : `展开全部 ${report.rows.length} 张` }}<UIcon name="i-lucide-chevron-down" class="size-4 transition-transform motion-reduce:transition-none" :class="all && 'rotate-180'" aria-hidden="true" /></button>
    </div>
  </HomeWidget>
</template>
