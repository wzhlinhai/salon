<script setup lang="ts">
import type { StoreDay } from '~/composables/useStoreDay'
import type { DayBlock } from '~/utils/colorDay'

// 稍后到店：还没开单的预约和占位，按时间一人一行；第二行是要提前知道的（过敏、过点未到、待确认、上次配方、卡余额、备注）。
// 正在做的在上面的照片墙里。传 staffId 时只列本人的，不写谁做。
const props = defineProps<{ staffId?: string, day: StoreDay, blocks: DayBlock[], staffName: (id: string) => string }>()
const emit = defineEmits<{ pick: [block: DayBlock, el: HTMLElement] }>()

const LIMIT = 6
const api = useApi()
const { can } = useMe()
const { entries, overviews, overviewsFailed, totals, loaded, failed, load } = props.day

const notes = computed(() => new Map(entries.value.map(entry => [entry.id, entry.note ?? ''])))
const rows = computed(() => props.blocks
  .filter(block => ['late', 'waiting', 'pending', 'hold'].includes(block.state) && Date.parse(block.endsAt) > props.day.now.value)
  .sort((a, b) => a.start - b.start))
const shown = computed(() => rows.value.slice(0, LIMIT))
// 能看报表的在「今天实收」下面看已结几位，其余的人在这里看已完成几个预约。
const done = computed(() => totals.value ? 0 : entries.value.filter(entry => entry.kind === 'appointment' && entry.status === 'completed').length)

// 每位顾客最近一次写了配方的服务，一次打开只取一回；取失败的不记，下一分钟再试。
const formulas = ref<Record<string, { date: string, item: string, formula: string } | null>>({})
const fetching = new Set<string>()

watch(shown, async (list) => {
  if (!can('customer.view')) return
  const ids = new Set(list.map(row => row.customerId).filter((id): id is string => !!id && !(id in formulas.value) && !fetching.has(id)))
  await Promise.all([...ids].map(async (id) => {
    fetching.add(id)
    const { data } = await api.POST('/api/ops/list_service_history', { body: { customer_id: id, limit: 10 } })
    fetching.delete(id)
    if (!data) return
    const hit = data.items.find(item => item.record?.formula)
    formulas.value[id] = hit ? { date: hit.business_date, item: hit.item.name, formula: hit.record!.formula! } : null
  }))
}, { immediate: true })

function detail(row: DayBlock) {
  const out: string[] = []
  if (row.state === 'pending') out.push('待确认')
  const formula = row.customerId ? formulas.value[row.customerId] : null
  const overview = row.customerId ? overviews.value[row.customerId] : undefined
  if (formula) out.push(`上次 ${dayLabel(formula.date)} ${formula.item}，配方 ${formula.formula}`)
  else if (overview?.visit_count) out.push(settledOrderCount(overview))
  if (overview && Number(overview.stored_balance) > 0) out.push(`卡余额 ${yuan(overview.stored_balance)}`)
  const note = notes.value.get(row.key)
  if (note && note !== row.title) out.push(note)
  return out.join('，')
}

// 过敏排在最前：调染膏、备料之前就要看到。
const allergy = (row: DayBlock) => (overviews.value[row.customerId ?? '']?.customer.active_safety_labels ?? []).filter(label => label.kind === 'allergy').map(safetyLabelText).join('，')
const warning = (row: DayBlock) => [allergy(row), late(row)].filter(Boolean).join('，')
// 列着的顾客里有没读到资料的才写：看着像没有过敏记录。
const unread = computed(() => !!overviewsFailed.value && shown.value.some(row => row.customerId && !overviews.value[row.customerId]))

const late = (row: DayBlock) => row.state === 'late' ? lateCustomerText(minutesLate(row.startsAt, props.day.now.value)) : ''
const click = (row: DayBlock, event: MouseEvent) => emit('pick', row, event.currentTarget as HTMLElement)
</script>

<template>
  <BoxSection rows :title="staffId ? '我的预约' : '稍后到店'" data-testid="home-next">
    <template #aside><UButton to="/bookings" size="sm" color="neutral" variant="ghost">打开预约</UButton></template>
    <LoadError v-if="failed" class="mt-3" whole title="今日预约加载失败" :hint="failed" @retry="load()" />
    <ListSkeleton v-else-if="!loaded" :rows="3" />
    <EmptyState v-else-if="loaded && !rows.length" title="今日暂无待到店预约" />
    <LoadError v-if="loaded && !failed && unread" class="mt-3" title="顾客资料加载失败" hint="过敏等安全提醒未显示" data-testid="next-unread" @retry="load()" />
    <ul v-if="loaded && !failed && rows.length" class="-mx-3 tabular-nums">
      <li v-for="row in shown" :key="row.key" data-testid="next-row" :data-state="row.state">
        <component
          :is="row.appointmentId ? 'button' : 'div'"
          :type="row.appointmentId ? 'button' : undefined"
          class="line w-full rounded-card px-3 py-2.5 text-start text-base"
          :class="row.appointmentId && 'transition-colors hover:bg-row-hover'"
          :data-block="row.key"
          @click="row.appointmentId && click(row, $event)"
        >
          <time class="text-figure font-medium" :datetime="row.startsAt">{{ storeTime(row.startsAt) }}</time>
          <b class="truncate font-medium" :title="row.title">{{ row.title }}</b>
          <span class="min-w-0 truncate text-sm text-muted max-sm:col-start-2 max-sm:row-start-2">{{ row.state === 'hold' ? '占位' : row.items.join('、') }}</span>
          <span v-if="!staffId" class="text-end text-sm text-muted">{{ staffName(row.staffId) }}</span>
          <span v-if="warning(row) || detail(row)" class="col-start-2 col-end-[-1] text-meta text-muted">
            <span v-if="warning(row)" class="text-error">{{ warning(row) }}</span><template v-if="warning(row) && detail(row)">，</template>{{ detail(row) }}
          </span>
        </component>
      </li>
    </ul>
    <NuxtLink v-if="rows.length > LIMIT" to="/bookings" class="tap-area mt-2 inline-block text-meta text-dimmed tabular-nums hover:text-default" data-testid="next-later">还有 {{ rows.length - LIMIT }} 位</NuxtLink>
    <p v-if="done" class="mt-2 text-meta text-dimmed tabular-nums" data-testid="next-done">今日已完成 {{ done }} 个预约</p>
  </BoxSection>
</template>

<style scoped>
.line { display: grid; grid-template-columns: 56px 112px minmax(0, 1fr) auto; align-items: baseline; column-gap: 12px; row-gap: 2px; }
@media (width < 40rem) { .line { grid-template-columns: 56px minmax(0, 1fr) auto; } }
</style>
