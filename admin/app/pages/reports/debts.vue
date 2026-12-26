<script setup lang="ts">
// 欠款对账：先一句话说到今天一共欠过多少、还了多少、未还多少，一根已还/未还的条；
// 下面「还没还的」按欠的天数从久到近，一行一笔：谁欠的、哪天怎么欠的、未还多少、欠了几天。
// 按来源（单上挂账、历史欠款）的合计表收在最下面。撤单作废的挂账不计。逐笔列表要 customer.view，没有就只看合计。
import type { components } from '~/utils/api'

definePageMeta({ permission: 'report.view', title: '欠款对账' })

type Summary = components['schemas']['Summary']
type Debt = components['schemas']['OutstandingDebt']

const api = useApi()
const toast = useToast()
const { can } = useMe()
const summary = ref<Summary | null>(null)
const debts = ref<Debt[] | null>(null)
const { businessDate: today, load: loadToday } = useStoreToday()
const failed = ref(false)
const guard = useRequestGuard()

async function load() {
  const current = guard.next()
  failed.value = false
  const listed = can('customer.view')
  const [s, , list] = await Promise.all([
    api.POST('/api/ops/debt_summary', { body: {} }),
    loadToday(),
    listed ? api.POST('/api/ops/list_outstanding_debts', { body: {} }) : null
  ])
  if (!current()) return
  if (!s.data) {
    failed.value = true
    toast.add({ title: errorText(s.error), color: 'error' })
    return
  }
  summary.value = s.data
  debts.value = list?.data?.items ?? null
  if (list && !list.data) toast.add({ title: errorText(list.error), color: 'error' })
}

onMounted(load)

function daysOwed(d: Debt) {
  if (!today.value) return 0
  return Math.round((Date.parse(today.value) - Date.parse(d.business_date)) / 86_400_000)
}

const customers = computed(() => new Set((debts.value ?? []).map(d => d.customer.id)).size)
const oldest = computed(() => debts.value?.[0])

const brief = computed(() => {
  const s = summary.value
  if (!s) return []
  const { parts, say, bold } = briefWriter()
  if (!Number(s.amount)) {
    say('暂无欠款记录。')
    return parts
  }
  if (!Number(s.outstanding)) {
    say(`累计欠款 ${yuan(s.amount)}，已全部结清。`)
    return parts
  }
  say('剩余欠款 ')
  bold(yuan(s.outstanding), undefined, 'outstanding')
  say(`，累计欠款 ${yuan(s.amount)}，已还 ${yuan(s.repaid)}`)
  say(debts.value ? `，涉及 ${customers.value} 位顾客。` : '。')
  const first = oldest.value
  if (first && daysOwed(first) > 0) {
    say('最长欠款时间 ')
    bold(`${daysOwed(first)} 天`)
    say('。')
  }
  return parts
})

// 已还占一共欠过的比例，条的两段。
const repaidShare = computed(() => {
  const s = summary.value
  if (!s || !Number(s.amount)) return 0
  return Number(s.repaid) / Number(s.amount)
})

function rowMeta(d: Debt) {
  if (d.kind === 'historical') return d.note ? `历史欠款（${d.note}）` : '历史欠款'
  return [`${monthDay(d.business_date)} 结账挂账`, d.item_names.join('、'), `${d.recorded_by.name}经手`].filter(Boolean).join('，')
}

function ageText(d: Debt) {
  if (d.kind === 'historical') return '导入时已有'
  const days = daysOwed(d)
  return days ? `${days} 天` : '今天'
}

const rows = computed(() => summary.value
  ? [
      { key: 'order', label: '单上挂账', totals: summary.value.order },
      { key: 'historical', label: '历史欠款', totals: summary.value.historical }
    ]
  : [])
</script>

