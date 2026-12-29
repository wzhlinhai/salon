<script setup lang="ts">
import type { components } from '~/utils/api'
import type { ShopFigures } from '~/composables/useShopFigures'

// 今天实收：一个大数、近一个月每天的柱子，右上角在每日和收款方式之间切换；最下面一行是本月实收。移到哪天看哪天。
const props = defineProps<{ date: string, totals: components['schemas']['BusinessReportRow'] | null, figures: ShopFigures, now: number, failed: string }>()
const emit = defineEmits<{ retry: [] }>()

// 今天的、每日的、本月的一起没读到时只写一条，重试一起读。
function retry() {
  emit('retry')
  if (props.figures.failed.value || props.figures.monthFailed.value) void props.figures.load()
}

const at = ref<string | null>(null)
const methods = ref(false)
const byDay = computed(() => new Map(props.figures.days.value.map(row => [row.period, row])))
const revenue = (day: string) => Number(day === props.date && props.totals ? props.totals.service_revenue : byDay.value.get(day)?.service_revenue ?? 0)

const bars = computed(() => Array.from({ length: 31 }, (_, i) => {
  const day = addDays(props.date, i - 30)
  const unread = day === props.date && !props.totals && !byDay.value.has(day)
  return { key: day, label: String(Number(day.slice(8))), value: Math.max(0, revenue(day)), title: unread ? `${shortDate(day)}实收加载失败` : `${shortDate(day)}实收 ${yuan(revenue(day))}`, current: day === props.date }
}))
const shown = computed(() => at.value && at.value !== props.date ? at.value : null)
const guests = computed(() => Number(props.totals?.guest_total ?? 0))
const lastWeek = computed(() => addDays(props.date, -7))
const pays = computed(() => [...(props.totals?.on_site ?? []), ...(props.totals?.non_site ?? [])].filter(row => Number(row.amount)))
</script>

<template>
  <HomeWidget :title="shown ? `${shortDate(shown)}实收` : '今天实收'">
    <template v-if="totals" #aside>
      <span class="flex gap-4" role="group" aria-label="今天实收的看法">
        <button v-for="[value, label] in ([[false, '每日'], [true, '收款方式']] as const)" :key="label" type="button" class="tap-area hover:text-default" :class="methods === value && 'font-medium text-default'" :aria-pressed="methods === value" @click="methods = value">{{ label }}</button>
      </span>
    </template>
    <!-- 没读到和真的收了 0 元分开写：不拿 ¥0.00 顶着。 -->
    <LoadError v-if="!shown && !totals && failed" class="mt-1" whole title="今天实收加载失败" :hint="failed" data-testid="home-money-error" @retry="retry" />
    <FigureSkeleton v-else-if="!shown && !totals" large :rows="0" />
    <template v-else>
      <NuxtLink to="/reports" class="mt-1 block w-fit text-amount font-semibold tracking-tight tabular-nums" data-testid="home-today"><MoneyText :value="shown ? revenue(shown) : totals?.service_revenue" /></NuxtLink>
      <p class="text-base text-dimmed tabular-nums">
        <template v-if="shown">{{ weekdayOf(shown) }}全天，{{ formatGuest(byDay.get(shown)?.guest_total ?? 0) }} 位</template>
        <template v-else>{{ guests ? `已结 ${formatGuest(guests)} 位` : '暂无结账' }}<template v-if="figures.days.value.length">，上{{ weekdayOf(lastWeek) }}全天 {{ yuan(revenue(lastWeek)) }}</template></template>
      </p>
    </template>
    <ul v-if="methods && totals" class="mt-5 text-base tabular-nums" data-testid="home-methods">
      <li v-for="row in pays" :key="row.method" class="flex justify-between gap-4 py-2"><span class="text-dimmed">{{ row.label }}</span>{{ yuanFixed(row.amount) }}</li>
      <li class="flex justify-between gap-4 py-2"><span class="text-dimmed">办卡充值（不含在实收内）</span>{{ yuanFixed(totals?.sales_revenue) }}</li>
    </ul>
    <template v-else-if="figures.days.value.length">
      <BarColumns v-model:at="at" :bars="bars" class="mt-5 h-44" />
      <p class="mt-2 flex justify-between pe-10 text-meta text-dimmed tabular-nums"><span>{{ shortDate(bars[0]!.key) }}</span><span>今天截至 {{ storeTime(now) }}</span></p>
    </template>
    <LoadError v-else-if="totals && figures.failed.value" class="mt-5" title="每日实收加载失败" :hint="figures.failed.value" @retry="figures.load()" />
    <HomeMonth v-if="totals || !failed" :figures="figures" />
  </HomeWidget>
</template>
