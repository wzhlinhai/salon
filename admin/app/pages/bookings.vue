<script setup lang="ts">
import { kindOf, serviceProgress } from '~/utils/colorDay'
import type { components } from '~/utils/api'
import type { Lane } from '~/utils/lanes'

definePageMeta({ permission: 'booking.manage', title: '预约', workbench: true })

type Appointment = components['schemas']['Appointment']
type AppointmentEvent = components['schemas']['AppointmentEvent']
type Order = components['schemas']['Order']
type Actor = components['schemas']['AppointmentActor']
type Customer = components['schemas']['Customer']
type Item = components['schemas']['Item']
type StaffOption = components['schemas']['StaffOption']
type Walkin = components['schemas']['WalkinOccupancyView']

const api = useApi()
const NuxtLinkComponent = resolveComponent('NuxtLink')
const toast = useToast()
const route = useRoute()
const { kinds: itemKinds } = useItemKinds()
const router = useRouter()
const { can, grant, me } = useMe()
const bookingScope = computed(() => grant('booking.manage')?.scope)
const selfOnly = computed(() => bookingScope.value === 'self')

// 员工选项给的是全店名单，不代表能查看或代约全店。列、计数和三个表单都按预约权限取人。
const inBookingScope = (staffID: string) => bookingScope.value === 'store' || (selfOnly.value && staffID === me.value?.staff.id)
const formDescription = (date: string) => selfOnly.value ? `${me.value?.staff.name}（本人） · ${date}` : `日期 ${date}`
const endTimeError = (start: string, end: string) => timeError(end) ?? (end && start && !timeError(start) && end <= start ? '结束时间要晚于开始时间' : undefined)

const SLOT_MINUTES = 15
const SLOT_HEIGHT = 24

const statusLabels: Record<Appointment['status'], string> = {
  pending: '待确认',
  confirmed: '已确认',
  completed: '完成',
  cancelled: '已取消',
  no_show: '爽约'
}
const statusTag: Record<Appointment['status'], string> = {
  pending: 'bg-tag-yellow',
  confirmed: 'bg-tag-gray',
  completed: 'bg-tag-gray',
  cancelled: 'bg-tag-gray',
  no_show: 'bg-tag-red'
}
const kindLabels: Record<Appointment['kind'], string> = { appointment: '预约', block: '私约占位' }
const eventLabels: Record<AppointmentEvent['kind'], string> = {
  create: '创建',
  reschedule: '改约',
  confirm: '确认',
  complete: '完成',
  cancel: '取消',
  no_show: '爽约'
}

// 预约块：白底，左边一道项目的颜色；服务中的从上往下按已过时间填满（和「今天」画面同一种颜色）；到点没来的黄底，写「需联系」；做完的淡下去。
// 状态同时写在块里的文字上，不只靠颜色（DESIGN.md 标签色）。
function entryClass(entry: Appointment) {
  if (entry.kind === 'block') return 'hatch text-muted shadow-line'
  if (serving(entry)) return 'entry entry-serving'
  if (lateMinutes(entry)) return 'entry entry-late'
  if (entry.status === 'pending') return 'entry bg-white ring-pending'
  if (entry.status === 'no_show') return 'entry bg-white ring-alert'
  if (entry.status === 'cancelled') return 'entry bg-white text-dimmed line-through'
  if (entry.status === 'completed') return 'entry bg-white text-muted'
  return 'entry bg-white'
}

// 预约挂着的单还开着就是在做：到店开单时预约就标完成并挂上这张单（设计审查 P1-9），单的状态后端带在 order 上
// （并单时跟到最后并入的那张），还开着就画成正在做，结了写已结账，撤了写单已撤。
function serving(entry: Appointment) {
  return Boolean(entry.order_id) && (entry.status !== 'completed' || entry.order?.status === 'open')
}

function linkedOrderText(entry: Appointment) {
  return entry.order?.status === 'voided' ? '单已撤' : '已结账'
}

// 到点没来的（只看今天），口径在 utils/storeClock.ts，和首页「接下来」共用。
function lateMinutes(entry: Appointment) {
  if (entry.kind !== 'appointment' || entry.order_id || day.value !== businessDate.value) return 0
  if (entry.status !== 'pending' && entry.status !== 'confirmed') return 0
  return minutesLate(entry.starts_at, nowClock.value)
}

// 块里第二行：项目 · 现在怎样（确认过、还没到点的不写状态）；私约占位写备注。
function entryLine(entry: Appointment) {
  if (entry.kind === 'block') return entry.note ?? ''
  let state = ''
  if (serving(entry)) state = '服务中'
  else if (lateMinutes(entry)) state = '需联系'
  else if (entry.status === 'completed') state = entry.order_id ? linkedOrderText(entry) : '完成'
  else if (entry.status !== 'confirmed') state = statusLabels[entry.status]
  return [entryItems(entry), state].filter(Boolean).join(' · ')
}

const cancelReasonItems = [
  { label: '顾客取消', value: '顾客取消' },
  { label: '门店取消', value: '门店取消' },
  { label: '改约', value: '改约' },
  { label: '其他', value: '其他' }
]

// 营业日和员工、项目一起读到了才填（网格等它出来），「今天」按钮另读一次门店当前状态。
const businessDate = ref('')
const storeToday = useStoreToday()
// 「今天」按钮另用一份：和首屏读取各管各的，先发后到不互相作废。
const todayStore = useStoreToday()
const day = ref('')
const hours = ref({ open: '09:00', close: '22:00' })
const staffOptions = ref<StaffOption[]>([])
const staff = computed(() => staffOptions.value.filter(person => inBookingScope(person.id)))
const items = ref<Item[]>([])
const appointments = ref<components['schemas']['AppointmentList'] | null>(null)
const entries = computed(() => appointments.value?.entries.filter(entry => inBookingScope(entry.staff.id)) ?? [])
// 没预约、直接到店开了单的：按单上项目算出的占用，只有今天有（后端按当前营业日算）。
const walkIns = computed(() => appointments.value?.walk_ins.filter(walk => inBookingScope(walk.staff.id)) ?? [])
const dayAction = useGuardedAction()
const { busy: loading } = dayAction
const showCancelled = ref(false)
const initGuard = useRequestGuard()
const todayGuard = useRequestGuard()
// 手机上一人一列一屏放不下两个人，改成按时间排的清单（见模板里的 booking-agenda）。
const phone = usePhone()

const clockText = (total: number) => `${String(Math.floor(total / 60) % 24).padStart(2, '0')}:${String(total % 60).padStart(2, '0')}`
const clockMinutes = (value: string) => {
  const [hour, minute] = value.split(':').map(Number)
  return (hour ?? 0) * 60 + (minute ?? 0)
}
const dateTimeText = (iso: string) => {
  const value = storeClock(iso)
  return `${value.day} ${value.time}`
}

// 同一天的起止只写一次日期：「2026-11-25 14:00–15:30」。
function rangeText(start: string, end: string) {
  const a = storeClock(start)
  const b = storeClock(end)
  return a.day === b.day ? `${a.day} ${a.time}–${b.time}` : `${dateTimeText(start)}–${dateTimeText(end)}`
}

const openMinutes = computed(() => clockMinutes(hours.value.open))
const closeMinutes = computed(() => clockMinutes(hours.value.close))
const slots = computed(() => {
  const out: { minutes: number, label: string, top: number }[] = []
  for (let minutes = openMinutes.value; minutes < closeMinutes.value; minutes += SLOT_MINUTES) {
    out.push({ minutes, label: clockText(minutes), top: ((minutes - openMinutes.value) / SLOT_MINUTES) * SLOT_HEIGHT })
  }
  return out
})
const hourSlots = computed(() => slots.value.filter(slot => slot.minutes % 60 === 0))
const gridHeight = computed(() => slots.value.length * SLOT_HEIGHT)
const staffColumns = computed(() => {
  const byID = new Map<string, StaffOption>()
  for (const person of staff.value) {
    if (person.active) byID.set(person.id, person)
  }
  for (const entry of [...entries.value, ...walkIns.value]) {
    if (!byID.has(entry.staff.id)) byID.set(entry.staff.id, { id: entry.staff.id, name: entry.staff.name, active: false })
  }
  // 这天有约、有占位或手上有单的人排前面，其余照员工编号（设计审查 P1-8）：十个人的店在平板上一屏放不下，先看到有事的。
  const busy = new Set([...entries.value.filter(entry => entry.status !== 'cancelled').map(entry => entry.staff.id), ...walkIns.value.map(walk => walk.staff.id)])
  const people = [...byID.values()]
  return [...people.filter(person => busy.has(person.id)), ...people.filter(person => !busy.has(person.id))]
})
const bookableItems = computed(() => items.value.filter(item => item.active && item.kind === 'service' && item.bookable))

