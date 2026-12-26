<script setup lang="ts">
import { colorDay, type DayBlock } from '~/utils/colorDay'
import type { components } from '~/utils/api'

// 今天：打开就是整店的台面（一位发型师一行，时间往右走），右边是单子：没点人时是接下来和待处理，点一位客人就地收款。
// 另一种看法是清单：接下来两小时、待处理、该回访的、在岗的人；手机和只看自己的员工默认看清单。
// 管店、收银、派轮牌的人看全店；其余员工看自己的，加上今天的业绩提成。有打卡权限的没打卡时最上面提醒一句。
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
// 色块、「接下来」和「在岗」看同一份今天。
const onlyStaff = () => wholeStore.value ? undefined : me.value?.staff.id
const day = useStoreDay(() => businessDate.value, onlyStaff)
const totals = computed(() => day.totals.value)
// 有轮牌操作权限但还没启用队列或今天还没人到岗时，右栏给一句安静的引导，避免 1280 宽屏右侧完全留空。
const rotationGuard = useRequestGuard()
const rotationState = ref<'unknown' | 'active' | 'empty' | 'none'>('unknown')

async function loadRotationHint() {
  if (!can('queue.operate')) {
    rotationState.value = 'unknown'
    return
  }
  const current = rotationGuard.next()
  const queues = await api.POST('/api/ops/list_rotation_queues', { body: {} })
  if (!current() || !queues.data) return
  const queue = queues.data.entries.find(row => row.active)
  if (!queue) {
    rotationState.value = 'none'
    return
  }
  const { data } = await api.POST('/api/ops/get_rotation', { body: { queue_id: queue.id } })
  if (!current() || !data) return
  rotationState.value = data.entries.some(turn => turn.status !== 'off') ? 'active' : 'empty'
}

// 标题写营业日：过了零点还没收工，仍算前一天。
const dayTitle = computed(() => {
  const day = businessDate.value || storeCalendarDay()
  return `${shortDate(day)} ${weekdayOf(day)}`
})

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

// —— 两种看法 ——
const small = useMediaQuery('(width < 48rem)')
// 够宽才在台面右边停一张单子，窄屏单子铺满。
const wide = useMediaQuery('(width >= 64rem)')
const docked = computed(() => view.value === 'blocks' && wide.value)
const canDraw = computed(() => can('booking.manage'))
const view = computed<'blocks' | 'list'>(() => {
  if (!canDraw.value) return 'list'
  if (route.query.view === 'list' || route.query.view === 'blocks') return route.query.view
  return wholeStore.value && !small.value ? 'blocks' : 'list'
})
const views = [{ key: 'blocks', label: '色块', icon: 'i-lucide-chart-no-axes-gantt' }, { key: 'list', label: '清单', icon: 'i-lucide-list' }] as const

// —— 色块 ——
const orders = useDayOrders(() => businessDate.value, onlyStaff)
const floor = useStaffFloor()
const { kinds: itemKinds } = useItemKinds()

function minutesOf(value: string | undefined, fallback: number) {
  const [hour, minute] = (value ?? '').split(':').map(Number)
  return Number.isFinite(hour) ? (hour ?? 0) * 60 + (minute ?? 0) : fallback
}

const blocks = computed(() => {
  const hours = setting('business_hours') as components['schemas']['TimeRange'] | undefined
  const mine = onlyStaff()
  const people = (floor.floor.value?.staff ?? []).filter(row => row.position_id).map(row => row.staff)
  return colorDay({
    day: businessDate.value,
    now: day.now.value,
    entries: day.entries.value,
    walkIns: day.walkIns.value,
    open: orders.open.value,
    settled: orders.settled.value,
    durations: orders.durations.value,
    kinds: itemKinds.value,
    staff: mine && me.value ? [{ id: mine, name: me.value.staff.name }] : [...people, ...orders.staff.list.value.filter(person => orders.settled.value.some(order => order.items.some(item => item.positions.some(position => position.staff_id === person.id))) && !people.some(row => row.id === person.id))],
    hours: { open: minutesOf(hours?.open, 600), close: minutesOf(hours?.close, 1320) },
    customerName: orders.customerName,
    unnamed: UNNAMED_CUSTOMER
  })
})

// 单、预约、在岗一起重读：钟每走一分钟、AI 改了东西、收了款都来一次。
// 读完过一次才说「今天还没有」，免得刚打开闪一下。
const drawn = ref(false)
const nothingYet = computed(() => drawn.value && blocks.value.columns.every(column => !column.blocks.length))
// 首页只给选了岗位的员工画列。名单没读到（断网、没有看轮牌的权限）时不下这个结论。
const noStylist = computed(() => !!floor.floor.value && !blocks.value.columns.length)

async function refresh() {
  if (!businessDate.value) return
  if (view.value !== 'blocks') {
    if (canDraw.value) await orders.loadOpen()
    return
  }
  await Promise.all([orders.load(), floor.load()])
  drawn.value = true
}

watch([businessDate, day.now, view], () => void refresh())
onDataChanged(['orders', 'appointments'], () => {
  void day.load()
  void refresh()
})

