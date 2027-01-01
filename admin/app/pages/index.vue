<script setup lang="ts">
import { colorDay, type DayBlock } from '~/utils/colorDay'
import { floorWall, onWall, withAbsent } from '~/utils/floorWall'
import type { components } from '~/utils/api'
import type { StripItem } from '~/components/FigureStrip.vue'

// 今天：能看报表的先看一条关键数字；照片墙说每位员工此刻在做什么、轮到谁，点开就地看顾客、派轮牌，点进去收款；往下是稍后到店和待处理、近一个月实收和回访。
// 管店、收银、派轮牌的人看全店；其余员工看自己的，钱的部分换成本人今天的业绩提成。有打卡权限的没打卡时最上面提醒一句。
definePageMeta({ title: '今天', canvas: true })

const route = useRoute()
const root = useTemplateRef<HTMLElement>('root')
useHashSection(root)
const router = useRouter()

const toast = useToast()
const api = useApi()
const { me, can } = useMe()

const wholeStore = computed(() => can('report.view') || can('payment.collect') || can('queue.operate'))

// 读不到营业日时「接下来」整块出不来：原地给「重试」（settingsError），别只弹一条提示留一片空白。
const { businessDate, error: settingsError, load: loadSettings, value: setting } = useStoreToday()
const attendanceGuard = useRequestGuard()
const { clockIn: todayClockIn, known: punchKnown, punching, punch, remember: rememberClockIn } = usePunch()
// 考勤没读出来时也要露出打卡按钮：读完（成功或失败）才决定。
const attendanceTried = ref(false)
// 照片墙、「稍后到店」看同一份今天。
const onlyStaff = () => wholeStore.value ? undefined : me.value?.staff.id
const day = useStoreDay(() => businessDate.value, onlyStaff)
const totals = computed(() => day.totals.value)
// 标题写营业日：过了零点还没收工，仍算前一天。
const titleDay = computed(() => businessDate.value || storeCalendarDay())

async function loadAttendance() {
  if (!can('attendance.clock') || !businessDate.value) return
  const current = attendanceGuard.next()
  const before = todayClockIn.value
  const { data, error } = await api.POST('/api/ops/list_my_attendance', { body: { month: businessDate.value.slice(0, 7) } })
  if (!current()) return
  attendanceTried.value = true
  if (!data) {
    punchError.value = errorText(error)
    return
  }
  const day = data.days.find(row => row.business_date === businessDate.value)
  // 请求期间在个人菜单里打过卡，就以那次打卡为准。
  if (todayClockIn.value !== before) return
  rememberClockIn(day?.clock_in ?? null)
}

// 打卡记录没读到弹一条提示；今天的安排也没读到时页面上已经写了，不再弹。
const punchError = ref('')
watch(() => !!punchError.value && (day.loaded.value || !can('booking.manage')), (alone) => {
  if (alone) toast.add({ title: punchError.value, color: 'error' })
})

// —— 店里现在 ——
const mine = computed(() => onlyStaff())
const orders = useDayOrders(() => businessDate.value, onlyStaff)
const floor = useStaffFloor()
// 队列名单很少变，进来和别处改了轮牌时读。
const queueRows = ref<components['schemas']['Queue'][]>([])
const queueGuard = useRequestGuard()
const keptQueues = useKept('queues', { queueRows })
const wallFloor = computed(() => withAbsent(floor.floor.value, queueRows.value))

async function loadQueues() {
  if (!can('queue.view')) return
  const current = queueGuard.next()
  const { data } = await api.POST('/api/ops/list_rotation_queues', { body: {} })
  if (!current()) return
  if (!data) return keptQueues.drop()
  queueRows.value = data.entries
  keptQueues.save()
}

const { kinds: itemKinds } = useItemKinds()

function minutesOf(value: string | undefined, fallback: number) {
  const [hour, minute] = (value ?? '').split(':').map(Number)
  return Number.isFinite(hour) ? (hour ?? 0) * 60 + (minute ?? 0) : fallback
}