// 代约弹窗的项目：常用的几个做成胶囊摆前面，其余靠搜。
// 常用 = 近 30 天做得多的（要 report.view）；看不到报表就取项目列表里排前面的。
const COMMON_ITEMS = 6
const itemTimes = ref(new Map<string, number>())
const itemQuery = ref('')

async function loadItemTimes(today: string) {
  if (!can('report.view')) return
  const r = await api.POST('/api/ops/get_item_report', { body: { from: addDays(today, -29), to: today } })
  if (r.data) itemTimes.value = new Map(r.data.rows.map(row => [row.item_id, row.times]))
}

// 常用的之外，选中了的也留在前面，搜完点上后看得见。
const shownItems = computed(() => {
  const common = [...bookableItems.value]
    .sort((a, b) => (itemTimes.value.get(b.id) ?? 0) - (itemTimes.value.get(a.id) ?? 0))
    .slice(0, COMMON_ITEMS)
  const ids = new Set(common.map(item => item.id))
  return [...common, ...bookableItems.value.filter(item => !ids.has(item.id) && booking.item_ids.includes(item.id))]
})
const itemMatches = computed(() => {
  const query = itemQuery.value.trim()
  if (!query) return []
  const shown = new Set(shownItems.value.map(item => item.id))
  return bookableItems.value.filter(item => !shown.has(item.id) && (item.name.includes(query) || item.aliases.some(a => a.includes(query))))
})
const activeStaffItems = computed(() => staff.value.filter(person => person.active).map(person => ({ label: person.name, value: person.id })))

// 页头的「约了 N 位 · N 位没到」：没取消的预约，私约占位不算。
const dayBooked = computed(() => [...bookedCount.value.values()].reduce((sum, n) => sum + n, 0))
const dayLate = computed(() => entries.value.filter(entry => lateMinutes(entry)).length)
const daySummary = computed(() => {
  if (selfOnly.value) return dayBooked.value ? `我有 ${dayBooked.value} 个预约` : '我这天没有预约'
  return dayBooked.value ? `${dayBooked.value} 个预约` : '没有预约'
})

const agendaEmpty = computed(() => {
  if (selfOnly.value) return '我这天还没有预约'
  return agendaStaff.value ? `${agendaStaff.value.name}这天还没有预约` : '这天还没有预约'
})

// 清单一行点了去哪：预约开详情，到店占用去收银这张单（没有开单权限的只能看）。
function agendaAttrs(item: AgendaItem) {
  if (item.entry) return { 'type': 'button', 'data-entry': item.entry.id, 'data-entry-status': item.entry.status, 'data-entry-kind': item.entry.kind, 'data-entry-staff': item.staff.id }
  const order = item.walkIn!.order_id
  return { 'data-walkin': order, ...(can('order.create') ? { to: `/cashier?order=${order}` } : {}) }
}

// 列头的「N 约」：这位员工当天没取消的预约数，私约占位不算。
const bookedCount = computed(() => {
  const counts = new Map<string, number>()
  for (const entry of entries.value) {
    if (entry.kind === 'appointment' && entry.status !== 'cancelled') counts.set(entry.staff.id, (counts.get(entry.staff.id) ?? 0) + 1)
  }
  return counts
})

const visibleEntries = (staffID: string) => entries.value.filter(entry => entry.staff.id === staffID && (showCancelled.value || entry.status !== 'cancelled'))
const visibleWalkIns = (staffID: string) => walkInsByStaff.value.get(staffID) ?? []
const walkInTitle = (walk: Walkin) => walk.customer ? walk.customer.name || UNNAMED_CUSTOMER : '散客'
const walkInKey = (walk: Walkin) => `walk-${walk.order_id}-${walk.starts_at}`

// 到店占用和预约块一样画成「正在做」（灰底墨线），字写「到店 · 正在做」和预约分开；点开去收银这张单。
// 从预约开出来的单已经画在约的那位的预约块上（正在做），那一列不再叠一块；
// 同一张单上的其他人（助理、改派的发型师）那一列照样画到店占用，免得看着空着被约进去。
const walkInsByStaff = computed(() => {
  const booked = new Set<string>()
  for (const entry of entries.value) {
    if (entry.order_id) booked.add(`${entry.staff.id}:${entry.order_id}`)
    if (entry.order?.id) booked.add(`${entry.staff.id}:${entry.order.id}`)
  }
  const map = new Map<string, Walkin[]>()
  for (const walk of walkIns.value) {
    if (booked.has(`${walk.staff.id}:${walk.order_id}`)) continue
    const list = map.get(walk.staff.id)
    if (list) list.push(walk)
    else map.set(walk.staff.id, [walk])
  }
  return map
})

// —— 手机清单 ——
// 人名筛选：空是全店；看别的日子时那个人没有列了就回到全店。只管本人的人只有自己一列，不用选。
const onlyStaff = ref('')
const agendaStaff = computed(() => selfOnly.value ? staffColumns.value[0] : staffColumns.value.find(person => person.id === onlyStaff.value))

interface AgendaItem {
  key: string
  start: number
  end: number
  title: string
  line: string
  staff: { id: string, name: string }
  color: string
  entry?: Appointment
  walkIn?: Walkin
}

const agenda = computed(() => {
  const people = agendaStaff.value ? [agendaStaff.value] : staffColumns.value
  const items = people.flatMap((person): AgendaItem[] => [
    ...visibleEntries(person.id).map(entry => ({
      key: entry.id, ...entrySpan(entry), title: entryTitle(entry), line: entryLine(entry), staff: entry.staff, color: kindColor(entry.items.map(item => item.item_id)), entry
    })),
    ...visibleWalkIns(person.id).map(walk => ({
      key: `${walkInKey(walk)}-${person.id}`, ...entrySpan(walk), title: walkInTitle(walk), line: '到店 · 服务中', staff: walk.staff, color: walkInColor(walk), walkIn: walk
    }))
  ])
  // 空档只给在职的一位算；今天从现在往后，取整到下一刻钟。
  const from = day.value === businessDate.value
    ? Math.max(openMinutes.value, Math.ceil(storeClock(nowClock.value).minutes / SLOT_MINUTES) * SLOT_MINUTES)
    : openMinutes.value
  return agendaRows(items, agendaStaff.value?.active ? { from, to: closeMinutes.value } : null)
})

// 块在网格上从第几分钟画到第几分钟（夹在营业时间里）。
function entrySpan(entry: Pick<Appointment, 'starts_at' | 'ends_at'>) {
  const start = Math.max(openMinutes.value, clockMinutes(storeTime(entry.starts_at)))
  const end = Math.max(start + 1, Math.min(closeMinutes.value, clockMinutes(storeTime(entry.ends_at))))
  return { start, end }
}

// 一列里时间重叠的块并排画，名字都露出来（设计审查 P1-7）：到店的单压住了后面的约、看已取消的时候最常见。
// 画的高度至少 18px，短块的下沿会比它的结束时间长出一截，按画出来的高度算重叠，免得上下两块叠住字。
const lanesByStaff = computed(() => {
  const minSpan = Math.ceil((18 / SLOT_HEIGHT) * SLOT_MINUTES)
  const out = new Map<string, Map<string, Lane>>()
  for (const person of staffColumns.value) {
    const spans = [
      ...visibleEntries(person.id).map(entry => ({ key: entry.id, ...entrySpan(entry) })),
      ...visibleWalkIns(person.id).map(walk => ({ key: walkInKey(walk), ...entrySpan(walk) }))
    ].map(span => ({ ...span, end: Math.max(span.end, span.start + minSpan) }))
    out.set(person.id, laneLayout(spans))
  }
  return out
})

function laneOf(staffID: string, key: string): Lane {
  return lanesByStaff.value.get(staffID)?.get(key) ?? { lane: 0, lanes: 1 }
}

// 并排时块窄，名字换行写全，不截成「欧阳…」；整列宽的照旧一行。
function nameClass(staffID: string, key: string) {
  return laneOf(staffID, key).lanes > 1 ? 'break-all' : 'truncate'
}

function entryStyle(entry: Pick<Appointment, 'starts_at' | 'ends_at'>, staffID: string, key: string) {
  const { start, end } = entrySpan(entry)
  const { lane, lanes } = laneOf(staffID, key)
  return {
    'top': `${((start - openMinutes.value) / SLOT_MINUTES) * SLOT_HEIGHT}px`,
    'height': `${Math.max(18, ((end - start) / SLOT_MINUTES) * SLOT_HEIGHT - 2)}px`,
    // 左右各留 4px，并排的块之间也是 4px：先扣掉最右那 4px，剩下的按道平分，每道再在左边空 4px。
    'left': `calc((100% - 4px) * ${lane} / ${lanes} + 4px)`,
    'width': `calc((100% - 4px) / ${lanes} - 4px)`,
    '--progress': `${serviceProgress(entry.starts_at, entry.ends_at, nowClock.value)}%`
  }
}

