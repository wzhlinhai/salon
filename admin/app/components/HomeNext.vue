<script setup lang="ts">
import type { StoreDay } from '~/composables/useStoreDay'
import type { components } from '~/utils/api'
import { staffItems } from '~/utils/colorDay'
import { servingText } from '~/utils/staffFloor'

// 首页的「接下来」：一条竖着的时间线，只回答接下来两个小时。
// 行首是项目色块：正在做的填实，还没开始的只描边；看不到做什么项目的（占位、没有开单权限时的散客）退回圆点。
// 做完的收成一行，现在一条墨线，两小时以后的也收成一行。
// 传 staffId 时只列这个人的（个人首页），不写做的人。
const props = defineProps<{ staffId?: string, day: StoreDay, openOrders: components['schemas']['Order'][] }>()

type Appointment = components['schemas']['Appointment']

const api = useApi()
const { can } = useMe()
const WINDOW = 2 * 60 * 60_000
const { entries, walkIns, overviews, totals, loaded, failed, now, load } = props.day

// 每位顾客最近一次写了配方的服务，一次打开只取一回。
const formulas = ref<Record<string, { date: string, item: string, formula: string } | null>>({})

// 正在取的顾客，下一分钟的刷新不再重发；取失败的不记，下一分钟再试。
const fetching = new Set<string>()

async function loadFormulas() {
  if (!can('customer.view')) return
  const ids = rows.value.filter(row => row.near && row.customerId && !(row.customerId in formulas.value) && !fetching.has(row.customerId)).map(row => row.customerId!)
  await Promise.all([...new Set(ids)].map(async (id) => {
    fetching.add(id)
    const { data } = await api.POST('/api/ops/list_service_history', { body: { customer_id: id, limit: 10 } })
    fetching.delete(id)
    if (!data) return
    const hit = data.items.find(item => item.record?.formula)
    formulas.value[id] = hit ? { date: hit.business_date, item: hit.item.name, formula: hit.record!.formula! } : null
  }))
}

function clock(value: string | number) {
  return storeTime(value)
}

function monthDay(date: string) {
  const [, month, day] = date.split('-').map(Number)
  return `${month}/${day}`
}

interface Row {
  key: string
  at: number
  iso: string
  time: string
  title: string
  items: string
  itemIds: string[]
  // serving 填实，late 黄签，hold 私约占位。
  state: 'serving' | 'late' | 'waiting' | 'hold'
  tag: string
  // 撞单：会晚几分、撞的是哪一条；只有到店开的单有。
  clash?: string
  // 谁做、到几点（设计审查 P1-13）：正在做的写「阿杰做到 15:50 · 还要 50 分钟」，等着的写「约了阿杰」；自己的首页不写人。
  byline: string
  customerId: string | null
  note: string
  // 正在做的和接下来最先到的几位：去取上次的配方。
  near: boolean
}

// 正在做的这一行：谁做、做到几点、还要多久；过了预计结束写超出几分钟（说法在 utils/staffFloor.ts，和收银进行中列表同一句）。
function serving(who: string, endsAt: string) {
  return servingText(props.staffId ? '' : who, endsAt, now.value)
}

// 开了单的照单上归这个人的项目写（中途可能加过、换过）；读不到单时返回 null。
function orderItems(orderId: string | null, staffId: string) {
  const order = props.openOrders.find(row => row.id === orderId)
  const items = order && staffItems(order, staffId)
  return items?.length ? items.map(item => ({ item_id: item.item_id, name: item.item_name })) : null
}