const blocks = computed(() => {
  const hours = setting('business_hours') as components['schemas']['TimeRange'] | undefined
  const people = onWall(wallFloor.value).map(row => row.staff)
  return colorDay({
    day: businessDate.value,
    now: day.now.value,
    entries: day.entries.value,
    walkIns: day.walkIns.value,
    open: orders.open.value,
    settled: orders.settled.value,
    durations: orders.durations.value,
    kinds: itemKinds.value,
    staff: mine.value && me.value ? [{ id: mine.value, name: me.value.staff.name }] : [...people, ...orders.staff.list.value.filter(person => orders.settled.value.some(order => order.items.some(item => item.positions.some(position => position.staff_id === person.id))) && !people.some(row => row.id === person.id))],
    hours: { open: minutesOf(hours?.open, 600), close: minutesOf(hours?.close, 1320) },
    customerName: orders.customerName,
    unnamed: UNNAMED_CUSTOMER
  })
})

const all = computed(() => blocks.value.columns.flatMap(column => column.blocks))
const staffName = (id: string) => blocks.value.columns.find(column => column.staff.id === id)?.staff.name ?? orders.staff.name(id)

const people = computed(() => {
  const wall = floorWall({ floor: wallFloor.value, day: blocks.value, now: day.now.value, me: mine.value, customerName: orders.customerName })
  return mine.value ? wall.filter(person => person.id === mine.value || wallFloor.value) : wall
})
// 人多的店先放两排，其余展开。
const WALL = 16
const everyone = ref(false)
// 9 到 12 位：宽屏排成一整排，窄一些对半分两排，不让第二排只剩两三个。
const oneRow = computed(() => shownPeople.value.length > 8 && shownPeople.value.length <= 12)
const shownPeople = computed(() => everyone.value ? people.value : people.value.slice(0, WALL))

// 手上这单会撞上后面的预约：写在这位员工的照片上，和收银同一句。
const clashes = computed(() => {
  const out: Record<string, string> = {}
  for (const walk of day.walkIns.value) {
    const text = lateText(walk.conflicts.map(c => ({
      startsAt: c.starts_at,
      until: walk.ends_at,
      who: c.kind === 'block' ? '占位' : day.entries.value.find(entry => entry.id === c.appointment_id)?.customer?.name || '顾客'
    })))
    if (text) out[walk.staff.id] = text
  }
  return out
})

const queues = computed(() => wallFloor.value?.queues ?? [])
const noQueue = computed(() => can('queue.operate') && !!wallFloor.value && !queues.value.length)
const noStylist = computed(() => !!wallFloor.value && !people.value.length)

// 全店都空着：照片墙收成一行小头像，不拿一整面「空闲」压住下面的事。预约读完才算数，免得先收起再铺开。
const settledDay = computed(() => day.loaded.value || !can('booking.manage'))
const quiet = computed(() => !mine.value && settledDay.value && people.value.length > 1 && people.value.every(person => person.idle))
// 还没来的几种状态。
const LATER = ['late', 'waiting', 'pending', 'hold']
// 稍后也没有预约：近一个月的走势提到最前。
const moneyFirst = computed(() => quiet.value && !all.value.some(block => LATER.includes(block.state) && Date.parse(block.endsAt) > day.now.value))
const pageFailed = computed(() => settingsError.value || day.failed.value)

const figures = useShopFigures(() => businessDate.value)
const moneyShown = computed(() => can('report.view') && !!businessDate.value)
// 顶上的数字条：今天和本月收了多少、来了几位、还有几位要来。今天的合计没读到时不画，由「近一个月实收」那块写加载失败。
const strip = computed<StripItem[] | undefined>(() => {
  const t = totals.value
  if (!t) return undefined
  const ago = addDays(businessDate.value, -7)
  const before = figures.days.value.find(row => row.period === ago)
  const now = figures.month.value
  const past = figures.lastMonth.value
  const gap = now && past ? Number(now.service_revenue) - Number(past.service_revenue) : null
  const coming = all.value.filter(block => LATER.includes(block.state) && Date.parse(block.endsAt) > day.now.value).sort((a, b) => a.start - b.start)
  return [
    { key: 'today', label: '今天实收', money: t.service_revenue, to: '/reports', note: !zeroText(t.sales_revenue) ? `另有办卡充值 ${yuan(t.sales_revenue)}` : before && Number(before.service_revenue) ? `上${weekdayOf(ago)}全天 ${yuan(before.service_revenue)}` : '' },
    { key: 'guests', label: '已结顾客', text: Number(t.guest_total) ? formatGuest(t.guest_total) : '0', unit: '位' },
    ...(can('booking.manage') ? [{ key: 'coming', label: '稍后到店', text: day.loaded.value ? String(coming.length) : undefined, unit: '位', note: day.failed.value && !day.loaded.value ? '加载失败' : coming[0] ? `最早 ${storeTime(coming[0].startsAt)}` : '' }] : []),
    { key: 'month', label: '本月实收', money: now?.service_revenue, to: '/reports', note: figures.monthFailed.value ? '加载失败' : gap === null ? '' : gap ? `较上月同期${gap > 0 ? '多' : '少'} ${yuan(Math.abs(gap))}` : '和上月同期持平' }
  ]
})
const moneyProps = computed(() => ({ date: businessDate.value, totals: totals.value, figures, now: day.now.value, failed: day.totalsFailed.value }))