// 回访名单在清单里；看色块时页头写一句还有几位，点了过去。读不出来就不写。
const revisitsLeft = ref(0)
const revisitsGuard = useRequestGuard()
watch([businessDate, view], async () => {
  const current = revisitsGuard.next()
  if (!businessDate.value || view.value !== 'blocks' || !can('customer.view')) return
  const { data } = await api.POST('/api/ops/list_my_revisits', { body: {} })
  if (current() && data) revisitsLeft.value = data.items.filter(item => item.status === 'open').length
}, { immediate: true })

// —— 一位客人 ——
// 点开的写进网址，返回键就是放回去。
const picked = shallowRef<DayBlock | null>(null)
const pickedKey = ref('')
const pickedFrom = shallowRef<DOMRect | null>(null)
let pushed = false
// 刚放回去的那位：网址要过一会儿才退回来，这中间台面刷新了也别照旧网址又打开。
let closed = ''
// 网址还没退回来时又点开的那一下：退回来再打开，不然会被当成已经开着，或被这次后退带走。
let reopen: (() => void) | null = null
// 单子正在提交结账时，台面先不让点。
const paying = ref(false)

function openBlock(block: DayBlock, el: HTMLElement) {
  if (closed) {
    reopen = () => openBlock(block, el)
    return
  }
  pickedKey.value = block.key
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
  const all = blocks.value.columns.flatMap(column => column.blocks).filter(block => order ? block.orderId === order : block.appointmentId === appointment)
  picked.value = all.find(block => block.key === pickedKey.value) ?? all[0] ?? picked.value
}, { immediate: true })

const pickedStaff = computed(() => blocks.value.columns.find(column => column.staff.id === picked.value?.staffId)?.staff.name ?? '')

async function closeStage() {
  const key = picked.value?.key
  closed = String(route.query.order || route.query.appointment || '')
  if (pushed) router.back()
  else await router.replace({ query: { ...route.query, order: undefined, appointment: undefined } })
  pushed = false
  picked.value = null
  await nextTick()
  if (key) document.querySelector<HTMLElement>(`[data-block="${CSS.escape(key)}"]`)?.focus({ preventScroll: true })
}

const { receipt, show: showReceipt, close: closeReceipt } = useReceipt()

async function onCheckedOut(checkoutID: string | null | undefined) {
  await closeStage()
  void day.load()
  await refresh()
  if (checkoutID) await showReceipt(checkoutID)
}

usePageContext(() => ({ page: '今天', date: businessDate.value || undefined }))

async function retrySettings() {
  void loadRotationHint()
  await loadSettings()
  await loadAttendance()
}

onMounted(retrySettings)
</script>

