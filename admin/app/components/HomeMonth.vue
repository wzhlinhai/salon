<script setup lang="ts">
import { NuxtLink } from '#components'
import { MONEY_KIND_LABELS, moneyByKind } from '~/utils/colorDay'
import type { ShopFigures } from '~/composables/useShopFigures'

// 本月：实收柱图（每日 / 近 12 个月）、项目收入构成、新客来源、本月经营和员工业绩。
const props = defineProps<{ date: string, figures: ShopFigures }>()
const { can } = useMe()
const { kinds: itemKinds } = useItemKinds()
const f = props.figures

type Span = 'day' | 'month'
const span = ref<Span>('day')
const at = ref<string | null>(null)
watch(span, (value) => {
  at.value = null
  if (value === 'month') void f.loadMonths()
})

const month = computed(() => props.date.slice(0, 7))
const byDay = computed(() => new Map(f.days.value.map(row => [row.period, row])))
const byMonth = computed(() => new Map(f.months.value.map(row => [row.period, row])))
const revenue = (row?: { service_revenue: string }) => Number(row?.service_revenue ?? 0)
const monthName = (key: string) => `${key.slice(0, 4) === month.value.slice(0, 4) ? '' : `${key.slice(0, 4)} 年 `}${Number(key.slice(5))} 月`

const bars = computed(() => {
  if (span.value === 'month') {
    return Array.from({ length: 12 }, (_, i) => {
      const key = addMonths(month.value, i - 11)
      return { key, label: `${Number(key.slice(5))}月`, value: Math.max(0, revenue(byMonth.value.get(key))), title: `${monthName(key)}实收 ${yuan(revenue(byMonth.value.get(key)))}`, current: key === month.value }
    })
  }
  const last = Number(addDays(`${addMonths(month.value, 1)}-01`, -1).slice(8))
  return Array.from({ length: last }, (_, i) => {
    const key = `${month.value}-${String(i + 1).padStart(2, '0')}`
    return { key, label: String(i + 1), value: Math.max(0, revenue(byDay.value.get(key))), title: `${shortDate(key)}实收 ${yuan(revenue(byDay.value.get(key)))}`, current: key === props.date, future: key > props.date }
  })
})

const title = computed(() => {
  if (!at.value) return '本月实收'
  return span.value === 'day' ? shortDate(at.value) : monthName(at.value)
})
const amount = computed(() => at.value ? revenue((span.value === 'day' ? byDay : byMonth).value.get(at.value)) : revenue(f.month.value ?? undefined))
const against = computed(() => {
  if (at.value) return at.value === props.date || at.value === month.value ? '截至目前' : span.value === 'day' ? `${weekdayOf(at.value)}全天` : '全月'
  const gap = revenue(f.month.value ?? undefined) - revenue(f.lastMonth.value ?? undefined)
  return f.lastMonth.value ? `较上月同期${gap >= 0 ? '多' : '少'} ${yuan(Math.abs(gap))}` : ''
})

const kinds = computed(() => moneyByKind(f.items.value, itemKinds.value).toSorted((a, b) => b.value - a.value))
const sources = computed(() => f.sources.value.filter(row => row.new_customers).toSorted((a, b) => b.new_customers - a.new_customers))
const people = computed(() => f.staff.value.filter(row => row.staff && Number(row.item_performance) > 0).toSorted((a, b) => Number(b.item_performance) - Number(a.item_performance)))
const top = computed(() => Number(people.value[0]?.item_performance ?? 0))

const facts = computed(() => {
  const now = f.month.value
  if (!now) return []
  const past = f.lastMonth.value
  const sum = (...values: string[]) => values.reduce((total, value) => total + Number(value), 0)
  return [
    { label: '客数', value: `${formatGuest(now.guest_total)} 位`, past: past && `上月同期 ${formatGuest(past.guest_total)}` },
    { label: '新客', value: f.newGuests.value && `${f.newGuests.value.now} 位`, past: f.newGuests.value?.before != null && `上月同期 ${f.newGuests.value.before}` },
    { label: '办卡充值', value: yuan(now.sales_revenue), past: past && `上月同期 ${yuan(past.sales_revenue)}` },
    { label: '卡金消费', value: yuan(sum(now.card_principal, now.card_bonus)) },
    { label: '撤单', value: `${now.void_count} 单` },
    { label: '储值余额', value: f.stored.value && yuan(sum(f.stored.value.closing_principal, f.stored.value.closing_bonus)), to: '/reports/card-balances' },
    { label: '顾客欠款', value: f.debts.value && yuan(f.debts.value.amount), past: f.debts.value?.count ? `${f.debts.value.count} 位` : '', to: '/reports/debts' }
  ].filter(row => row.value)
})
</script>