function appointmentRow(entry: Appointment): Row {
  const items = orderItems(entry.order_id, entry.staff.id) ?? entry.items
  const base = {
    key: entry.id,
    at: new Date(entry.starts_at).getTime(),
    iso: entry.starts_at,
    time: clock(entry.starts_at),
    items: items.map(item => item.name).join(' · '),
    itemIds: items.map(item => item.item_id),
    customerId: entry.customer?.id ?? null,
    note: entry.note ?? '',
    byline: props.staffId ? '' : `约了${entry.staff.name}`,
    tag: '',
    near: false
  }
  if (entry.kind === 'block') return { ...base, title: entry.note || '私约占位', note: '', customerId: null, state: 'hold', byline: props.staffId ? '' : `${entry.staff.name}占着` }
  const title = entry.customer?.name || UNNAMED_CUSTOMER
  if (entry.order_id) return { ...base, title, state: 'serving', byline: serving(entry.staff.name, entry.ends_at) }
  // 到点没来的口径在 utils/storeClock.ts，和预约页共用；多半不来了的已在 rows 里滤掉。
  const late = minutesLate(entry.starts_at, now.value)
  if (late) return { ...base, title, state: 'late', tag: `超时 ${late} 分钟未到店 · 需联系` }
  return { ...base, title, state: 'waiting', tag: entry.status === 'pending' ? '待确认' : '' }
}

const open = computed(() => entries.value.filter(entry => entry.status === 'pending' || entry.status === 'confirmed'))

const rows = computed<Row[]>(() => {
  const list = open.value
    .filter((entry) => {
      if (entry.order_id) return true
      return new Date(entry.starts_at).getTime() <= now.value + WINDOW && !probablyNotComing(entry.starts_at, now.value)
    })
    .map(appointmentRow)
  const byID = new Map(entries.value.map(entry => [entry.id, entry]))
  for (const walk of walkIns.value) {
    // 设计审查 P1-6：手上这单撞上后面的预约，和收银那一行写同一句「会晚 15 分（15:00 黄梓涵）」。
    const clash = lateText(walk.conflicts.map(c => ({
      startsAt: c.starts_at,
      until: walk.ends_at,
      // 看不到这位顾客时和收银一样写「顾客」：不是没留姓名，是这里看不到。
      who: c.kind === 'block' ? '私约' : byID.get(c.appointment_id)?.customer?.name || '顾客'
    })))
    const items = orderItems(walk.order_id, walk.staff.id) ?? []
    list.push({
      // 同一张单可能几个人做、中途加项分几段，一段一行。
      key: `walk-${walk.order_id}-${walk.staff.id}-${walk.starts_at}`,
      at: new Date(walk.starts_at).getTime(),
      iso: walk.starts_at,
      time: clock(walk.starts_at),
      // 单上认出了老顾客就写名字、取配方；没认出的才是散客。
      title: walk.customer ? walk.customer.name || UNNAMED_CUSTOMER : '散客',
      items: items.map(item => item.name).join(' · '),
      itemIds: items.map(item => item.item_id),
      state: 'serving',
      tag: '',
      clash,
      byline: serving(walk.staff.name, walk.ends_at),
      customerId: walk.customer?.id ?? null,
      note: '',
      near: false
    })
  }
  list.sort((a, b) => a.at - b.at)
  // 正在做的和还没到的头三位去取配方：做的人要照着调，等的人提前备料。
  let ahead = 0
  for (const row of list) {
    if (row.state === 'serving') row.near = true
    else if (row.state !== 'hold' && ahead < 3) {
      row.near = true
      ahead++
    }
  }
  return list
})

// 每次读到新数据，给新出现的顾客补取配方。
watch(entries, () => void loadFormulas(), { immediate: true })

// 现在这条线画在第一位还没开始的前面。
const nowIndex = computed(() => {
  const index = rows.value.findIndex(row => row.at > now.value)
  return index < 0 ? rows.value.length : index
})

// 能看报表的写今日做完几位（营业额页头已经写了），否则只数已完成的预约。
const done = computed(() => {
  if (totals.value) {
    const guests = Number(totals.value.guest_total)
    if (!guests) return ''
    return `做完 ${formatGuest(totals.value.guest_total)} 位`
  }
  const count = entries.value.filter(entry => entry.kind === 'appointment' && entry.status === 'completed').length
  return count ? `已完成 ${count} 个预约` : ''
})

