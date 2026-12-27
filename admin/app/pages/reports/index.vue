<script setup lang="ts">
import type { ReportRange } from '~/utils/report'

// 经营：顶上选一段时间，整页都看这一段。先是营业，再是项目和新客、卡和到期、欠款和团购；每区先说结论，对账用的大表都收着。
// 员工业绩和工资在员工页。快到期的卡和欠款看的是今天，不跟时间范围走。
definePageMeta({ permission: 'report.view', title: '经营', description: '实收是扣除折扣后顾客应付的金额，含卡余额、团购和挂账抵的部分，不含办卡充值。客数按结账单算，一张单一位。快到期的卡和欠款按今天算，不随所选时间变。' })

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
    <div v-else-if="!range" class="home-two items-start pt-2 min-[60rem]:grid-cols-[minmax(0,2fr)_minmax(0,1fr)]!">
      <HomeWidget title="本月实收"><FigureSkeleton large chart :rows="0" /></HomeWidget>
      <HomeWidget title="收款方式"><FigureSkeleton :rows="4" /></HomeWidget>
    </div>
    <ErrorGroup v-else class="pt-2">
      <div class="space-y-20">
        <ReportRevenue v-model:months="months" :range="range" :today="today" />
        <!-- 两栏各自往下排：一边短了下一块就接上来，不留半屏空白。 -->
        <div class="home-two items-start">
          <div class="min-w-0 space-y-20"><ReportItems :range="range" /><ReportCards :range="range" /></div>
          <div class="min-w-0 space-y-20"><ReportSources :range="range" /><ReportExpiring v-if="can('customer.view')" /><ReportGroupbuy :until="range.to" :today="today" /><ReportDebts :today="today" /></div>
        </div>
      </div>
    </ErrorGroup>
  </div>
</template>
