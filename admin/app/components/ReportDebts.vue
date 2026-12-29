<script setup lang="ts">
import type { components } from '~/utils/api'

// 顾客欠款：截至今天还没还的，欠得最久的在前，点一行进顾客档案收款。逐笔要 customer.view，没有就只看合计。
type Debt = components['schemas']['OutstandingDebt']
const props = defineProps<{ today: string }>()
const api = useApi()
const { can } = useMe()
const summary = shallowRef<components['schemas']['Summary']>()
const debts = shallowRef<Debt[]>()
const failed = ref('')
const all = ref(false)
const action = useGuardedAction()
const { busy } = action
const kept = useKept('report-debts', { summary, debts })
const SHORT = 3

async function load() {
  failed.value = ''
  await action.run(async (current) => {
    const [s, list] = await Promise.all([
      api.POST('/api/ops/debt_summary', { body: {} }),
      can('customer.view') ? api.POST('/api/ops/list_outstanding_debts', { body: {} }) : null
    ])
    if (!current()) return
    if (!s.data || list?.error) {
      kept.drop()
      failed.value = errorText(s.error ?? list?.error)
      return
    }
    summary.value = s.data
    debts.value = list?.data?.items
    kept.save()
  })
}

onMounted(load)
onDataChanged(['orders', 'customers'], load)

const shown = computed(() => all.value ? debts.value ?? [] : debts.value?.slice(0, SHORT) ?? [])
const people = computed(() => new Set(debts.value?.map(d => d.customer.id)).size)
const days = (d: Debt) => Math.round((Date.parse(props.today) - Date.parse(d.business_date)) / 86_400_000)

function why(d: Debt) {
  if (d.kind === 'historical') return d.note ? `历史欠款（${d.note}）` : '历史欠款'
  return [`${dayLabel(d.business_date)}挂账`, d.item_names.join('、')].filter(Boolean).join('，')
}

function age(d: Debt) {
  if (d.kind === 'historical') return '导入时已有'
  return days(d) > 0 ? `${days(d)} 天` : '今天'
}

const columns = [{ key: 'amount', label: '欠款', always: true }, { key: 'repaid', label: '已还', always: true }, { key: 'outstanding', label: '未还', always: true }]
const cells = (t: { amount: string, repaid: string, outstanding: string }) => ({ amount: yuanCell(t.amount), repaid: yuanCell(t.repaid), outstanding: yuanCell(t.outstanding) })
</script>

<template>
  <HomeWidget id="debts" title="顾客欠款" data-testid="report-debts" :aria-busy="busy">
    <LoadError v-if="failed && !summary" whole title="欠款加载失败" :hint="failed" @retry="load()" />
    <FigureSkeleton v-else-if="!summary" />
    <EmptyState v-else-if="zeroText(summary.amount)" title="暂无欠款" />
    <template v-else>
      <p class="mt-1 text-sum font-semibold tabular-nums" data-figure="outstanding"><MoneyText :value="summary.outstanding" whole /></p>
      <p class="text-base text-dimmed tabular-nums">{{ zeroText(summary.outstanding) ? '已全部结清' : ['截至今天', people ? `${people} 位顾客` : '', `累计欠款 ${yuan(summary.amount)}`, `已还 ${yuan(summary.repaid)}`].filter(Boolean).join('，') }}</p>
      <ul v-if="debts?.length" class="mt-6 border-t border-line text-base tabular-nums" data-testid="debt-list">
        <li v-for="d in shown" :key="d.id" class="border-b border-line last:border-0">
          <NuxtLink :to="`/customers/${d.customer.id}`" class="-mx-3 flex items-center gap-4 rounded-md px-3 py-2.5 hover:bg-row-hover" data-testid="debt-row" :data-kind="d.kind">
            <span class="min-w-0 flex-1"><span class="block truncate font-medium">{{ d.customer.name || UNNAMED_CUSTOMER }}</span><span class="block truncate text-meta text-dimmed">{{ why(d) }}</span></span>
            <span class="shrink-0 text-right"><span class="block" data-col="outstanding">{{ yuanFixed(d.outstanding) }}</span><span class="block text-meta text-dimmed">{{ [age(d), zeroText(d.repaid) ? '' : `已还 ${yuan(d.repaid)}`].filter(Boolean).join('，') }}</span></span>
          </NuxtLink>
        </li>
      </ul>
      <button v-if="(debts?.length ?? 0) > SHORT" type="button" class="mt-1 flex h-10 items-center gap-1.5 text-sm text-muted hover:text-default" :aria-expanded="all" data-testid="show-all" @click="all = !all">{{ all ? '收起' : `展开全部 ${debts!.length} 笔` }}<UIcon name="i-lucide-chevron-down" class="size-4 transition-transform motion-reduce:transition-none" :class="all && 'rotate-180'" aria-hidden="true" /></button>
      <ReportTable title="按来源对账" first="来源" :columns="columns" :rows="[{ key: 'order', label: '结账挂账', cells: cells(summary.order) }, { key: 'historical', label: '历史欠款', cells: cells(summary.historical) }]" :totals="cells(summary)" testid="debt-table" />
    </template>
  </HomeWidget>
</template>