// 单、预约、在岗一起重读：钟每走一分钟、AI 改了东西、收了款都来一次。
async function refresh() {
  if (!businessDate.value) return
  await Promise.all([can('booking.manage') || can('order.create') ? orders.load() : null, floor.load()])
}

watch([businessDate, day.now], () => void refresh(), { immediate: true })
onDataChanged(['orders', 'appointments', 'rotation'], () => {
  void day.load()
  void refresh()
  void loadQueues()
  void figures.load()
})

// —— 一位客人 ——
// 点开的写进网址，返回键就是放回去。
const picked = shallowRef<DayBlock | null>(null)
const pickedKey = ref('')
const pickedFrom = shallowRef<DOMRect | null>(null)
// 关上以后焦点回到点开它的那张照片或那一行。
let opener: HTMLElement | null = null
let pushed = false
// 刚放回去的那位：网址要过一会儿才退回来，这中间页面刷新了也别照旧网址又打开。
let closed = ''
// 网址还没退回来时又点开的那一下：退回来再打开，不然会被当成已经开着，或被这次后退带走。
let reopen: (() => void) | null = null
// 单子正在提交结账时，先不让关。
const paying = ref(false)

function openBlock(block: DayBlock, el: HTMLElement) {
  if (closed) {
    reopen = () => openBlock(block, el)
    return
  }
  pickedKey.value = block.key
  opener = el.closest('button') ?? el
  pickedFrom.value = el.getBoundingClientRect()
  const to = { query: { ...route.query, order: block.orderId ?? undefined, appointment: block.orderId ? undefined : block.appointmentId ?? undefined } }
  // 从一位直接换到另一位只换网址，返回键仍是放回去，不用一位一位往回退。
  if (picked.value) return void router.replace(to)
  pushed = true
  void router.push(to)
}

// 网址里要看的那位；重读时那一块暂时不在了（正在结账、刚被合并）就留着手上这份，不把填了一半的收款关掉。
watch([() => route.query.order, () => route.query.appointment, blocks, pickedKey], ([order, appointment]) => {
  if (closed && closed === (order || appointment)) return
  closed = ''
  const open = reopen
  reopen = null
  if (!order && !appointment) {
    picked.value = null
    open?.()
    return
  }
  const hits = all.value.filter(block => order ? block.orderId === order : block.appointmentId === appointment)
  picked.value = hits.find(block => block.key === pickedKey.value) ?? hits[0] ?? picked.value
}, { immediate: true })

async function closeStage() {
  closed = String(route.query.order || route.query.appointment || '')
  if (pushed) router.back()
  else await router.replace({ query: { ...route.query, order: undefined, appointment: undefined } })
  pushed = false
  picked.value = null
  await nextTick()
  opener?.focus({ preventScroll: true })
}

const { receipt, show: showReceipt, close: closeReceipt } = useReceipt()

async function onCheckedOut(checkoutID: string | null | undefined) {
  await closeStage()
  void day.load()
  void figures.load()
  await refresh()
  if (checkoutID) await showReceipt(checkoutID)
}

usePageContext(() => ({ page: '今天', date: businessDate.value || undefined }))