// 两小时以后的也收成一行：还有几位，下一位几点、是谁。
const later = computed(() => {
  const rest = open.value
    .filter(entry => entry.kind === 'appointment' && !entry.order_id && new Date(entry.starts_at).getTime() > now.value + WINDOW)
    .sort((a, b) => a.starts_at.localeCompare(b.starts_at))
  const first = rest[0]
  if (!first) return ''
  return `还有 ${rest.length} 位 · ${clock(first.starts_at)} ${first.customer?.name || UNNAMED_CUSTOMER}`
})

// 第二行：正在做和快到的写上次的配方；其余写已结订单数、卡里还有多少。
function detail(row: Row) {
  if (!row.customerId) return ''
  const formula = row.near ? formulas.value[row.customerId] : null
  if (formula) return `上次 ${monthDay(formula.date)} ${formula.item}，配方 ${formula.formula}`
  const overview = overviews.value[row.customerId]
  if (!overview) return ''
  const balance = Number(overview.stored_balance) > 0 ? ` · 卡余 ${yuan(overview.stored_balance)}` : ''
  return `${settledOrderCount(overview)}${balance}`
}

const timelineTitle = computed(() => props.staffId ? '今日服务' : '今日门店进度')
const empty = computed(() => loaded.value && !rows.value.length && !done.value && !later.value)
</script>

