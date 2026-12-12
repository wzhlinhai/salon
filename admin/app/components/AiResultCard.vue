<script setup lang="ts">
import type { components } from '~/utils/api'
import type { CustomerGlance } from '~/composables/useCustomerGlance'
import { businessReportLink, periodText, resultCardRequest, type ResultCard } from '~/utils/resultCard'

// AI 查到的东西另画一张结果卡片（工单 #616 第三部分，ADR-0020）：营业报表画走势、写合计，顾客画成档案小卡，查找顾客列名单。
// 卡片只带操作名和参数：这里按本人权限用同样的参数再取一次，显示真名和卡片上的几项数，和报表页、档案页同一个接口；
// 取不到（没权限、顾客已不可见、认不得的卡片）就整张不出现。图不单独承载数字（DESIGN.md 图表），合计写在图上面，点开报表页看明细。
type BusinessReport = components['schemas']['BusinessReport']
type Customer = components['schemas']['Customer']

const props = defineProps<{ card: ResultCard }>()

// 名单最多列这么多行，多的去顾客页查。
const LIST_ROWS = 8

const api = useApi()
const { load: loadGlance } = useCustomerGlance()
const request = computed(() => resultCardRequest(props.card))
const report = ref<BusinessReport | null>(null)
const glance = ref<CustomerGlance | null>(null)
const customers = ref<Customer[] | null>(null)
const loading = ref(true)
const guard = useRequestGuard()

// 卡片换了内容（另一个操作或另一组参数）才重新取；对话每轮重建条目时同一张卡片不重取，已显示的数不闪。
const cardKey = computed(() => `${props.card.op} ${JSON.stringify(props.card.params)}`)

async function load() {
  const current = guard.next()
  const asked = request.value
  report.value = null
  glance.value = null
  customers.value = null
  if (!asked) {
    loading.value = false
    return
  }
  loading.value = true
  try {
    switch (asked.op) {
      case 'get_business_report': {
        const { data } = await api.POST('/api/ops/get_business_report', { body: asked.body })
        if (current()) report.value = data ?? null
        break
      }
      case 'get_customer': {
        const data = await loadGlance(asked.body.id)
        if (current()) glance.value = data
        break
      }
      case 'search_customers': {
        // 多取一位，才知道是不是不止 LIST_ROWS 位；模型给的条数是它自己翻页用的，卡片不照搬。
        const { data } = await api.POST('/api/ops/search_customers', { body: { ...asked.body, limit: LIST_ROWS + 1 } })
        if (current()) customers.value = data?.items ?? null
        break
      }
    }
  } catch {
    // 断网等异常：卡片整张不出现，和取不到一样。
  } finally {
    if (current()) loading.value = false
  }
}

watch(cardKey, () => void load(), { immediate: true })

const reportBody = computed(() => request.value?.op === 'get_business_report' ? request.value.body : null)
const chart = computed(() => {
  const r = report.value
  if (!r || r.rows.length < 2) return null
  return {
    categories: r.rows.map(row => r.granularity === 'day' ? row.period.slice(5) : row.period),
    series: [
      { name: '实收', values: r.rows.map(row => Number(row.service_revenue)) },
      { name: '办卡充值', values: r.rows.map(row => Number(row.sales_revenue)) }
    ]
  }
})
</script>

<template>
  <ListSkeleton v-if="loading && request" :rows="2" />
  <section v-else-if="report && reportBody" class="space-y-2 border-t border-default pt-3" data-testid="ai-result-card" data-kind="report">
    <p class="text-xs text-muted">营业报表 · {{ periodText(reportBody) }}</p>
    <p class="text-sm text-highlighted tabular-nums">
      实收 <span class="font-semibold" data-testid="ai-card-service-revenue">{{ yuan(report.totals.service_revenue) }}</span>
      <template v-if="Number(report.totals.sales_revenue)">，办卡充值 {{ yuan(report.totals.sales_revenue) }}</template>
      ，来了 {{ formatGuest(report.totals.guest_total) }} 位，结账 {{ report.totals.checkout_count }} 单
    </p>
    <ReportChart v-if="chart" :label="`${periodText(reportBody)} 的实收和办卡充值走势，合计写在上面，明细在营业报表`" :categories="chart.categories" :series="chart.series" />
    <NuxtLink :to="businessReportLink(reportBody)" class="tap-area inline-flex items-center text-sm hover:underline">打开营业报表<UIcon name="i-lucide-chevron-right" class="size-4" aria-hidden="true" /></NuxtLink>
  </section>
  <section v-else-if="glance" class="space-y-2 border-t border-default pt-3 text-sm" data-testid="ai-result-card" data-kind="customer">
    <div class="flex items-center gap-3">
      <span class="grid size-10 shrink-0 place-items-center rounded-full bg-tag-gray text-figure" aria-hidden="true">{{ customerLabel(glance.customer).slice(0, 1) }}</span>
      <div class="min-w-0">
        <p class="truncate text-base font-semibold">{{ customerLabel(glance.customer) }}</p>
        <p class="truncate text-meta text-muted tabular-nums">
          {{ [glance.customer.phone, glance.balance ? `储值卡余 ${yuan(money(glance.balance))}` : '', glance.counts ? `次卡剩 ${glance.counts} 次` : ''].filter(Boolean).join(' · ') || '未留手机号' }}
        </p>
      </div>
    </div>
    <p v-if="glance.last" class="text-muted">上次 · {{ monthDay(glance.last.date) }}<template v-if="glance.last.staff"> · {{ glance.last.staff }}</template> · {{ glance.last.items }}</p>
    <p v-else class="text-muted">新客</p>
    <NuxtLink :to="`/customers/${glance.customer.id}`" class="tap-area inline-flex items-center hover:underline">查看档案<UIcon name="i-lucide-chevron-right" class="size-4" aria-hidden="true" /></NuxtLink>
  </section>
  <section v-else-if="customers" class="space-y-1 border-t border-default pt-3 text-sm" data-testid="ai-result-card" data-kind="customer_list">
    <p class="text-xs text-muted"><template v-if="customers.length > LIST_ROWS">找到的不止 {{ LIST_ROWS }} 位顾客，先列 {{ LIST_ROWS }} 位，其余去顾客页查</template><template v-else>找到 {{ customers.length }} 位顾客</template></p>
    <ul v-if="customers.length">
      <li v-for="customer in customers.slice(0, LIST_ROWS)" :key="customer.id">
        <NuxtLink :to="`/customers/${customer.id}`" class="flex items-center justify-between gap-3 rounded-card px-2 py-2 hover:bg-hover">
          <span class="truncate">{{ customerLabel(customer) }}</span>
          <span class="shrink-0 text-meta text-muted tabular-nums">{{ customer.phone || '未留手机号' }}</span>
        </NuxtLink>
      </li>
    </ul>
  </section>
</template>
