<script setup lang="ts">
import { colorDay, type DayBlock } from '~/utils/colorDay'
import { floorWall, onWall } from '~/utils/floorWall'
import type { components } from '~/utils/api'

// 今天：照片墙说每位员工此刻在做什么，点开就地看顾客、点进去收款；往下是今天实收和待处理、稍后到店和回访、本月经营。
// 管店、收银、派轮牌的人看全店；其余员工看自己的，钱的部分换成本人今天的业绩提成。有打卡权限的没打卡时最上面提醒一句。
definePageMeta({ title: '今天', canvas: true })

const route = useRoute()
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
    toast.add({ title: errorText(error), color: 'error' })
    return
  }
  const day = data.days.find(row => row.business_date === businessDate.value)
  // 请求期间在个人菜单里打过卡，就以那次打卡为准。
  if (todayClockIn.value !== before) return
  rememberClockIn(day?.clock_in ?? null)
}

// —— 店里现在 ——
const mine = computed(() => onlyStaff())
const orders = useDayOrders(() => businessDate.value, onlyStaff)
const floor = useStaffFloor()
const { kinds: itemKinds } = useItemKinds()

function minutesOf(value: string | undefined, fallback: number) {
  const [hour, minute] = (value ?? '').split(':').map(Number)
  return Number.isFinite(hour) ? (hour ?? 0) * 60 + (minute ?? 0) : fallback
}

const blocks = computed(() => {
  const hours = setting('business_hours') as components['schemas']['TimeRange'] | undefined
  const people = onWall(floor.floor.value).map(row => row.staff)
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
  const wall = floorWall({ floor: floor.floor.value, day: blocks.value, now: day.now.value, me: mine.value, customerName: orders.customerName })
  return mine.value ? wall.filter(person => person.id === mine.value || floor.floor.value) : wall
})
// 人多的店先放两排，其余展开。
const WALL = 16
const everyone = ref(false)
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

// 轮牌还没开，或今天没人到岗：墙下面一句话加去轮牌的按钮。
const rotationHint = computed(() => {
  const queues = floor.floor.value?.queues
  if (!can('queue.operate') || !queues) return ''
  if (!queues.length) return '轮牌未开启'
  return queues.some(queue => queue.entries.some(turn => turn.status !== 'off')) ? '' : '今日暂无到岗员工'
})
const noStylist = computed(() => !!floor.floor.value && !people.value.length)

const figures = useShopFigures(() => businessDate.value)

// 单、预约、在岗一起重读：钟每走一分钟、AI 改了东西、收了款都来一次。
async function refresh() {
  if (!businessDate.value) return
  await Promise.all([can('booking.manage') || can('order.create') ? orders.load() : null, floor.load()])
}

watch([businessDate, day.now], () => void refresh())
onDataChanged(['orders', 'appointments'], () => {
  void day.load()
  void refresh()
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
</script>

<template>
  <div class="w-full">
    <div class="px-(--gutter) pt-4 pb-16 sm:pt-7" :inert="!!picked">
      <header class="mb-7 flex flex-wrap items-center gap-x-3 gap-y-2">
        <h1 data-testid="home-greeting" class="text-title font-semibold whitespace-nowrap">{{ shortDate(titleDay) }}<span class="ms-2.5 text-base font-normal text-dimmed">{{ weekdayOf(titleDay) }}</span></h1>
        <!-- 看全店的人在个人菜单里看自己几点打的卡，这里留给今天的生意。 -->
        <span v-if="!wholeStore && todayClockIn" class="text-meta text-dimmed tabular-nums" data-testid="home-punch-time">已打卡 {{ clockTime(todayClockIn) }}</span>
        <div class="ms-auto flex flex-wrap items-center gap-2 whitespace-nowrap">
          <UButton v-if="can('attendance.clock') && (punchKnown || attendanceTried) && !todayClockIn" data-testid="home-punch" color="neutral" variant="ghost" :loading="punching" @click="punch">上班打卡</UButton>
          <UButton v-if="can('booking.manage')" :to="{ path: '/bookings', query: { open: 'new' } }" color="neutral" variant="ghost">新建预约</UButton>
          <PrimaryAction>
            <UButton v-if="can('order.create')" :to="{ path: '/cashier', query: { open: 'walkin' } }" data-testid="walk-in">开单</UButton>
          </PrimaryAction>
        </div>
      </header>

      <LoadError v-if="settingsError || day.failed.value" class="mb-8" title="今日安排加载失败" :hint="settingsError || day.failed.value" @retry="settingsError ? retrySettings() : day.load()" />

      <section aria-label="店里现在" data-testid="home-floor" class="mb-11">
        <div v-if="!people.length && !noStylist" class="wall" role="status" aria-label="加载中">
          <div v-for="i in 8" :key="i" class="animate-pulse motion-reduce:animate-none"><div class="mb-2.5 aspect-4/5 rounded-photo bg-fill" /><div class="mb-2 h-4 w-3/5 rounded-md bg-fill" /><div class="h-3 w-4/5 rounded-md bg-fill" /></div>
        </div>
        <EmptyState v-else-if="noStylist" title="未设置员工岗位">
          <UButton v-if="can('staff.manage')" to="/staff" color="neutral" variant="ghost">设置岗位</UButton>
        </EmptyState>
        <ul v-else class="wall">
          <StaffTile v-for="person in shownPeople" :key="person.id" :person="person" :me="person.id === mine" :clash="clashes[person.id]" @pick="openBlock" />
        </ul>
        <button v-if="people.length > WALL" type="button" class="tap-area mt-5 text-meta text-dimmed hover:text-default" @click="everyone = !everyone">{{ everyone ? '收起' : `展开全部 ${people.length} 位` }}</button>
        <p v-if="rotationHint" class="mt-5 flex items-center gap-3 text-base text-dimmed" data-testid="home-rotation-hint">{{ rotationHint }}<UButton to="/rotation" size="sm" color="neutral" variant="ghost">打开轮牌</UButton></p>
      </section>

      <div class="home-two first">
        <HomeMoney v-if="can('report.view') && businessDate" :date="businessDate" :totals="totals" :figures="figures" :now="day.now.value" />
        <HomeMyDay v-else-if="!wholeStore && can('performance.view') && me && businessDate" :date="businessDate" :staff-id="me.staff.id" />
        <HomeInbox />
        <HomeNext v-if="businessDate && can('booking.manage')" :staff-id="mine" :day="day" :blocks="all" :staff-name="staffName" @pick="openBlock" />
        <HomeRevisits v-if="can('customer.view') && businessDate" :date="businessDate" />
      </div>

      <HomeMonth v-if="can('report.view') && businessDate" class="mt-21" :date="businessDate" :figures="figures" />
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
@media (width < 60rem) { .wall { grid-template-columns: repeat(5, minmax(0, 1fr)); } }
@media (width < 40rem) { .wall { grid-template-columns: repeat(3, minmax(0, 1fr)); } }
/* 第一屏：大数和待处理撑到底栏上沿。 */
@media (width > 1150px) { .first { grid-template-rows: minmax(calc(100vh - 475px), auto); row-gap: 72px; } }
</style>