async function retrySettings() {
  await loadSettings()
  await loadAttendance()
}

onMounted(retrySettings)
onMounted(loadQueues)
</script>

<template>
  <div ref="root" class="w-full">
    <div class="px-(--gutter) pt-4 pb-16 sm:pt-6" :inert="!!picked">
      <header class="mb-6 flex min-h-8 flex-wrap items-center gap-x-3 gap-y-2">
        <div class="flex flex-wrap items-baseline gap-x-3">
          <h1 data-testid="home-greeting" class="text-title font-semibold whitespace-nowrap">{{ shortDate(titleDay) }}<span class="ms-2.5 text-base font-normal text-dimmed">{{ weekdayOf(titleDay) }}</span></h1>
          <!-- 看全店的人在个人菜单里看自己几点打的卡，这里留给今天的生意。 -->
          <span v-if="!wholeStore && todayClockIn" class="text-meta text-dimmed tabular-nums" data-testid="home-punch-time">已打卡 {{ clockTime(todayClockIn) }}</span>
        </div>
        <div class="ms-auto flex flex-wrap items-center gap-2 whitespace-nowrap">
          <UButton v-if="can('attendance.clock') && (punchKnown || attendanceTried) && !todayClockIn" data-testid="home-punch" color="neutral" variant="ghost" :loading="punching" @click="punch">上班打卡</UButton>
          <UButton v-if="can('booking.manage')" :to="{ path: '/bookings', query: { open: 'new' } }" color="neutral" variant="ghost">新建预约</UButton>
          <PrimaryAction>
            <UButton v-if="can('order.create')" :to="{ path: '/cashier', query: { open: 'walkin' } }" data-testid="walk-in">开单</UButton>
          </PrimaryAction>
        </div>
      </header>

      <ErrorGroup>
        <LoadError v-if="pageFailed" class="mb-8" whole title="今日安排加载失败" :hint="pageFailed" @retry="settingsError ? retrySettings() : day.load()" />

        <FigureStrip v-if="moneyShown && (totals || !day.totalsFailed.value)" :items="strip" class="mb-6" data-testid="home-strip" />

        <!-- 都空着时和别的块一样装进框里；平时照片墙自己就是一面，不再加框。 -->
        <section v-if="people.length || !pageFailed" aria-label="店里现在" data-testid="home-floor" :data-quiet="quiet || undefined" class="mb-6" :class="quiet && 'rounded-card border border-fill-hover'">
          <header v-if="quiet" class="flex min-h-12 items-center gap-x-4 border-b border-line px-5 py-1.5">
            <h2 class="text-base font-semibold tabular-nums">{{ people.length }} 人空闲</h2>
            <p v-if="noQueue" class="ms-auto flex items-center gap-3 text-meta text-dimmed" data-testid="home-rotation-hint">轮牌未开启<UButton to="/settings/rotation" size="sm" color="neutral" variant="ghost">设置轮牌</UButton></p>
          </header>
          <LoadError v-if="!people.length && floor.failed.value" whole title="员工状态加载失败" :hint="floor.failed.value" @retry="floor.load()" />
          <div v-else-if="!people.length && !noStylist" class="wall" role="status" aria-label="加载中">
            <div v-for="i in 8" :key="i" class="animate-pulse motion-reduce:animate-none"><div class="mb-2.5 aspect-4/5 rounded-photo bg-fill" /><div class="mb-2 h-4 w-3/5 rounded-md bg-fill" /><div class="h-3 w-4/5 rounded-md bg-fill" /></div>
          </div>
          <EmptyState v-else-if="noStylist" title="未设置员工岗位">
            <UButton v-if="can('staff.manage')" to="/staff" color="neutral" variant="ghost">设置岗位</UButton>
          </EmptyState>
          <ul v-else class="wall" :class="[oneRow && 'crew', quiet && 'quiet px-5 pt-4 pb-2']" :style="{ '--all': shownPeople.length, '--half': Math.ceil(shownPeople.length / 2) }">
            <StaffTile v-for="person in shownPeople" :key="person.id" :person="person" :me="person.id === mine" :clash="clashes[person.id]" :queues="queues" :orders="orders" :small="quiet" @pick="openBlock" @turned="refresh" />
          </ul>
          <!-- 展开员工和接客记录并在一行；没有轮牌时只剩前一个。 -->
          <RotationLog v-if="people.length" :class="quiet ? 'px-5 not-empty:pb-4' : 'mt-5'" :queues="queues" :orders="orders">
            <ShowAll v-model="everyone" :total="people.length" :short="WALL" unit="位" data-testid="wall-toggle" class="mt-0!" />
          </RotationLog>
          <p v-if="noQueue && !quiet" class="mt-5 flex items-center gap-3 text-sm text-dimmed" data-testid="home-rotation-hint">轮牌未开启<UButton to="/settings/rotation" size="sm" color="neutral" variant="ghost">设置轮牌</UButton></p>
        </section>

        <!-- 闲时：左边实收和走势，右边把待处理、稍后到店、回访叠成一栏，空着的各只占两行，一屏看完。 -->
        <div v-if="moneyFirst && moneyShown" class="home-two">
          <HomeMoney v-bind="moneyProps" @retry="day.load()" />
          <div class="min-w-0 space-y-6">
            <HomeInbox />
            <HomeNext v-if="can('booking.manage')" :day="day" :blocks="all" :staff-name="staffName" @pick="openBlock" />
            <HomeRevisits v-if="can('customer.view')" :date="businessDate" />
          </div>
        </div>
        <div v-else class="home-two rows">
          <!-- 左边是人（稍后到店、回访），右边是事和钱：待处理空着时，今天实收自己升到首屏。两栏各排各的，不留空格子。 -->
          <div v-if="businessDate && (can('booking.manage') || can('customer.view'))" class="column">
            <HomeNext v-if="can('booking.manage')" :staff-id="mine" :day="day" :blocks="all" :staff-name="staffName" @pick="openBlock" />
            <HomeRevisits v-if="can('customer.view')" class="last" :date="businessDate" />
          </div>
          <div class="column">
            <HomeInbox />
            <HomeMoney v-if="moneyShown" v-bind="moneyProps" @retry="day.load()" />
            <HomeMyDay v-else-if="!wholeStore && can('performance.view') && me && businessDate" :date="businessDate" :staff-id="me.staff.id" />
          </div>
        </div>
      </ErrorGroup>
    </div>

    <CustomerStage
      v-if="picked && businessDate"
      :key="picked.orderId ?? picked.key"
      v-model:busy="paying"
      :block="picked"
      :from="pickedFrom"
      :staff-name="staffName(picked.staffId)"
      :now="day.now.value"
      :orders="orders"
      :business-date="businessDate"
      @close="closeStage"
      @changed="refresh"
      @checked-out="onCheckedOut"
    />
    <Receipt v-if="receipt" :receipt="receipt" @close="closeReceipt" />
  </div>