function entryTitle(entry: Appointment) {
  if (entry.kind === 'block') return '私约占位'
  const late = lateMinutes(entry)
  const name = entry.customer?.name || UNNAMED_CUSTOMER
  return late ? `${name} · 超时 ${late} 分钟未到店` : name
}

function entryItems(entry: Appointment) {
  return entry.items.map(item => item.name).join(' + ')
}

// 读失败原地给「重试」（DESIGN「读取出错」）：不然网格不出、或者留着前一天的预约，前台会当成这天空着又约一位。
const optionsError = ref('')
const staffRoster = useStaffRoster()
const dayError = ref('')

async function loadOptions() {
  const current = initGuard.next()
  const [todayResult, staffResult, itemsResult] = await Promise.all([
    storeToday.load(),
    staffRoster.load({ force: true }),
    api.POST('/api/ops/list_items', { body: {} })
  ])
  if (!current()) return
  if (!todayResult || !staffResult.data || !itemsResult.data) {
    optionsError.value = todayResult ? errorText(staffResult.error ?? itemsResult.error) : storeToday.error.value
    return
  }
  optionsError.value = ''
  businessDate.value = todayResult.business_date
  staffOptions.value = staffResult.data.staff
  items.value = itemsResult.data.items
  loadItemTimes(todayResult.business_date)
  // 读的时候人已经换了日期就不拉回今天。
  if (!day.value) day.value = businessDate.value
  await bookFromQuery()
  await showFromQuery()
}

// 全局搜索「给某某约时间」带着 ?book=<顾客>：照顶栏「新建预约」开弹窗，顾客已经选好。
// 已经在预约页时页面不重新挂载，所以也盯着网址；预约窗口已经开着时只换顾客，填了一半的时间、项目留着。
async function bookFromQuery() {
  const customerID = route.query.book
  if (typeof customerID !== 'string') return
  await router.replace({ query: { ...route.query, book: undefined } })
  const res = await api.POST('/api/ops/get_customer', { body: { id: customerID } })
  if (!res.data) {
    toast.add({ title: errorText(res.error), color: 'error' })
    return
  }
  if (!bookingOpen.value) newBooking()
  if (bookingOpen.value) pickCustomer(res.data)
}

// 从「今天」点「改约、取消」来，带着 ?appointment=<预约>：打开那条预约的详情。
async function showFromQuery() {
  const id = route.query.appointment
  if (typeof id !== 'string') return
  await router.replace({ query: { ...route.query, appointment: undefined } })
  openDetail(id)
}

watch(() => [route.query.book, route.query.appointment], ([book, appointment]) => {
  if (!businessDate.value) return
  if (book) void bookFromQuery()
  if (appointment) void showFromQuery()
})

async function loadDay() {
  if (!day.value) return
  await dayAction.run(async (current) => {
    // 营业时间按看的那天读（改过营业时间，之前的日子照旧）；看的就是营业日时，打开页面那次 storeToday 已经读过，不再读一遍。
    const todaySettings = day.value === storeToday.businessDate.value ? storeToday.settings.value : null
    const [appointmentResult, settingsResult] = await Promise.all([
      api.POST('/api/ops/list_appointments', { body: { from: day.value, to: day.value } }),
      todaySettings ? null : api.POST('/api/ops/get_settings', { body: { date: day.value } })
    ])
    if (!current()) return
    const settings = todaySettings ?? settingsResult?.data?.settings
    if (!appointmentResult.data || !settings) {
      dayError.value = errorText(appointmentResult.error ?? settingsResult?.error)
      return
    }
    dayError.value = ''
    appointments.value = appointmentResult.data
    const hoursSetting = settings.find(setting => setting.key === 'business_hours')
    if (hoursSetting?.value) hours.value = hoursSetting.value as { open: string, close: string }
  })
}

function moveDay(delta: number) {
  day.value = addDays(day.value, delta)
}

async function goToday() {
  const current = todayGuard.next()
  const data = await todayStore.load()
  if (!current()) return
  if (data) day.value = data.business_date
  else toast.add({ title: todayStore.error.value, color: 'error' })
}

watch(day, () => {
  appointments.value = null
  void loadDay()
})

const dayTitle = computed(() => {
  if (!day.value) return ''
  const [year, month, date] = day.value.split('-').map(Number)
  const sameYear = businessDate.value.slice(0, 4) === day.value.slice(0, 4)
  return `${sameYear ? '' : `${year}年`}${month}月${date}日 ${weekdayOf(day.value)}`
})

// 当前时间线和打开时的滚动位置：今天滚到现在，别的日子滚到第一条预约。
const nowClock = ref(Date.now())
const nowTop = computed(() => {
  if (!day.value || day.value !== businessDate.value) return null
  const minutes = storeClock(nowClock.value).minutes
  if (minutes < openMinutes.value || minutes >= closeMinutes.value) return null
  return ((minutes - openMinutes.value) / SLOT_MINUTES) * SLOT_HEIGHT
})
const nowText = computed(() => storeTime(nowClock.value))
const grid = useTemplateRef<HTMLElement>('grid')
let scrolledFor = ''
watch(loading, async (busy) => {
  if (busy || scrolledFor === day.value || !grid.value) return
  scrolledFor = day.value
  await nextTick()
  // 等这一拍时可能已经切走了页面，格子没了就不滚。
  const el = grid.value
  if (!el) return
  const first = entries.value.filter(entry => entry.status !== 'cancelled').map(entry => clockMinutes(storeTime(entry.starts_at))).sort((a, b) => a - b)[0]
  const target = nowTop.value ?? (first === undefined ? 0 : ((first - openMinutes.value) / SLOT_MINUTES) * SLOT_HEIGHT)
  el.scrollTop = Math.max(0, target - SLOT_HEIGHT * 4)
})

function onVisible() {
  if (document.visibilityState === 'visible') nowClock.value = Date.now()
}

// 预约工作台快捷键：[ 前一天、] 后一天、T 回到今天；输入中或有弹窗/侧滑打开时不触发。
function onBookingKeydown(event: KeyboardEvent) {
  if (event.isComposing || event.ctrlKey || event.metaKey || event.altKey) return
  const target = event.target as HTMLElement | null
  if (target?.closest('input, textarea, select, [contenteditable=""], [contenteditable="true"]')) return
  if (document.querySelector('[role="dialog"], [role="alertdialog"]')) return
  if (event.key === '[' && !event.shiftKey) {
    if (!day.value) return
    event.preventDefault()
    moveDay(-1)
  } else if (event.key === ']' && !event.shiftKey) {
    if (!day.value) return
    event.preventDefault()
    moveDay(1)
  } else if (event.key === 't' || event.key === 'T') {
    if (!day.value || day.value === businessDate.value) return
    event.preventDefault()
    void goToday()
  }
}

let clockTimer: ReturnType<typeof setInterval> | undefined
onMounted(() => {
  clockTimer = setInterval(() => {
    if (document.visibilityState === 'visible') nowClock.value = Date.now()
  }, 60_000)
  document.addEventListener('visibilitychange', onVisible)
  window.addEventListener('keydown', onBookingKeydown)
})
onBeforeUnmount(() => {
  clearInterval(clockTimer)
  document.removeEventListener('visibilitychange', onVisible)
  window.removeEventListener('keydown', onBookingKeydown)
})

onMounted(loadOptions)
// AI 改了预约、或员工在对话里确认了预约草稿，看板跟着重读当天，打开着的预约详情也重读（#616）。
// 开单、换人、结账、撤单改的是挂单占用的时段（list_appointments 的 walk_ins），也要重读。
onDataChanged(['appointments', 'orders'], () => {
  void loadDay()
  if (detailID.value) refreshDetail(detailID.value)
})
// 告诉 AI 员工在看哪天、打开了哪条预约（见 usePageContext.ts）。
usePageContext(() => ({
  page: '预约看板',
  date: day.value || undefined,
  ...(detailOpen.value && detailID.value ? { kind: 'appointment' as const, id: detailID.value } : {})
}))

const chooserOpen = ref(false)
const chooser = reactive({ staff_id: '', time: '' })
const chooserStaffName = computed(() => staff.value.find(person => person.id === chooser.staff_id)?.name ?? '')

function chooseSlot(staffID: string, time: string) {
  chooser.staff_id = staffID
  chooser.time = time
  chooserOpen.value = true
}

