<script setup lang="ts">
import type { components } from '~/utils/api'
import type { ReportRange } from '~/utils/report'

// 经营：顶上选一段时间，整页都看这一段。先是营业，再是项目和新客、卡和到期、欠款和团购；每区先说结论，对账用的大表都收着。
// 员工业绩和工资在员工页。快到期的卡和欠款看的是今天，不跟时间范围走。
definePageMeta({ permission: 'report.view', title: '经营', description: '实收是扣除折扣后顾客应付的金额，含卡余额、团购和挂账抵的部分，不含办卡充值。客数按结账单算，一张单一位。快到期的卡和欠款按今天算，不随所选时间变。' })

const route = useRoute()
const router = useRouter()
const { can } = useMe()
const { businessDate: today, error, load } = useStoreToday()
const range = ref<ReportRange>()
const newcomers = shallowRef<components['schemas']['CustomerSourceReport']['totals']>()
const months = ref(route.query.g === 'month')
const root = useTemplateRef<HTMLElement>('root')
useHashSection(root)

function fromQuery(): ReportRange | null {
  const { from, to } = route.query
  const asked: ReportRange = { granularity: 'day', from: String(from ?? ''), to: String(to ?? '') }
  return rangeProblem(asked, true) || asked.to > today.value ? null : asked
}

// 刚看过别的页面时营业日已经有了，先照它摆；重新读到的不是同一天、或没读到再改。
const first = today.value
if (first) range.value = fromQuery() ?? defaultRange('day', first)

async function start() {
  if (!await load()) {
    if (!today.value) range.value = undefined
  } else if (!range.value || today.value !== first) {
    range.value = fromQuery() ?? defaultRange('day', today.value)
  }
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
    <ReportRevenueSkeleton v-else-if="!range" class="pt-2" />
    <ErrorGroup v-else class="pt-2">
      <div class="space-y-6">
        <ReportRevenue v-model:months="months" :range="range" :today="today" :newcomers="newcomers" />
        <!-- 两列各排各的，框跟着内容高：左边项目和顾客，右边卡和团购。 -->
        <div class="grid items-start gap-6 min-[60rem]:grid-cols-2" data-columns>
          <div class="min-w-0 space-y-6">
            <ReportItems :range="range" />
            <ReportSources v-model:totals="newcomers" :range="range" />
            <ReportDebts :today="today" />
          </div>
          <div class="min-w-0 space-y-6">
            <ReportCards :range="range" />
            <ReportExpiring v-if="can('customer.view')" />
            <ReportGroupbuy :until="range.to" :today="today" />
          </div>
        </div>
      </div>
    </ErrorGroup>
  </div>
</template>