</template>

<style scoped>
.wall { --gap: 18px; display: grid; grid-template-columns: repeat(8, minmax(0, 1fr)); gap: 28px var(--gap); }
@media (width >= 1700px) { .wall { --gap: 26px; } }
@media (width <= 1150px) { .wall { --gap: 10px; } }
@media (width > 1150px) and (width < 1360px) { .crew { grid-template-columns: repeat(var(--half), minmax(0, 1fr)); } }
@media (width >= 1360px) { .crew { --gap: 14px; --tile-span: 3; grid-template-columns: repeat(var(--all), minmax(0, 1fr)); } }
/* 都空着：一行小头像，手机上照旧。 */
@media (width >= 60rem) {
  .quiet { --gap: 16px; --tile-span: 3; grid-template-columns: repeat(auto-fill, minmax(76px, 1fr)); row-gap: 20px; }
  .quiet.crew { grid-template-columns: repeat(var(--all), minmax(0, 1fr)); }
}
@media (width < 60rem) { .wall { grid-template-columns: repeat(5, minmax(0, 1fr)); } }
@media (width < 40rem) { .wall { grid-template-columns: repeat(3, minmax(0, 1fr)); } }
/* 窄屏排成一列，回访仍在最后。 */
.column { display: contents; }
.last { order: 1; }
@media (width >= 60rem) { .column { display: grid; align-content: start; gap: 24px; min-width: 0; } }
</style>
