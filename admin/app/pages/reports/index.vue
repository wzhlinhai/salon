<script setup lang="ts">
import type { ReportRange } from '~/utils/report'

// 经营：顶上选一段时间，整页都看这一段。先是营业，再是项目和新客、卡和到期、欠款和团购；每区先说结论，对账用的大表都收着。
// 员工业绩和工资在员工页。快到期的卡和欠款看的是今天，不跟时间范围走。
definePageMeta({ permission: 'report.view', title: '经营' })

const route = useRoute()
const router = useRouter()
const { can } = useMe()
const { businessDate: today, error, load } = useStoreToday()
const range = ref<ReportRange>()
const months = ref(route.query.g === 'month')
const root = useTemplateRef<HTMLElement>('root')
useHashSection(root)

function fromQuery(): ReportRange | null {
  const { from, to } = route.query
  const asked: ReportRange = { granularity: 'day', from: String(from ?? ''), to: String(to ?? '') }
  return rangeProblem(asked, true) || asked.to > today.value ? null : asked
}

async function start() {
  if (await load()) range.value = fromQuery() ?? defaultRange('day', today.value)
}

onMounted(start)

function choose(value: ReportRange) {
  range.value = value
  months.value = false
  void router.replace({ query: { ...route.query, g: undefined, from: value.from, to: value.to } })
}
</script>

<template>
  <div ref="root">
    <PageActions><ReportRangePicker v-if="range" :model-value="range" :today="today" @update:model-value="choose" /></PageActions>
    <LoadError v-if="error && !range" title="经营数据加载失败" :hint="error" @retry="start()" />
    <ListSkeleton v-else-if="!range" :rows="8" />
    <div v-else class="space-y-20 pt-2">
      <ReportRevenue v-model:months="months" :range="range" :today="today" />
      <div class="home-two items-start"><ReportItems :range="range" /><ReportSources :range="range" /></div>
      <div class="home-two items-start"><ReportCards :range="range" /><ReportExpiring v-if="can('customer.view')" /></div>
      <div class="home-two items-start"><ReportDebts :today="today" /><ReportGroupbuy :until="range.to" :today="today" /></div>
    </div>
  </div>
</template>
