<script setup lang="ts">
import type { components } from '~/utils/api'

// 今天的现场收款：现场收了多少、各收款方式多少；不进钱箱的（卡、团购、挂账……）大字旁边先写一句，再灰字列在下面。过去的日子在 CashierClose 里对账。
type Figures = components['schemas']['SystemFigures']
const props = defineProps<{ today: string, refreshKey: number }>()
const api = useApi()
const figures = ref<Figures>()
const failed = ref('')
const action = useGuardedAction()
// 现场收款里有办卡充值，和「今天实收」不是一个数。能看报表的写出差在哪几样，和收款一起读、一起换。
const { can } = useMe()
const report = ref<components['schemas']['BusinessReportRow']>()
const kept = useKept('cashier-money', { figures, report }, () => [props.today])

async function load() {
  failed.value = ''
  await action.run(async (current) => {
    const [{ data, error }, day] = await Promise.all([
      api.POST('/api/ops/preview_day_close', { body: { date: props.today } }),
      can('report.view') ? api.POST('/api/ops/get_business_report', { body: { granularity: 'day', from: props.today, to: props.today } }) : null
    ])
    if (!current()) return
    if (data) {
      figures.value = data
      report.value = day?.data?.totals
      kept.save()
      return
    }
    kept.drop()
    failed.value = errorText(error)
  })
}

onMounted(load)
watch(() => props.refreshKey, load)

const total = computed(() => (figures.value?.on_site ?? []).reduce((sum, l) => sum + cents(l.amount), 0) / 100)
const methods = computed(() => (figures.value?.on_site ?? []).filter(l => !zeroText(l.amount)).map(l => ({ key: l.method, name: paymentLabel(l.method), value: Number(l.amount), display: yuanFixed(l.amount) })).sort((a, b) => b.value - a.value))
const others = computed(() => (figures.value?.non_site ?? []).filter(l => !zeroText(l.amount)))
const note = computed(() => {
  const f = figures.value
  if (!f) return ''
  if (!f.checkout_count && !f.void_count) return '暂无结账'
  return [`结账 ${f.checkout_count} 单`, f.void_count ? `撤单 ${f.void_count} 单` : ''].filter(Boolean).join('，')
})
const SOURCES = ['办卡充值', '挂账还款', '退卡']
const includes = computed(() => {
  if (!total.value) return ''
  // 看不了报表的人不知道有多少，只说清算法。
  if (!can('report.view')) return '充值和还款也计入'
  const parts = report.value ? moneySources(report.value).parts.filter(part => SOURCES.includes(part.label)) : []
  return parts.length ? `含${parts.map(part => `${part.label} ${yuan(part.value)}`).join('、')}` : ''
})
</script>

<template>
  <HomeWidget title="今日现场收款" data-testid="cashier-money">
    <LoadError v-if="failed && !figures" whole title="现场收款加载失败" :hint="failed" @retry="load()" />
    <FigureSkeleton v-else-if="!figures" large :rows="3" />
    <template v-else>
      <p class="mt-2 flex flex-wrap items-baseline gap-x-4 tabular-nums"><span class="text-amount font-semibold tracking-tight" data-figure="on_site"><MoneyText :value="total" /></span><span v-if="others.length" class="text-base text-muted" data-testid="off-site">{{ offSiteText(others) }}</span></p>
      <p class="text-base text-dimmed tabular-nums">{{ [note, includes].filter(Boolean).join('，') }}</p>
      <ReportRank :rows="methods" class="mt-5" />
      <CashierOffBox :lines="others" :unrecorded="figures.unrecorded" />
    </template>
  </HomeWidget>
</template>