const bookingEditor = useModalForm()
const { open: bookingOpen, saving: bookingSaving } = bookingEditor
const bookingDay = ref('')
const booking = reactive({
  staff_id: '',
  start_time: '',
  end_time: '',
  item_ids: [] as string[],
  customer_name: '',
  customer_phone: '',
  note: ''
})
const bookingEndError = computed(() => endTimeError(booking.start_time, booking.end_time))
const selectedCustomer = ref<Customer | null>(null)
const customerPicker = useTemplateRef('customerPicker')
// 先找老顾客，点了「新顾客」才出姓名、手机号两格：一上来就给空格，容易给老顾客再建一份档案。
const newCustomer = ref(false)
// 找了人却没选定时不让约：搜索框里的名字不会跟着预约存下来。
const customerBlocked = computed(() => !selectedCustomer.value && !newCustomer.value && customerPicker.value?.query.trim() ? '先选一位顾客，或点「新顾客」' : '')
// 从「新建预约」按钮来的叫「新建预约」，点时间格选「代约」来的叫「代约」。
const bookingTitle = ref('代约')

function startNewCustomer(query: string) {
  const isPhone = scanIntent(query) === 'phone'
  booking.customer_name = isPhone ? '' : query
  booking.customer_phone = isPhone ? scanQuery(query) : ''
  newCustomer.value = true
}

function findCustomer() {
  newCustomer.value = false
  booking.customer_name = ''
  booking.customer_phone = ''
}

function openBooking(staffID: string, time: string, title = '代约') {
  bookingEditor.begin(() => {
    bookingDay.value = day.value
    Object.assign(booking, {
      staff_id: staffID,
      start_time: time,
      end_time: '',
      item_ids: [],
      customer_name: '',
      customer_phone: '',
      note: ''
    })
    bookingTitle.value = title
    selectedCustomer.value = null
    newCustomer.value = false
    customerPicker.value?.reset()
    itemQuery.value = ''
  })
}

// 顶栏「新建预约」：默认第一位在职发型师、下一个整刻钟，弹窗里都能改。
// 今天已经打烊，或已过午夜（营业日还没切换）时，默认约到下一天开门。
function newBooking() {
  const first = activeStaffItems.value[0]
  if (!first) {
    toast.add({ title: '还没有在职的发型师', description: '先到「员工」页添加员工，再来约', color: 'warning' })
    return
  }
  let minutes = openMinutes.value
  if (day.value === businessDate.value) {
    const now = storeClock(nowClock.value)
    const next = Math.max(minutes, Math.ceil(now.minutes / SLOT_MINUTES) * SLOT_MINUTES)
    if (now.day !== day.value || next > closeMinutes.value - SLOT_MINUTES) day.value = addDays(day.value, 1)
    else minutes = next
  }
  openBooking(first.value, clockText(minutes), '新建预约')
}

// 这天一个有效预约都没有时，网格上浮一句提示，告诉人从哪儿开始。
const dayEmpty = computed(() => !loading.value && !entries.value.some(entry => entry.status !== 'cancelled'))

const itemChecked = (itemID: string) => booking.item_ids.includes(itemID)
const toggleItem = (itemID: string, value: boolean | 'indeterminate') => {
  booking.item_ids = value === true ? [...booking.item_ids, itemID] : booking.item_ids.filter(id => id !== itemID)
}
const pickCustomer = (customer: Customer) => {
  selectedCustomer.value = customer
  newCustomer.value = false
  booking.customer_name = ''
  booking.customer_phone = ''
}

// 预约/占位/改约/取消/完成/状态操作统一提交：成功即刷新当天与已打开的详情，仍在当前有效期才关弹窗和提示。
function submitBookingAction<R extends { data?: unknown, error?: unknown }>(
  editor: ReturnType<typeof useModalForm>,
  call: () => Promise<R>,
  successTitle: string,
  opts: { refreshId?: string, close?: boolean } = {}
) {
  return editor.post(call, () => {
    if (opts.close !== false) editor.open.value = false
    toast.add({ title: successTitle, color: 'success' })
  }, {
    onSaved: () => {
      void loadDay()
      if (opts.refreshId) refreshDetail(opts.refreshId)
    }
  })
}

async function saveBooking() {
  if (timeError(booking.start_time) || bookingEndError.value) return
  const body: components['schemas']['CreateAppointmentInput'] = {
    staff_id: booking.staff_id,
    starts_at: storeInstant(bookingDay.value, booking.start_time),
    items: booking.item_ids.map(itemID => ({ item_id: itemID }))
  }
  if (booking.end_time) body.ends_at = storeInstant(bookingDay.value, booking.end_time)
  if (booking.note.trim()) body.note = booking.note.trim()
  if (selectedCustomer.value) {
    body.customer_id = selectedCustomer.value.id
  } else {
    if (booking.customer_name.trim()) body.customer_name = booking.customer_name.trim()
    if (booking.customer_phone.trim()) body.customer_phone = booking.customer_phone.trim()
  }
  await submitBookingAction(bookingEditor, () => api.POST('/api/ops/create_appointment', { body }), '已约好，到店时间前会出现在首页「接下来」')
}

const blockEditor = useModalForm()
const { open: blockOpen, saving: blockSaving } = blockEditor
const blockForm = reactive({ staff_id: '', start_time: '', end_time: '', note: '' })
const blockEndError = computed(() => endTimeError(blockForm.start_time, blockForm.end_time))
const blockDay = ref('')

function openBlock(staffID: string, time: string) {
  blockEditor.begin(() => {
    blockDay.value = day.value
    const start = clockMinutes(time)
    const end = Math.min(closeMinutes.value, start + 60)
    Object.assign(blockForm, { staff_id: staffID, start_time: time, end_time: clockText(end > start ? end : start + 30), note: '' })
  })
}

function pickSlotAction(kind: 'booking' | 'block') {
  chooserOpen.value = false
  if (kind === 'booking') openBooking(chooser.staff_id, chooser.time)
  else openBlock(chooser.staff_id, chooser.time)
}

async function saveBlock() {
  if (timeError(blockForm.start_time) || blockEndError.value) return
  const body: components['schemas']['CreateBlockInput'] = {
    staff_id: blockForm.staff_id,
    starts_at: storeInstant(blockDay.value, blockForm.start_time),
    ends_at: storeInstant(blockDay.value, blockForm.end_time)
  }
  if (blockForm.note.trim()) body.note = blockForm.note.trim()
  await submitBookingAction(blockEditor, () => api.POST('/api/ops/create_block', { body }), '已占上这段时间，别人约不进来')
}

const detailEditor = useModalForm()
const { open: detailOpen, loading: detailLoading, saving: detailSaving } = detailEditor
const detail = ref<Appointment>()
const detailID = ref('')
const now = ref(Date.now())
let nowTimer: ReturnType<typeof setInterval> | undefined

// 散客的到店占用不带项目，照开着的单认颜色；认不出来（没有开单权限、单刚结）的画灰，不冒充剪发。
const walkInItems = ref<Record<string, string[]>>({})
const walkInColor = (walk: Walkin) => kindColor(walkInItems.value[walk.order_id] ?? [])

async function loadWalkInColors() {
  if (!can('order.create') || !walkIns.value.length) return
  const { data } = await api.POST('/api/ops/list_open_orders', { body: {} })
  if (!data) return
  walkInItems.value = Object.fromEntries(data.items.map(order => [order.id, order.items.filter(item => !item.removed_at).map(item => item.item_id)]))
}

const kindColor = (ids: string[]) => ids.length ? `var(--color-${kindOf(itemKinds.value, ids[0])})` : 'var(--color-goods)'

watch(walkIns, () => void loadWalkInColors())

function openDetail(id: string) {
  detailEditor.begin(() => {
    detailID.value = id
    detail.value = undefined
  })
  void loadDetail(id)
}

async function loadDetail(id: string) {
  await detailEditor.loadPost(
    () => api.POST('/api/ops/get_appointment', { body: { id } }),
    (data) => {
      detail.value = data
    }
  )
}

watch(detailOpen, (value) => {
  if (nowTimer) clearInterval(nowTimer)
  nowTimer = undefined
  if (value) {
    now.value = Date.now()
    nowTimer = setInterval(() => {
      now.value = Date.now()
    }, 30_000)
  }
})

onBeforeUnmount(() => {
  if (nowTimer) clearInterval(nowTimer)
})

// 还能操作的预约才有底栏：完成、取消、爽约以后只剩查看。
const detailActionable = computed(() => detail.value?.status === 'pending' || detail.value?.status === 'confirmed')
// 到店开单：今天、已确认、还没挂单的预约，能开单、能看顾客的人才有（收银页要读这位顾客，设计审查 P1-9）。待确认的先点确认。
const arrivalAllowed = computed(() => {
  const entry = detail.value
  return Boolean(entry?.customer && entry.kind === 'appointment' && entry.status === 'confirmed' && !entry.order_id && day.value === businessDate.value && can('order.create') && can('customer.view'))
})
const noShowAllowed = computed(() => {
  if (detail.value?.kind !== 'appointment' || detail.value.status !== 'confirmed') return false
  return now.value >= new Date(detail.value.starts_at).getTime()
})