<template>
  <div class="grid gap-21">
    <HomeWidget v-if="f.month.value" :title="title" large data-testid="home-month">
      <template #aside>
        <span class="flex gap-4" role="group" aria-label="统计周期">
          <button v-for="[key, label] in ([['day', '每日'], ['month', '近 12 个月']] as const)" :key="key" type="button" class="tap-area hover:text-default" :class="span === key && 'text-default'" :aria-pressed="span === key" @click="span = key">{{ label }}</button>
        </span>
      </template>
      <NuxtLink to="/reports/business" class="mt-1 block w-fit text-amount font-semibold tracking-tight tabular-nums">{{ yuan(amount) }}</NuxtLink>
      <p class="min-h-6 text-base text-dimmed tabular-nums">{{ against }}</p>
      <BarColumns v-model:at="at" :bars="bars" labels class="mt-6 h-65" />
    </HomeWidget>

    <div v-if="f.month.value" class="home-two">
      <div v-if="kinds.length || sources.length" class="grid content-start gap-12">
        <HomeWidget v-if="kinds.length" title="项目收入构成" large>
          <div class="mt-6 flex h-18 gap-0.75" aria-hidden="true"><i v-for="part in kinds" :key="part.kind" class="min-w-1 rounded-tick" :style="{ flex: `${part.value} 1 0`, background: `var(--color-${part.kind})` }" /></div>
          <ul class="mt-4 flex flex-wrap gap-x-8 gap-y-3 tabular-nums">
            <li v-for="part in kinds" :key="part.kind">
              <span class="flex items-center gap-1.5 text-meta text-dimmed"><i class="size-2 rounded-tick" :style="{ background: `var(--color-${part.kind})` }" aria-hidden="true" />{{ MONEY_KIND_LABELS[part.kind] }}</span>
              <b class="block text-base font-medium">{{ yuan(part.value) }}</b>
            </li>
          </ul>
        </HomeWidget>
        <HomeWidget v-if="sources.length" title="新客来源">
          <ul class="mt-2 text-base tabular-nums">
            <li v-for="row in sources" :key="row.source_id ?? ''" class="flex justify-between gap-4 border-b border-line py-3 last:border-0"><span class="text-muted">{{ row.source_name ?? '未填写' }}</span><b class="font-medium">{{ row.new_customers }} 位</b></li>
          </ul>
        </HomeWidget>
      </div>
      <HomeWidget title="本月经营" large>
        <ul class="mt-3 text-base tabular-nums">
          <li v-for="row in facts" :key="row.label" class="border-b border-line last:border-0">
            <component :is="row.to ? NuxtLink : 'div'" :to="row.to" class="flex items-baseline gap-4 py-3">
              <span class="text-muted">{{ row.label }}</span>
              <small v-if="row.past" class="ms-auto text-meta text-dimmed">{{ row.past }}</small>
              <b class="font-medium" :class="row.past ? 'min-w-24 text-end' : 'ms-auto'">{{ row.value }}</b>
            </component>
          </li>
        </ul>
      </HomeWidget>
    </div>

    <HomeWidget v-if="can('performance.view') && people.length" title="员工业绩" large to="/reports/staff" link-label="本月明细" data-testid="home-team">
      <ul class="mt-4 tabular-nums">
        <li v-for="row in people" :key="row.staff!.id" class="team">
          <StaffFace :name="row.staff!.name" class="face size-13 rounded-photo text-lead" />
          <strong class="truncate text-base font-medium">{{ row.staff!.name }}</strong>
          <span class="track" aria-hidden="true"><i class="block h-2.5 min-w-1 rounded-tick bg-bar" :style="{ width: `${Number(row.item_performance) / top * 100}%` }" /></span>
          <b class="text-end text-base font-medium">{{ yuan(row.item_performance) }}</b>
          <span class="guests text-end text-meta text-dimmed">{{ formatGuest(row.guest_total) }} 位，指定 {{ formatGuest(row.guest_designated) }}</span>
          <span class="earned text-end text-meta text-dimmed">提成 {{ yuan(row.commission_total) }}</span>
        </li>
      </ul>
      <p class="mt-3 text-meta text-dimmed">提成含阶梯提成，月末确定。</p>
    </HomeWidget>
  </div>
</template>

<style scoped>
.team { display: grid; grid-template-columns: 52px 130px minmax(0, 1fr) 110px 150px 120px; align-items: center; gap: 4px 18px; padding: 10px 0; }
@media (width < 60rem) {
  .team { grid-template-columns: 52px minmax(0, 1fr) auto; }
  .face { grid-row: span 2; }
  .track { display: none; }
  .guests { grid-column: 2; text-align: start; }
}
</style>