<template>
  <HomeWidget :title="timelineTitle" :to="can('booking.manage') ? '/bookings' : undefined" link-label="打开预约" data-testid="home-next">
    <LoadError v-if="failed" :title="`${timelineTitle}加载失败`" :hint="failed" @retry="load()" />
    <EmptyState v-else-if="empty" title="今天还没有预约或进行中的服务。">
      <UButton v-if="can('order.create')" to="/cashier" size="sm" color="neutral" variant="ghost" icon="i-lucide-plus">去开单</UButton>
      <UButton v-if="can('booking.manage')" to="/bookings" size="sm" color="neutral" variant="ghost" icon="i-lucide-calendar-plus">新建预约</UButton>
    </EmptyState>
    <ol v-else-if="loaded" class="next tabular-nums">
      <li v-if="done" class="row" data-testid="next-done">
        <span class="time">之前</span>
        <span class="rail"><i class="dot" aria-hidden="true" /></span>
        <NuxtLink v-if="totals" to="/reports/business" class="tap-area body inline-flex items-center text-sm text-muted hover:text-default">
          {{ done }}<UIcon name="i-lucide-chevron-right" class="size-4" aria-hidden="true" />
        </NuxtLink>
        <span v-else class="body text-sm text-muted">{{ done }}</span>
      </li>
      <template v-for="(row, index) in rows" :key="row.key">
        <li v-if="index === nowIndex" class="now">
          <span class="time"><span class="sr-only">现在 </span><time :datetime="new Date(now).toISOString()">{{ clock(now) }}</time></span>
          <i aria-hidden="true" />
        </li>
        <li class="row" data-testid="next-row" :data-state="row.state">
          <span class="time"><time :datetime="row.iso">{{ row.time }}</time></span>
          <span class="rail">
            <ItemMark v-if="row.itemIds.length" class="mark" :ids="row.itemIds" :hollow="row.state !== 'serving'" />
            <i v-else aria-hidden="true" class="dot" :class="row.state === 'serving' && 'dot-on'" />
          </span>
          <div class="body min-w-0">
            <p class="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 text-sm" :class="row.state === 'hold' && 'text-muted'">
              <span v-if="row.state === 'serving'" class="sr-only">服务中：</span>
              <span class="font-medium">{{ row.title }}</span>
              <span v-if="row.items">{{ row.items }}</span>
              <span v-if="row.tag" class="tag bg-tag-yellow">{{ row.tag }}</span>
              <span v-if="row.clash" class="tag max-w-full bg-tag-yellow" :title="row.clash"><span data-testid="clash" class="min-w-0 truncate">{{ row.clash }}</span></span>
              <!-- 没有第二行（散客、占位）时，谁做、到几点跟在名字后面，一位只占一行。 -->
              <span v-if="row.byline && !detail(row)" class="text-meta text-muted">{{ row.byline }}</span>
            </p>
            <p v-if="detail(row)" class="mt-1 flex flex-wrap gap-x-4 text-meta text-muted">
              <span>{{ detail(row) }}</span>
              <span v-if="row.byline">{{ row.byline }}</span>
            </p>
            <p v-if="row.note" class="said mt-1 text-sm text-toned">{{ row.note }}</p>
          </div>
        </li>
      </template>
      <li v-if="nowIndex === rows.length" class="now">
        <span class="time"><span class="sr-only">现在 </span><time :datetime="new Date(now).toISOString()">{{ clock(now) }}</time></span>
        <i aria-hidden="true" />
      </li>
      <!-- 只剩「之前」「之后」时，现在这条线下面明说两小时内是空的，并给轻量快捷入口，不让人对着一行「之前」猜。 -->
      <li v-if="!rows.length" class="row" data-testid="next-none">
        <span class="time" />
        <span class="rail"><i class="dot" aria-hidden="true" /></span>
        <div class="body flex flex-wrap items-center gap-x-3 gap-y-2">
          <!-- empty-state-exempt: 时间轴上的一行状态，左边还有时间和圆点，不是列表空了 -->
          <span class="text-sm text-muted">两小时内没有预约，也没有服务中的顾客</span>
          <span v-if="can('order.create') || can('booking.manage')" class="inline-flex flex-wrap items-center gap-2">
            <UButton v-if="can('order.create')" to="/cashier" size="xs" color="neutral" variant="ghost" icon="i-lucide-plus">去开单</UButton>
            <UButton v-if="can('booking.manage')" to="/bookings" size="xs" color="neutral" variant="ghost" icon="i-lucide-calendar-plus">新建预约</UButton>
          </span>
        </div>
      </li>
      <li v-if="later" class="row" data-testid="next-later">
        <span class="time">之后</span>
        <span class="rail"><i class="dot" aria-hidden="true" /></span>
        <span class="body text-sm text-muted">{{ later }}</span>
      </li>
    </ol>
  </HomeWidget>
</template>

<style scoped>
/* 时间 48、竖线 24、内容；竖线是每行中间一道 1px，点压在线上。 */
.row,
.now {
  display: grid;
  grid-template-columns: 48px 24px minmax(0, 1fr);
  column-gap: 8px;
}
.row {
  padding-bottom: 16px;
}
.time {
  padding-top: 2px;
  text-align: right;
  font-size: var(--text-meta);
  color: var(--ui-text-muted);
}
.rail {
  position: relative;
}
.rail::before {
  content: "";
  position: absolute;
  top: 0;
  bottom: -16px;
  left: 50%;
  width: 1px;
  background: var(--ui-border);
}
.row:last-child .rail::before {
  bottom: 0;
}
.dot {
  position: relative;
  display: block;
  width: 8px;
  height: 8px;
  margin: 8px auto 0;
  border-radius: 999px;
  background: var(--color-white);
  box-shadow: inset 0 0 0 1px var(--ui-border-accented);
}
.mark {
  position: relative;
  display: block;
  margin: 4px auto 0;
}
.dot-on {
  background: var(--color-ink);
  box-shadow: none;
}
.now {
  align-items: center;
  margin: -8px 0 8px;
}
.now .time {
  color: var(--color-ink);
  font-weight: 600;
}
.now i {
  grid-column: 2 / 4;
  height: 1px;
  background: var(--color-ink);
}
</style>