function refreshDetail(id: string) {
  if (detailOpen.value && detailID.value === id) void loadDetail(id)
}

async function runDetailAction(call: (id: string) => Promise<{ data?: unknown, error?: unknown }>, successTitle: string) {
  const id = detail.value?.id
  if (!id) return
  await submitBookingAction(detailEditor, () => call(id), successTitle, { refreshId: id, close: false })
}

const confirmAppointment = () => runDetailAction(id => api.POST('/api/ops/confirm_appointment', { body: { id } }), '已确认')
const markNoShow = () => runDetailAction(id => api.POST('/api/ops/mark_no_show', { body: { id } }), '已标记爽约')
const cancelBlock = () => runDetailAction(id => api.POST('/api/ops/cancel_block', { body: { id } }), '已取消占位')

const rescheduleEditor = useModalForm()
const { open: rescheduleOpen, saving: rescheduleSaving } = rescheduleEditor
const reschedule = reactive({ date: '', start_time: '', end_time: '', staff_id: '', reason: '' })

function askReschedule() {
  if (!detail.value) return
  rescheduleEditor.begin(() => {
    Object.assign(reschedule, {
      date: storeCalendarDay(detail.value!.starts_at),
      start_time: storeTime(detail.value!.starts_at),
      end_time: '',
      staff_id: '',
      reason: ''
    })
  })
}

async function saveReschedule() {
  const id = detail.value?.id
  if (!id || timeError(reschedule.start_time) || timeError(reschedule.end_time)) return
  const body: components['schemas']['RescheduleAppointmentInput'] = {
    id,
    starts_at: storeInstant(reschedule.date, reschedule.start_time)
  }
  if (reschedule.end_time) body.ends_at = storeInstant(reschedule.date, reschedule.end_time)
  if (reschedule.staff_id) body.staff_id = reschedule.staff_id
  if (reschedule.reason.trim()) body.reason = reschedule.reason.trim()
  await submitBookingAction(rescheduleEditor, () => api.POST('/api/ops/reschedule_appointment', { body }), '已改约', { refreshId: id })
}

const cancelEditor = useModalForm()
const { open: cancelOpen, saving: cancelSaving } = cancelEditor
const cancel = reactive({ reason: '顾客取消', note: '' })
const cancelDisabled = computed(() => cancel.reason === '其他' && !cancel.note.trim())

function askCancel() {
  cancelEditor.begin(() => {
    Object.assign(cancel, { reason: '顾客取消', note: '' })
  })
}

async function saveCancel() {
  const id = detail.value?.id
  if (!id) return
  const body: components['schemas']['CancelAppointmentInput'] = { id, reason: cancel.reason as components['schemas']['CancelAppointmentInput']['reason'] }
  if (cancel.note.trim()) body.note = cancel.note.trim()
  await submitBookingAction(cancelEditor, () => api.POST('/api/ops/cancel_appointment', { body }), '已取消', { refreshId: id })
}

const completeEditor = useModalForm()
const { open: completeOpen, loading: completeLoading, saving: completeSaving } = completeEditor
const complete = reactive({ order_id: '' })
// 关联单不让人手抄单号：列出这位顾客这天已结的单，点一下选上（没有开单权限的人读不到单，只能直接完成）。
// 「这天」取页面正在看的营业日（预约就是从这天的表里点开的），不按预约时刻折算自然日：凌晨的预约属于前一个营业日。
const completeOrders = ref<Order[]>([])
const completeOrdersFailed = ref('')

function loadCompleteOrders(entry: Appointment) {
  completeOrders.value = []
  completeOrdersFailed.value = ''
  const customer = entry.customer
  if (!customer || !can('order.create') || !day.value) return
  const businessDate = day.value
  // 走弹窗自己的读取：关掉后迟到的结果不写回，没读完时「完成预约」也点不动。
  return completeEditor.load(async (current) => {
    const { data, error } = await api.POST('/api/ops/list_orders', {
      body: { customer_id: customer.id, business_date: businessDate, status: 'paid' }
    })
    if (!current()) return
    if (!data) {
      completeOrdersFailed.value = errorText(error)
      return
    }
    completeOrders.value = data.items
    // 只有一张时多半就是它，先选上。
    if (data.items.length === 1 && !complete.order_id) complete.order_id = data.items[0]!.id
  })
}

function orderLine(order: Order) {
  const names = order.items.filter(i => !i.removed_at).map(i => i.item_name).join('、') || '无项目'
  return `${storeTime(order.opened_at)} 开单 · ${names}`
}

function askComplete() {
  completeEditor.begin(() => {
    complete.order_id = ''
  })
  if (detail.value) void loadCompleteOrders(detail.value)
}

async function saveComplete() {
  const id = detail.value?.id
  if (!id) return
  const body: components['schemas']['CompleteAppointmentInput'] = { id }
  if (complete.order_id) body.order_id = complete.order_id
  await submitBookingAction(completeEditor, () => api.POST('/api/ops/complete_appointment', { body }), '已完成', { refreshId: id })
}

const eventRange = (event: AppointmentEvent) => event.from_starts_at && event.from_ends_at ? `${dateTimeText(event.from_starts_at)}–${dateTimeText(event.from_ends_at)}` : ''
const eventToRange = (event: AppointmentEvent) => `${dateTimeText(event.to_starts_at)}–${dateTimeText(event.to_ends_at)}`
const eventStaff = (event: AppointmentEvent) => event.from_staff ? `${event.from_staff.name} → ${event.to_staff.name}` : event.to_staff.name
const actorLabel = (actor: Actor) => actor.kind !== 'customer' || actor.name === '顾客本人' ? actor.name : `顾客 ${actor.name}`
</script>

