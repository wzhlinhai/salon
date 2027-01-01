<script setup lang="ts">
import type { components } from '~/utils/api'
import type { ShopFigures } from '~/composables/useShopFigures'

// 近一个月每天的实收：移到哪天，上面一行写哪天，平时写今天；右上角换成今天各种收款方式各收了多少。今天和本月的合计在页面顶上的数字条里。
const props = defineProps<{ date: string, totals: components['schemas']['BusinessReportRow'] | null, figures: ShopFigures, now: number, failed: string }>()
const emit = defineEmits<{ retry: [] }>()

// 今天的、每日的、本月的一起没读到时只写一条，重试一起读。
function retry() {
  emit('retry')
  if (props.figures.failed.value || props.figures.monthFailed.value) void props.figures.load()
}

const at = ref<string | null>(null)
const view = ref<'days' | 'methods'>('days')
const methods = computed(() => view.value === 'methods')
const byDay = computed(() => new Map(props.figures.days.value.map(row => [row.period, row])))
const revenue = (day: string) => Number(day === props.date && props.totals ? props.totals.service_revenue : byDay.value.get(day)?.service_revenue ?? 0)

const bars = computed(() => Array.from({ length: 31 }, (_, i) => {
  const day = addDays(props.date, i - 30)
  const unread = day === props.date && !props.totals && !byDay.value.has(day)
  return { key: day, label: String(Number(day.slice(8))), value: Math.max(0, revenue(day)), title: unread ? `${shortDate(day)}实收加载失败` : `${shortDate(day)}实收 ${yuan(revenue(day))}`, current: day === props.date }
}))
const picked = computed(() => at.value ?? props.date)
const guestsOf = (day: string) => Number((day === props.date ? props.totals : byDay.value.get(day))?.guest_total ?? 0)
const pays = computed(() => [...(props.totals?.on_site ?? []), ...(props.totals?.non_site ?? [])].filter(row => Number(row.amount)))
</script>

<template>
  <BoxSection :title="methods ? '今天收款方式' : '近一个月实收'" data-testid="home-money">
    <template v-if="totals" #aside>
      <ViewTabs v-model="view" track small label="实收的看法" :items="[{ key: 'days', label: '每日' }, { key: 'methods', label: '收款方式' }]" />
    </template>
    <!-- 没读到和真的收了 0 元分开写：不拿 ¥0.00 顶着。 -->
    <LoadError v-if="!totals && failed" whole title="今天实收加载失败" :hint="failed" data-testid="home-money-error" @retry="retry" />
    <FigureSkeleton v-else-if="!totals" chart bare :rows="0" />
    <p v-else-if="!methods" class="flex flex-wrap items-baseline gap-x-3 text-sm text-muted tabular-nums" data-testid="home-day">
      <span>{{ shortDate(picked) }} {{ weekdayOf(picked) }}</span><b class="text-figure font-semibold text-default">{{ yuan(revenue(picked)) }}</b><span v-if="guestsOf(picked)">{{ formatGuest(guestsOf(picked)) }} 位</span>
    </p>
    <ul v-if="methods && totals" class="-my-2 text-base tabular-nums" data-testid="home-methods">
      <li v-for="row in pays" :key="row.method" class="flex justify-between gap-4 py-2.5"><span class="text-dimmed">{{ row.label }}</span>{{ yuanFixed(row.amount) }}</li>
      <li class="flex justify-between gap-4 py-2.5"><span class="text-dimmed">办卡充值（不含在实收内）</span>{{ yuanFixed(totals?.sales_revenue) }}</li>
    </ul>
    <template v-else-if="figures.days.value.length">
      <BarColumns v-model:at="at" :bars="bars" class="mt-5 h-44" />
      <p class="mt-2 flex justify-between pe-10 text-meta text-dimmed tabular-nums"><span>{{ shortDate(bars[0]!.key) }}</span><span>今天截至 {{ storeTime(now) }}</span></p>
    </template>
    <LoadError v-else-if="totals && figures.failed.value" class="mt-5" title="每日实收加载失败" :hint="figures.failed.value" @retry="figures.load()" />
    <LoadError v-if="totals && figures.monthFailed.value" class="mt-5" title="本月实收加载失败" :hint="figures.monthFailed.value" data-testid="home-month-unread" @retry="figures.load()" />
  </BoxSection>
</template>