<template>
  <div class="flex w-full" :class="view === 'blocks' ? 'h-full' : 'flex-col'">
    <div class="flex min-w-0 flex-1 flex-col" :class="view === 'blocks' && 'bg-lane'" :inert="docked ? paying : !!picked">
      <!-- 页头：左边是哪一天、今天做了多少，右边是怎么看和「来了一位」。 -->
      <header class="flex shrink-0 flex-wrap items-center gap-x-6 gap-y-2 px-4 pt-2 pb-3 sm:px-8 sm:pt-5">
        <div class="flex min-w-0 flex-wrap items-baseline gap-x-5 max-sm:flex-col">
          <h1 data-testid="home-greeting" class="text-title whitespace-nowrap max-sm:text-lead">{{ dayTitle }}</h1>
          <p class="flex items-baseline gap-4 text-base text-muted tabular-nums max-sm:text-meta">
            <NuxtLink v-if="totals" to="/reports/business" class="tap-area hover:underline" data-testid="home-today">
              <template v-if="Number(totals.guest_total) || Number(totals.service_revenue)">结了 {{ formatGuest(totals.guest_total) }} 位，实收 <span class="font-semibold text-default">{{ yuan(totals.service_revenue) }}</span></template>
              <template v-else>还没有结账</template>
            </NuxtLink>
            <!-- 看全店的人在个人菜单里看自己几点打的卡，这里留给今天的生意。 -->
            <span v-if="!wholeStore && todayClockIn" data-testid="home-punch-time">已打卡 {{ clockTime(todayClockIn) }}</span>
            <NuxtLink v-if="view === 'blocks' && !wide && revisitsLeft" :to="{ query: { view: 'list' } }" class="tap-area font-semibold text-default hover:underline" data-testid="home-revisits-left">{{ revisitsLeft }} 位要回访</NuxtLink>
          </p>
        </div>
        <div class="ms-auto flex flex-wrap items-center gap-3 whitespace-nowrap">
          <UButton v-if="can('attendance.clock') && (punchKnown || attendanceTried) && !todayClockIn" data-testid="home-punch" color="neutral" variant="ghost" icon="i-lucide-clock" :loading="punching" @click="punch">上班打卡</UButton>
          <!-- 和 ViewTabs 一个样子；换看法要写进网址，所以用链接。 -->
          <div v-if="canDraw" role="group" aria-label="怎么看今天" class="flex items-center gap-0.5 text-sm font-medium">
            <NuxtLink
              v-for="option in views"
              :key="option.key"
              :to="{ query: { view: option.key } }"
              replace
              class="inline-flex min-h-9 items-center gap-2 rounded-md px-3 transition-colors pointer-coarse:min-h-11"
              :class="view === option.key ? 'bg-picked text-picked-text' : 'text-muted hover:bg-hover hover:text-default'"
              :aria-current="view === option.key ? 'true' : undefined"
            ><UIcon :name="option.icon" class="size-5 shrink-0" aria-hidden="true" />{{ option.label }}</NuxtLink>
          </div>
          <PrimaryAction>
            <UButton v-if="can('order.create')" :to="{ path: '/cashier', query: { open: 'walkin' } }" data-testid="walk-in">来了一位</UButton>
          </PrimaryAction>
        </div>
      </header>

      <template v-if="view === 'blocks'">
        <LoadError v-if="settingsError || day.failed.value" class="mx-4 sm:mx-8" title="今日安排加载失败" :hint="settingsError || day.failed.value" @retry="settingsError ? retrySettings() : day.load()" />
        <ListSkeleton v-else-if="!day.loaded.value" :rows="6" class="mx-4 sm:mx-8" />
        <DayBoard v-else class="min-h-0 flex-1" :day="blocks" :status-of="id => floor.statusOf(id)" :picked="picked" @open="openBlock">
          <!-- 一块都没有时（还没人约、没人来，或还没有员工设岗位），浮一张纸条说清楚、给下一步；底下的人名和钟点照样看得到。 -->
          <EmptyState v-if="nothingYet" :title="noStylist ? '还没有员工设岗位' : wholeStore ? '今天还没有预约，也没有客人在店' : '我今天还没有预约，手上也没有客人'" :hint="noStylist ? '给员工选好岗位，这里就会按人列出今天的安排' : '开了单或约了人，这里就有色块'" class="rounded-card bg-page px-5 py-4">
            <UButton v-if="noStylist && can('staff.manage')" to="/staff" color="neutral" variant="ghost" icon="i-lucide-users" class="-ms-3">去设岗位</UButton>
            <UButton v-if="!noStylist" to="/bookings" color="neutral" variant="ghost" icon="i-lucide-calendar-days" class="-ms-3">去预约</UButton>
            <UButton v-if="!noStylist && can('queue.operate')" to="/rotation" color="neutral" variant="ghost" icon="i-lucide-arrow-right">去轮牌</UButton>
          </EmptyState>
        </DayBoard>
      </template>
      <div v-else class="grid gap-10 px-4 pt-6 pb-16 sm:px-8 lg:has-[>aside>*]:grid-cols-[minmax(0,1fr)_20rem]">
        <div class="flex min-w-0 flex-col gap-8">
          <LoadError v-if="settingsError" title="今日安排加载失败" :hint="settingsError" @retry="retrySettings()" />
          <HomeNext
            v-if="businessDate && can('booking.manage')"
            :staff-id="wholeStore ? undefined : me?.staff.id"
            :day="day"
            :open-orders="orders.open.value"
          />
        </div>

        <aside class="flex min-w-0 flex-col gap-8 empty:hidden">
          <HomeInbox />
          <HomeRevisits v-if="can('customer.view') && businessDate" :date="businessDate" />
          <HomeFloor v-if="can('queue.view') && me" :staff-id="wholeStore ? undefined : me.staff.id" :serving="day.serving.value" />
          <HomeWidget
            v-if="can('queue.operate') && (rotationState === 'none' || rotationState === 'empty')"
            title="在岗"
            to="/rotation"
            link-label="打开轮牌"
            data-testid="home-rotation-hint"
          >
            <EmptyState
              :title="rotationState === 'empty' ? '今天还没有人到岗' : '轮牌未开启'"
              :hint="rotationState === 'empty' ? '在轮牌页为上班员工点「到岗」' : '在轮牌页建好队列，这里会显示在岗顺序'"
            />
          </HomeWidget>
          <HomeMyDay v-if="!wholeStore && can('performance.view') && me && businessDate" :date="businessDate" :staff-id="me.staff.id" />
        </aside>
      </div>
    </div>

    <!-- 台面右边：没点人时是接下来谁要来、等你定的事、该回访的。 -->
    <aside v-if="docked" v-show="!picked" class="flex h-full w-90 shrink-0 flex-col gap-8 overflow-y-auto px-6 py-5 xl:w-104" aria-label="接下来和待处理" data-testid="home-side">
      <HomeNext
        v-if="businessDate"
        :staff-id="wholeStore ? undefined : me?.staff.id"
        :day="day"
        :open-orders="orders.open.value"
      />
      <HomeInbox />
      <HomeRevisits v-if="can('customer.view') && businessDate" :date="businessDate" />
    </aside>

    <CustomerStage
      v-if="picked && businessDate"
      :key="picked.orderId ?? picked.key"
      v-model:busy="paying"
      :block="picked"
      :from="pickedFrom"
      :docked="docked"
      :staff-name="pickedStaff"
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
aside:has([data-testid="home-floor"]) [data-testid="home-rotation-hint"] {
  display: none;
}
</style>