<template>
  <div class="flex flex-col gap-4 sm:h-[calc(100dvh-9.5rem)] sm:min-h-96">
    <div class="flex shrink-0 flex-wrap items-center gap-x-2 gap-y-2">
      <!-- 翻日期的一组放在最前（日历的习惯：今天、前一天、后一天）；「今天」是按钮，已经在看今天时变灰；不和后面的灰字摘要挨着，免得读成「还没有人约今天」。 -->
      <div class="flex items-center gap-1">
        <UButton color="neutral" variant="ghost" size="sm" :disabled="!!day && day === businessDate" @click="goToday">今天</UButton>
        <UButton size="sm" icon="i-lucide-chevron-left" color="neutral" variant="ghost" aria-label="前一天" @click="moveDay(-1)" />
        <UButton size="sm" icon="i-lucide-chevron-right" color="neutral" variant="ghost" aria-label="后一天" @click="moveDay(1)" />
      </div>
      <DayPicker v-if="day" v-model="day" :title="dayTitle" label="营业日" data-testid="booking-day-title" />
      <p class="flex items-center gap-2 text-meta text-muted tabular-nums sm:ms-1" :class="dayEmpty && 'max-sm:hidden'" data-testid="booking-day-summary">
        <template v-if="!dayError">{{ daySummary }}</template>
        <span v-if="dayLate && !dayError" class="tag bg-tag-yellow">{{ dayLate }} 位未到店</span>
      </p>
      <span v-if="!phone && !dayError && staffColumns.length > 1" class="text-meta text-dimmed tabular-nums" data-testid="booking-staff-count">共 {{ staffColumns.length }} 位员工</span>
      <div class="ms-auto flex flex-wrap items-center gap-2 sm:gap-3">
        <div class="ms-auto flex items-center gap-3 sm:ms-0">
          <USwitch v-model="showCancelled" size="sm" label="显示已取消" class="shrink-0" />
          <span class="inline-flex size-4 shrink-0 items-center justify-center text-muted" role="status" aria-live="polite">
            <template v-if="loading">
              <UIcon name="i-lucide-loader-circle" class="size-4 animate-spin" aria-hidden="true" />
              <span class="sr-only">加载中</span>
            </template>
          </span>
          <PrimaryAction>
            <UButton class="shrink-0" @click="newBooking">新建预约</UButton>
          </PrimaryAction>
        </div>
      </div>
    </div>

    <div v-if="phone && !selfOnly && staffColumns.length > 1" class="people -mx-4 flex shrink-0 gap-1 overflow-x-auto px-4" role="group" aria-label="只看谁" data-testid="booking-people">
      <button
        v-for="person in [{ id: '', name: '全店' }, ...staffColumns]"
        :key="person.id"
        type="button"
        class="flex min-h-11 shrink-0 items-center gap-1 rounded-md px-3 text-sm font-medium"
        :class="person.id === (agendaStaff?.id ?? '') ? 'bg-picked text-picked-text' : 'text-muted hover:bg-hover hover:text-default'"
        :aria-pressed="person.id === (agendaStaff?.id ?? '')"
        @click="onlyStaff = person.id"
      >
        {{ person.name }}<span v-if="bookedCount.get(person.id)" class="tabular-nums opacity-80">{{ bookedCount.get(person.id) }}</span>
      </button>
    </div>

    <LoadError v-if="optionsError" title="预约页加载失败" :hint="optionsError" @retry="loadOptions()" />
    <LoadError v-else-if="dayError" title="当日预约加载失败" :hint="dayError" @retry="loadDay()" />
    <template v-else-if="businessDate && phone">
      <ListSkeleton v-if="loading && !appointments" :rows="5" />
      <EmptyState v-else-if="!staffColumns.length" title="还没有在职员工" />
      <template v-else>
        <!-- empty-state-exempt: 下面还有空档可以点，这里只说一句这天没人约 -->
        <p v-if="!agenda.some(row => row.kind === 'entry')" class="text-sm text-muted" data-testid="booking-day-empty">{{ agendaEmpty }}</p>
        <ol v-if="agenda.length" class="border-t border-default" role="list" data-testid="booking-agenda">
          <li v-for="row in agenda" :key="row.key" class="border-b border-default">
            <button v-if="row.kind === 'gap'" type="button" class="flex min-h-11 w-full items-center gap-3 text-left text-sm text-muted" :data-gap="clockText(row.start)" :aria-label="`${agendaStaff!.name} ${clockText(row.start)} 到 ${clockText(row.end)} 空着，新增`" @click="chooseSlot(agendaStaff!.id, clockText(row.start))">
              <span class="w-12 shrink-0 tabular-nums">{{ clockText(row.start) }}</span>
              <span class="flex-1">空到 {{ clockText(row.end) }}</span>
              <UIcon name="i-lucide-plus" class="size-5 shrink-0" aria-hidden="true" />
            </button>
            <component
              :is="row.item.entry ? 'button' : can('order.create') ? NuxtLinkComponent : 'div'"
              v-else
              v-bind="agendaAttrs(row.item)"
              class="flex min-h-16 w-full items-stretch gap-3 py-2 text-left"
              @click="row.item.entry && openDetail(row.item.entry.id)"
            >
              <span class="w-12 shrink-0 py-0.5 tabular-nums">
                <span class="block text-sm font-semibold">{{ clockText(row.start) }}</span>
                <span class="block text-meta text-muted">{{ clockText(row.end) }}</span>
              </span>
              <span class="w-1.5 shrink-0 rounded-full" :class="row.item.entry?.kind === 'block' && 'hatch'" :style="row.item.entry?.kind === 'block' ? undefined : { background: row.item.color }" aria-hidden="true" />
              <span class="min-w-0 flex-1 py-0.5">
                <span class="block text-base font-semibold break-words" :class="row.item.entry?.status === 'cancelled' && 'text-dimmed line-through'">{{ row.item.title }}</span>
                <span v-if="row.item.line" class="block text-sm" :class="row.item.entry?.status === 'no_show' ? 'text-ink-red' : 'text-muted'">{{ row.item.line }}</span>
              </span>
              <span v-if="!agendaStaff" class="shrink-0 py-0.5 text-sm text-muted">{{ row.item.staff.name }}</span>
            </component>
          </li>
        </ol>
      </template>
    </template>
    <div v-else-if="businessDate" ref="grid" class="box min-h-0 flex-1 scroll-ps-14 scroll-pt-11 overflow-auto p-0 pb-16" data-booking-grid>
      <div v-if="dayEmpty" class="pointer-events-none sticky top-16 left-0 z-40 flex h-0 justify-center">
        <!-- empty-state-exempt: 浮在空排班格子上的一张小纸条，格子本身还要能点 -->
        <p class="h-fit rounded-md bg-white px-3 py-2 text-meta text-muted shadow-paper" data-testid="booking-day-empty">
          {{ selfOnly ? '我这天还没有预约。点空白时段，或点「新建预约」' : '这天还没有预约。点空白时段，或右上角「新建预约」' }}
        </p>
      </div>
      <div class="flex min-w-max">
        <!-- 时间栏横滚时钉在左边，压在员工列（含列头）上面；右边框归时间栏，第一列员工不再画左框。 -->
        <div class="sticky left-0 z-30 w-14 shrink-0 border-e border-default bg-white" data-testid="booking-time-axis">
          <div class="sticky top-0 z-20 h-11 border-b border-default bg-white" />
          <div class="relative" :style="{ height: `${gridHeight}px` }">
            <div v-if="nowTop !== null" class="absolute right-2 z-10 -translate-y-1/2 bg-white px-0.5 text-xs font-semibold text-primary tabular-nums" :style="{ top: `${nowTop}px` }" data-testid="booking-now">{{ nowText }}</div>
            <div
              v-for="slot in hourSlots"
              :key="slot.minutes"
              class="absolute right-2 text-xs text-muted tabular-nums"
              :class="[slot.top === 0 ? 'translate-y-0.5' : '-translate-y-1/2', nowTop !== null && Math.abs(slot.top - nowTop) < 16 && 'invisible']"
              :style="{ top: `${slot.top}px` }"
            >
              {{ slot.label }}
            </div>
          </div>
        </div>
        <div v-for="(person, index) in staffColumns" :key="person.id" class="w-32 shrink-0 grow border-default" :class="index ? 'border-l' : ''" :data-staff-column="person.id">
          <div class="sticky top-0 z-20 flex h-11 items-center gap-2 border-b border-default bg-white px-2" :title="person.name" data-testid="booking-column-head">
            <span class="min-w-0 truncate text-sm font-medium">{{ staffOptionLabel(person) }}</span>
            <span class="ms-auto shrink-0 text-meta text-muted tabular-nums">{{ bookedCount.get(person.id) ?? 0 }} 约</span>
          </div>
          <div class="relative" :style="{ height: `${gridHeight}px` }">
            <template v-if="person.active">
              <button
                v-for="slot in slots"
                :key="slot.minutes"
                type="button"
                class="grid-cell absolute inset-x-0 border-t hover:bg-hover"
                :class="slot.minutes % 60 === 0 ? 'border-default' : 'border-default/40'"
                :style="{ top: `${slot.top}px`, height: `${SLOT_HEIGHT}px` }"
                :data-slot-staff="person.id"
                :data-slot-time="slot.label"
                :aria-label="`${person.name} ${slot.label} 新增`"
                @click="chooseSlot(person.id, slot.label)"
              />
            </template>
            <div v-if="nowTop !== null" class="pointer-events-none absolute inset-x-0 border-t-2 border-primary" :style="{ top: `${nowTop}px` }" aria-hidden="true" />
            <button
              v-for="entry in visibleEntries(person.id)"
              :key="entry.id"
              type="button"
              class="grid-cell absolute z-10 flex flex-col justify-start overflow-hidden rounded-md px-2 py-1 text-left text-xs text-ink"
              :title="`${storeTime(entry.starts_at)}–${storeTime(entry.ends_at)}`"
              :class="entryClass(entry)"
              :style="{ ...entryStyle(entry, person.id, entry.id), '--kind': kindColor(entry.items.map(item => item.item_id)) }"
              :data-entry="entry.id"
              :data-entry-status="entry.status"
              :data-entry-kind="entry.kind"
              @click.stop="openDetail(entry.id)"
            >
              <span class="block text-sm font-medium" :class="nameClass(person.id, entry.id)">{{ entryTitle(entry) }}</span>
              <span v-if="entryLine(entry)" class="block truncate" :class="entry.status === 'no_show' ? 'text-ink-red' : serving(entry) ? '' : 'text-muted'">{{ entryLine(entry) }}</span>
              <span class="sr-only">{{ storeTime(entry.starts_at) }}–{{ storeTime(entry.ends_at) }} · {{ statusLabels[entry.status] }}</span>
            </button>
            <component
              :is="can('order.create') ? NuxtLinkComponent : 'div'"
              v-for="walk in visibleWalkIns(person.id)"
              :key="walkInKey(walk)"
              :to="can('order.create') ? `/cashier?order=${walk.order_id}` : undefined"
              class="entry entry-serving absolute z-10 flex flex-col justify-start overflow-hidden rounded-md px-2 py-1 text-left text-xs text-ink"
              :title="`${storeTime(walk.starts_at)}–${storeTime(walk.ends_at)}`"
              :style="{ ...entryStyle(walk, person.id, walkInKey(walk)), '--kind': walkInColor(walk) }"
              :data-walkin="walk.order_id"
            >
              <span class="block text-sm font-medium" :class="nameClass(person.id, walkInKey(walk))">{{ walkInTitle(walk) }}</span>
              <span class="block truncate">到店 · 服务中</span>
              <span class="sr-only">{{ storeTime(walk.starts_at) }}–{{ storeTime(walk.ends_at) }}</span>
            </component>
          </div>
        </div>
        <EmptyState v-if="!staffColumns.length" class="px-6" title="还没有在职员工" />
      </div>
    </div>

    <UModal v-model:open="chooserOpen" title="新增预约" :description="`${chooserStaffName} · ${day} ${chooser.time}`">
      <template #body>
        <!-- 两个去向做成整行选项（照 Fresha 的新增菜单）：图标、名称、一句说明。 -->
        <div class="-my-2 space-y-2">
          <button
            v-for="choice in [
              { label: '代约', hint: '替顾客约这个时段，到店后开单', icon: 'i-lucide-calendar-plus', kind: 'booking' as const },
              { label: '私约占位', hint: '员工自己约的客或私事，先占住时段', icon: 'i-lucide-lock', kind: 'block' as const }
            ]"
            :key="choice.label"
            type="button"
            :aria-label="choice.label"
            :aria-describedby="`chooser-${choice.label}`"
            class="flex w-full items-center gap-4 rounded-card px-4 py-4 text-left transition-colors hover:bg-hover pointer-coarse:bg-hover focus-visible:outline-2 focus-visible:outline-primary"
            @click="pickSlotAction(choice.kind)"
          >
            <UIcon :name="choice.icon" class="size-5 shrink-0 text-muted" aria-hidden="true" />
            <span class="min-w-0 flex-1">
              <span class="block text-sm font-semibold text-highlighted">{{ choice.label }}</span>
              <span :id="`chooser-${choice.label}`" class="mt-0.5 block text-sm text-muted">{{ choice.hint }}</span>
            </span>
            <UIcon name="i-lucide-chevron-right" class="size-4 shrink-0 text-dimmed" aria-hidden="true" />
          </button>
        </div>
      </template>
    </UModal>

    <FormModal v-model:open="bookingOpen" :title="bookingTitle" :description="formDescription(bookingDay)" submit-label="约上" :loading="bookingSaving" :blocked="customerBlocked" @submit="saveBooking">
      <UFormField v-if="bookingScope === 'store'" label="发型师"><USelect v-model="booking.staff_id" :items="activeStaffItems" aria-label="发型师" class="w-full" /></UFormField>
      <div class="grid grid-cols-1 gap-4 sm:grid-cols-2">
        <UFormField label="开始时间" :error="timeError(booking.start_time)"><TimeInput v-model="booking.start_time" aria-label="开始时间" class="w-full" /></UFormField>
        <UFormField label="结束时间" hint="选填" :error="bookingEndError"><TimeInput v-model="booking.end_time" aria-label="结束时间" class="w-full" /></UFormField>
      </div>
      <UFormField label="项目">
        <div v-if="bookableItems.length" class="space-y-3">
          <div class="flex flex-wrap gap-0.5 pointer-coarse:gap-y-3">
            <button v-for="item in shownItems" :key="item.id" type="button" role="checkbox" :aria-checked="itemChecked(item.id)" class="inline-flex min-h-8 items-center rounded-md px-3 py-1 text-meta transition-colors pointer-coarse:min-h-11" :class="itemChecked(item.id) ? 'bg-picked text-picked-text' : 'text-default hover:bg-hover'" @click="toggleItem(item.id, !itemChecked(item.id))">
              <UIcon v-if="itemChecked(item.id)" name="i-lucide-check" class="me-1 size-4" aria-hidden="true" />{{ item.name }}<span v-if="item.duration_minutes" class="ms-1 text-muted tabular-nums">{{ item.duration_minutes }} 分钟</span>
            </button>
          </div>
          <template v-if="bookableItems.length > shownItems.length || itemQuery">
            <UInput v-model="itemQuery" icon="i-lucide-search" placeholder="搜全部项目" aria-label="搜索项目" class="w-full" />
            <div v-if="itemMatches.length" class="flex flex-wrap gap-0.5 pointer-coarse:gap-y-3">
              <button v-for="item in itemMatches" :key="item.id" type="button" role="checkbox" :aria-checked="itemChecked(item.id)" class="inline-flex min-h-8 items-center rounded-md px-3 py-1 text-meta transition-colors pointer-coarse:min-h-11" :class="itemChecked(item.id) ? 'bg-picked text-picked-text' : 'text-default hover:bg-hover'" @click="toggleItem(item.id, !itemChecked(item.id))">
                <UIcon v-if="itemChecked(item.id)" name="i-lucide-check" class="me-1 size-4" aria-hidden="true" />{{ item.name }}<span v-if="item.duration_minutes" class="ms-1 text-muted tabular-nums">{{ item.duration_minutes }} 分钟</span>
              </button>
            </div>
            <EmptyState v-else-if="itemQuery.trim()" title="没有这个项目" />
          </template>
        </div>
        <EmptyState v-else title="没有可预约的服务项目" />
      </UFormField>
      <UFormField label="顾客">
        <div v-if="selectedCustomer" class="flex items-center gap-3 rounded-card bg-elevated px-3 py-2">
          <p class="min-w-0 flex-1 truncate text-sm"><span class="font-medium">{{ customerLabel(selectedCustomer) }}</span><span v-if="selectedCustomer.phone" class="text-muted tabular-nums"> · {{ selectedCustomer.phone }}</span></p>
          <UButton color="neutral" variant="ghost" icon="i-lucide-repeat" size="sm" class="text-muted hover:text-default" @click="selectedCustomer = null">换一位</UButton>
        </div>
        <CustomerPicker v-else-if="!newCustomer" ref="customerPicker" mode="list" @picked="pickCustomer" @create="startNewCustomer" />
        <div v-else class="space-y-2">
          <div class="grid grid-cols-2 gap-2">
            <UInput v-model="booking.customer_name" autofocus aria-label="姓名" placeholder="新顾客姓名" class="w-full" />
            <UInput v-model="booking.customer_phone" aria-label="手机号" placeholder="新顾客手机号" inputmode="tel" class="w-full" />
          </div>
          <UButton size="sm" color="neutral" variant="ghost" icon="i-lucide-search" @click="findCustomer">找老顾客</UButton>
        </div>
      </UFormField>
      <UFormField label="备注"><UInput v-model="booking.note" :maxlength="200" aria-label="备注" class="w-full" /></UFormField>
    </FormModal>

    <FormModal v-model:open="blockOpen" title="私约占位" :description="formDescription(blockDay)" submit-label="占住" :loading="blockSaving" @submit="saveBlock">
      <UFormField v-if="bookingScope === 'store'" label="员工"><USelect v-model="blockForm.staff_id" :items="activeStaffItems" aria-label="员工" class="w-full" /></UFormField>
      <div class="grid grid-cols-1 gap-4 sm:grid-cols-2">
        <UFormField label="开始时间" :error="timeError(blockForm.start_time)"><TimeInput v-model="blockForm.start_time" aria-label="开始时间" class="w-full" /></UFormField>
        <UFormField label="结束时间" :error="blockEndError"><TimeInput v-model="blockForm.end_time" aria-label="结束时间" class="w-full" /></UFormField>
      </div>
      <UFormField label="备注"><UInput v-model="blockForm.note" :maxlength="200" aria-label="备注" class="w-full" /></UFormField>
    </FormModal>

    <!-- 预约详情（侧滑）：后面不变暗，能接着点时间轴上的别的预约；顶上是顾客和时间，往下属性、状态变化，按钮在底栏。 -->
    <USlideover v-model:open="detailOpen" :modal="false" title="预约详情" :description="detail ? `${detail.staff.name} · ${rangeText(detail.starts_at, detail.ends_at)}` : '加载中'">
      <template #body>
        <ListSkeleton v-if="detailLoading" :rows="4" />
        <div v-else-if="detail" class="space-y-6" data-appointment-detail :data-detail-id="detail.id" :data-detail-status="detail.status">
          <div class="flex items-center gap-3">
            <div class="min-w-0 flex-1">
              <p class="truncate text-base font-semibold">
                <CustomerPeek v-if="detail.kind !== 'block' && detail.customer?.name && can('customer.view')" :customer-id="detail.customer.id">
                  <button type="button" class="hover:underline focus-visible:underline" aria-haspopup="dialog" data-detail-customer>{{ detail.customer.name }}</button>
                </CustomerPeek>
                <span v-else data-detail-customer>{{ detail.kind === 'block' ? '私约占位' : (detail.customer?.name || UNNAMED_CUSTOMER) }}</span>
              </p>
              <p v-if="detail.customer?.phone" class="text-meta text-muted tabular-nums">{{ detail.customer.phone }}</p>
            </div>
            <span v-if="serving(detail)" class="tag bg-tag-gray" data-testid="detail-serving">服务中</span>
            <span v-else class="tag" :class="statusTag[detail.status]">{{ statusLabels[detail.status] }}</span>
          </div>

          <dl class="props -mx-2">
            <dt>类型</dt>
            <dd>{{ kindLabels[detail.kind] }}</dd>
            <dt>时间</dt>
            <dd class="tabular-nums">{{ rangeText(detail.starts_at, detail.ends_at) }}</dd>
            <dt>发型师</dt>
            <dd>{{ detail.staff.name }}</dd>
            <template v-if="detail.items.length">
              <dt>项目</dt>
              <dd>{{ detail.items.map(item => item.duration_minutes ? `${item.name} ${item.duration_minutes} 分钟` : item.name).join('、') }}</dd>
            </template>
            <dt>预约人</dt>
            <dd data-detail-created-by :data-actor-kind="detail.created_by.kind">{{ actorLabel(detail.created_by) }}<span class="ms-1 text-muted tabular-nums">{{ dateTimeText(detail.created_at) }}</span></dd>
            <template v-if="detail.order_id">
              <dt>收银单</dt>
              <dd>
                <NuxtLink v-if="can('order.create') && detail.order?.status === 'open'" :to="`/cashier?order=${detail.order.id}`" class="tap-area inline-flex items-center underline" data-testid="booking-order-link">在做，去收银</NuxtLink>
                <template v-else-if="detail.order">{{ detail.order.status === 'open' ? '在做' : linkedOrderText(detail) }}</template>
                <template v-else>已关联收银单</template>
              </dd>
            </template>
            <template v-if="detail.note">
              <dt>备注</dt>
              <dd class="said">{{ detail.note }}</dd>
            </template>
          </dl>

          <section>
            <h2 class="mb-1 text-sm text-muted">状态变化</h2>
            <ol class="divide-y divide-default">
              <li v-for="event in detail.events" :key="event.id" class="py-2 text-sm" data-event-row :data-event-kind="event.kind">
                <p data-event-actor :data-actor-kind="event.actor.kind">
                  <span class="font-medium">{{ eventLabels[event.kind] }}</span>
                  <span class="text-muted"> · {{ actorLabel(event.actor) }} · </span><span class="text-muted tabular-nums">{{ dateTimeText(event.created_at) }}</span>
                </p>
                <p class="text-meta text-muted tabular-nums">
                  <template v-if="event.from_starts_at">{{ eventRange(event) }} → </template>{{ eventToRange(event) }}
                </p>
                <p v-if="event.from_staff" class="text-meta text-muted">发型师 {{ eventStaff(event) }}</p>
                <p v-if="event.reason" class="text-meta text-muted">原因：{{ event.reason }}</p>
                <p v-if="event.note" class="said text-meta text-muted">{{ event.note }}</p>
              </li>
            </ol>
          </section>
        </div>
      </template>
      <template v-if="detail && !detailLoading && detailActionable" #footer>
        <div class="flex w-full flex-wrap items-center gap-2">
          <UButton v-if="detail.kind === 'appointment'" color="error" variant="ghost" @click="askCancel">取消</UButton>
          <UButton v-if="detail.kind === 'block' && detail.status === 'confirmed'" color="error" variant="ghost" icon="i-lucide-x" :loading="detailSaving" @click="cancelBlock">取消占位</UButton>
          <UButton v-if="detail.kind === 'appointment' && detail.status === 'confirmed' && noShowAllowed" color="error" variant="ghost" icon="i-lucide-user-x" :loading="detailSaving" @click="markNoShow">记爽约</UButton>
          <div class="ms-auto flex gap-2">
            <UButton v-if="detail.kind === 'appointment'" color="neutral" variant="ghost" icon="i-lucide-calendar-clock" @click="askReschedule">改约</UButton>
            <UButton v-if="detail.kind === 'appointment' && detail.status === 'pending'" :loading="detailSaving" @click="confirmAppointment">确认</UButton>
            <UButton v-if="detail.kind === 'appointment' && detail.status === 'confirmed'" :color="arrivalAllowed ? 'neutral' : 'primary'" :variant="arrivalAllowed ? 'ghost' : 'solid'" icon="i-lucide-check" :loading="detailSaving" @click="askComplete">完成</UButton>
            <UButton v-if="arrivalAllowed" :to="`/cashier?open=appointment&appointment=${detail.id}`" data-testid="booking-arrive">到店开单</UButton>
          </div>
        </div>
      </template>
    </USlideover>

    <FormModal v-model:open="rescheduleOpen" title="改约预约" :description="selfOnly ? formDescription(reschedule.date) : undefined" submit-label="改约" :loading="rescheduleSaving" @submit="saveReschedule">
      <UFormField label="开始日期"><DateInput v-model="reschedule.date" aria-label="改约日期" class="w-full" /></UFormField>
      <div class="grid grid-cols-1 gap-4 sm:grid-cols-2">
        <UFormField label="开始时间" :error="timeError(reschedule.start_time)"><TimeInput v-model="reschedule.start_time" aria-label="开始时间" class="w-full" /></UFormField>
        <UFormField label="结束时间" :error="timeError(reschedule.end_time)"><TimeInput v-model="reschedule.end_time" aria-label="结束时间" class="w-full" /></UFormField>
      </div>
      <UFormField v-if="bookingScope === 'store'" label="发型师"><USelect v-model="reschedule.staff_id" :items="activeStaffItems" placeholder="保持原发型师" aria-label="发型师" class="w-full" /></UFormField>
      <UFormField label="改约说明"><UInput v-model="reschedule.reason" :maxlength="200" aria-label="改约说明" class="w-full" /></UFormField>
    </FormModal>

    <FormModal
      v-model:open="cancelOpen"
      title="取消预约"
      cancel-label="返回"
      submit-label="取消预约"
      submit-color="error"
      :blocked="cancelDisabled ? '选了「其他」要写一句说明' : ''"
      :loading="cancelSaving"
      @submit="saveCancel"
    >
      <UFormField label="取消原因"><USelect v-model="cancel.reason" :items="cancelReasonItems" aria-label="取消原因" class="w-full" /></UFormField>
      <UFormField label="说明" :required="cancel.reason === '其他'"><UInput v-model="cancel.note" :maxlength="200" aria-label="说明" class="w-full" /></UFormField>
    </FormModal>

    <FormModal
      v-model:open="completeOpen"
      title="完成预约"
      :has-body="!!(can('order.create') && detail?.customer)"
      body-class=""
      submit-label="完成预约"
      :loading="completeSaving"
      :disabled="completeLoading"
      @submit="saveComplete"
    >
      <div class="space-y-2" data-testid="complete-orders">
        <p class="text-sm text-muted">关联当日订单（选填）</p>
        <ListView :loading="completeLoading" :error="completeOrdersFailed" :empty="!completeOrders.length" :rows="2" error-title="当日订单加载失败" empty-title="这位顾客这天还没有结账的单，可以先直接完成。" @retry="detail && loadCompleteOrders(detail)">
          <!-- 至多选一张、再点一下取消：用切换按钮（aria-pressed），不用不能取消的单选。 -->
          <div role="group" aria-label="关联的单" class="-mx-2">
            <button
              v-for="order in completeOrders"
              :key="order.id"
              type="button"
              :aria-pressed="complete.order_id === order.id"
              :data-order-id="order.id"
              class="flex w-full items-center gap-3 rounded-md px-2 py-2 text-start text-sm hover:bg-hover focus-visible:outline-2 focus-visible:outline-primary"
              :class="complete.order_id === order.id ? 'bg-selected' : ''"
              @click="complete.order_id = complete.order_id === order.id ? '' : order.id"
            >
              <UIcon :name="complete.order_id === order.id ? 'i-lucide-circle-check' : 'i-lucide-circle'" class="size-4 shrink-0" :class="complete.order_id === order.id ? 'text-default' : 'text-dimmed'" aria-hidden="true" />
              <span class="min-w-0 flex-1 truncate">{{ orderLine(order) }}</span>
              <span class="shrink-0 tabular-nums">{{ yuan(order.net) }}</span>
            </button>
          </div>
        </ListView>
      </div>
    </FormModal>
  </div>
</template>

<style scoped>
.entry {
  box-shadow: inset 5px 0 0 var(--kind, transparent), inset 0 0 0 1px var(--ui-border-accented);
  padding-inline-start: 12px;
}

/* 上色：走过的时间是深染，剩下的是浅染。 */
.entry-serving {
  background: linear-gradient(to bottom, var(--kind) var(--progress), color-mix(in srgb, var(--kind) 30%, white) var(--progress));
  box-shadow: none;
}

.entry-late {
  background: var(--color-notice);
  box-shadow: inset 5px 0 0 var(--kind), inset 0 0 0 1px var(--color-ink-yellow);
}
</style>