<template>
  <div class="space-y-12">
    <LoadError v-if="failed && !summary" title="欠款加载失败" @retry="load" />
    <ListSkeleton v-else-if="!summary" />

    <template v-if="summary">
      <ReportBrief :parts="brief" />

      <div v-if="Number(summary.amount)" data-testid="debt-bar">
        <div class="flex h-2.5 gap-0.75 *:rounded-tick" role="img" :aria-label="`已还 ${yuan(summary.repaid)}，未还 ${yuan(summary.outstanding)}`">
          <div v-if="Number(summary.repaid)" class="bg-ink" :style="{ flexGrow: repaidShare, flexBasis: 0 }" />
          <div v-if="Number(summary.outstanding)" class="bg-bar" :style="{ flexGrow: 1 - repaidShare, flexBasis: 0 }" />
        </div>
        <div class="mt-2 flex gap-4 text-meta text-muted">
          <span class="flex items-center gap-1"><span class="size-2 rounded-full bg-ink" />已还 {{ yuan(summary.repaid) }}</span>
          <span class="flex items-center gap-1"><span class="size-2 rounded-full bg-bar" />未还 {{ yuan(summary.outstanding) }}</span>
        </div>
      </div>

      <section v-if="debts && Number(summary.amount)" data-testid="debt-list">
        <h2 class="sec">未还款</h2>
        <EmptyState v-if="!debts.length" title="暂无未结欠款" />
        <div v-else class="row-list [--row-inset:12px]">
          <NuxtLink
            v-for="d in debts"
            :key="d.id"
            :to="`/customers/${d.customer.id}`"
            data-testid="debt-row"
            :data-kind="d.kind"
            class="-mx-3 flex items-center gap-3 px-3 py-3 hover:bg-row-hover"
          >
            <div class="min-w-0 flex-1">
              <p class="text-base font-medium">{{ d.customer.name || UNNAMED_CUSTOMER }}</p>
              <p class="truncate text-meta text-muted">{{ rowMeta(d) }}</p>
            </div>
            <div class="shrink-0 text-right">
              <p class="text-base font-medium tabular-nums" data-col="outstanding">{{ yuan(d.outstanding) }}</p>
              <p class="text-meta text-muted">{{ [ageText(d), Number(d.repaid) ? `已还 ${yuan(d.repaid)}` : ''].filter(Boolean).join('，') }}</p>
            </div>
          </NuxtLink>
        </div>
      </section>

      <details v-if="Number(summary.amount)" class="group" data-testid="debt-details">
        <summary class="unfold">
          <span>按来源合计：结账挂账 {{ yuan(summary.order.amount) }} / 已还 {{ yuan(summary.order.repaid) }}；历史欠款 {{ yuan(summary.historical.amount) }} / 已还 {{ yuan(summary.historical.repaid) }}</span>
          <UIcon name="i-lucide-chevron-down" class="size-4 shrink-0 group-open:rotate-180" aria-hidden="true" />
        </summary>
        <div class="-mx-2 mt-3 overflow-x-auto">
          <table class="data-table tabular-nums" data-testid="debt-table">
            <thead>
              <tr>
                <th scope="col" class="px-3 py-2 text-left font-normal">来源</th>
                <th scope="col" class="px-3 text-right font-normal">欠款</th>
                <th scope="col" class="px-3 text-right font-normal">已还</th>
                <th scope="col" class="px-3 text-right font-normal">未还</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="row in rows" :key="row.key" :data-kind="row.key">
                <th scope="row" class="px-3 py-2 text-left font-normal">{{ row.label }}</th>
                <td class="px-3 text-right" :class="dimZero(row.totals.amount)" data-col="amount">{{ yuanCell(row.totals.amount) }}</td>
                <td class="px-3 text-right" :class="dimZero(row.totals.repaid)" data-col="repaid">{{ yuanCell(row.totals.repaid) }}</td>
                <td class="px-3 text-right font-medium" :class="dimZero(row.totals.outstanding)" data-col="outstanding">{{ yuanCell(row.totals.outstanding) }}</td>
              </tr>
            </tbody>
            <tfoot class="font-semibold">
              <tr class="border-y border-default" data-testid="debt-totals">
                <th scope="row" class="px-3 py-2 text-left">合计</th>
                <td class="px-3 text-right" data-col="amount">{{ yuanCell(summary.amount) }}</td>
                <td class="px-3 text-right" data-col="repaid">{{ yuanCell(summary.repaid) }}</td>
                <td class="px-3 text-right" data-col="outstanding">{{ yuanCell(summary.outstanding) }}</td>
              </tr>
            </tfoot>
          </table>
        </div>
      </details>
    </template>
  </div>
</template>
