<script setup lang="ts">
import type { components } from '~/utils/api'
import type { CustomerGlance } from '~/composables/useCustomerGlance'
import { boardEnd, businessDayOf, clockMinutes, clockText, dayInstant, dayMinutes, formMinutes, type BoardRow, type BoardTone } from '~/utils/bookingBoard'
import { NuxtLink } from '#components'

definePageMeta({ permission: 'booking.manage', title: '预约', canvas: true })

type Appointment = components['schemas']['Appointment']
type AppointmentEvent = components['schemas']['AppointmentEvent']
type Order = components['schemas']['Order']
type Actor = components['schemas']['AppointmentActor']
type Customer = components['schemas']['Customer']
type Item = components['schemas']['Item']
type StaffOption = components['schemas']['StaffOption']
type Walkin = components['schemas']['WalkinOccupancyView']

const api = useApi()
const toast = useToast()
const route = useRoute()
const router = useRouter()
const { can, grant, me } = useMe()
const bookingScope = computed(() => grant('booking.manage')?.scope)
const selfOnly = computed(() => bookingScope.value === 'self')

// 员工选项给的是全店名单，不代表能查看或代约全店。列、计数和三个表单都按预约权限取人。
const inBookingScope = (staffID: string) => bookingScope.value === 'store' || (selfOnly.value && staffID === me.value?.staff.id)
const formDescription = (date: string) => selfOnly.value ? `${me.value?.staff.name}（本人），${date}` : `日期 ${date}`
const endTimeError = (start: string, end: string) => timeError(end) ?? (end && start && !timeError(start) && formMinutes(end, dayEnd.value, true) <= formMinutes(start, dayEnd.value) ? '结束时间要晚于开始时间' : undefined)

const SLOT_MINUTES = 15

const statusLabels: Record<Appointment['status'], string> = {
  pending: '待确认',
  confirmed: '已确认',
  completed: '完成',
  cancelled: '已取消',
  no_show: '爽约'
}
const eventLabels: Record<AppointmentEvent['kind'], string> = {
  create: '创建',
  reschedule: '改约',
  confirm: '确认',
  complete: '完成',
  cancel: '取消',
  no_show: '爽约'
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

// 一条预约现在怎样：色块的颜色、读屏那句和手机清单都从这里取。
function toneOf(entry: Appointment): BoardTone {
  if (entry.status === 'cancelled' || entry.status === 'no_show') return 'gone'
  if (entry.kind === 'block') return 'hold'
  if (serving(entry)) return 'serving'
  if (lateMinutes(entry)) return 'late'
  if (entry.status === 'completed') return 'settled'
  return entry.status === 'pending' ? 'pending' : 'booked'
}

function stateText(entry: Appointment) {
  if (entry.kind === 'block') return entry.status === 'cancelled' ? '已取消' : ''
  if (serving(entry)) return servingText(entry)
  if (lateMinutes(entry)) return lateCustomerText(lateMinutes(entry))
  if (entry.status === 'completed') return entry.order_id ? linkedOrderText(entry) : '已完成'
  return statusLabels[entry.status]
}

// 原定结束时间过了还在做。
function overText(span: { ends_at: string }) {
  const over = day.value === businessDate.value ? Math.floor((nowClock.value - Date.parse(span.ends_at)) / 60_000) : 0
  return over > 0 ? `超时 ${over} 分钟` : ''
}

const servingText = (span: { ends_at: string }) => [overText(span), '服务中'].filter(Boolean).join('，')

// 块里第二行：项目；颜色之外还要说清楚的（待确认、爽约、取消）写在前面。占位写备注。
function entryLine(entry: Appointment) {
  if (entry.kind === 'block') return entry.note ?? ''
  const state = entry.status === 'pending' && !lateMinutes(entry) ? '待确认' : toneOf(entry) === 'gone' ? statusLabels[entry.status] : ''
  // 爽约、取消的只写状态：块窄，项目点开看。
  if (toneOf(entry) === 'gone') return state
  return [state, entryItems(entry)].filter(Boolean).join('，')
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
// 跨日时间：次日这个钟点之前还算前一天。
const dayEnd = ref('00:00')
const defaultMinutes = ref(60)
const staffOptions = ref<StaffOption[]>([])
const staff = computed(() => staffOptions.value.filter(person => inBookingScope(person.id)))
const items = ref<Item[]>([])
const appointments = ref<components['schemas']['AppointmentList'] | null>(null)
const entries = computed(() => appointments.value?.entries.filter(entry => inBookingScope(entry.staff.id)) ?? [])
// 没预约、直接到店开了单的：按单上项目算出的占用，只有今天有（后端按当前营业日算）。
const walkIns = computed(() => appointments.value?.walk_ins.filter(walk => inBookingScope(walk.staff.id)) ?? [])
// 刚看过预约页：先摆上次的今天，loadOptions 读到后再把这一天重读一遍。
const keptOptions = useKept('booking-options', { businessDate, staffOptions, items })
day.value = businessDate.value
const keptDay = useKept('booking-day', { appointments, hours, dayEnd, defaultMinutes }, () => [day.value])
const dayAction = useGuardedAction()
const { busy: loading } = dayAction
const showCancelled = ref(false)
const initGuard = useRequestGuard()
const todayGuard = useRequestGuard()
// 手机上一人一列一屏放不下两个人，改成按时间排的清单（见模板里的 booking-agenda）。
const phone = usePhone()

// 同一天的起止只写一次日期：「11月25日 14:00–15:30」。
function rangeText(start: string, end: string) {
  const a = storeClock(start)
  const b = storeClock(end)
  return a.day === b.day ? `${storeDateTime(start)}–${b.time}` : `${storeDateTime(start)}–${storeDateTime(end)}`
}

const openMinutes = computed(() => clockMinutes(hours.value.open))
const closeMinutes = computed(() => clockMinutes(hours.value.close))
// 表画到几点：有加班的约，或关门了还在做，才往后延。占位不算。
const boardTo = computed(() => {
  const ends = entries.value.filter(entry => entry.kind === 'appointment' && toneOf(entry) !== 'gone').map(entry => entrySpan(entry).end)
  const working = [...entries.value.filter(serving), ...walkIns.value]
  ends.push(...walkIns.value.map(walk => entrySpan(walk).end))
  if (viewingToday.value && working.length) ends.push(dayMinutes(day.value, nowClock.value) + 1)
  return boardEnd(closeMinutes.value, Math.max(0, ...ends), dayEnd.value)
})
const overtime = (end: number) => end > closeMinutes.value
const overtimeNote = computed(() => `超过营业时间（${hours.value.close} 关门），算加班`)
const heldOrder = ref<string[]>([])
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
  // 没设岗位也不排轮牌的（多半是老板）平时不接客，放最后；读不到岗位时不动。
  const serves = new Set(onWall(floor.value).map(person => person.staff.id))
  const rank = (person: StaffOption) => busy.has(person.id) ? 0 : !serves.size || serves.has(person.id) ? 1 : 2
  // 拖着改过约：这天的行照当时的次序留住，不因为谁从有约变成没约就整张表换位置。
  const held = (person: StaffOption) => {
    const at = heldOrder.value.indexOf(person.id)
    return at < 0 ? Infinity : at
  }
  return people.toSorted((a, b) => (heldOrder.value.length && held(a) !== held(b) ? held(a) - held(b) : rank(a) - rank(b)))
})
const bookableItems = computed(() => items.value.filter(item => item.active && item.kind === 'service' && item.bookable))

// 代约弹窗的项目：常用的几个平铺摆前面，其余靠搜。
// 常用 = 近 30 天做得多的（要 report.view）；看不到报表就取项目列表里排前面的。
const { times: itemTimes, load: loadItemTimes } = useItemTimes()
const itemQuery = ref('')
const itemMatches = computed(() => searchItems(bookableItems.value, itemQuery.value))
// 搜的时候列搜到的，已选的跟在后面：提交之前一直看得见选了哪些。
const shownItems = computed(() => {
  if (!itemQuery.value.trim()) return commonItems(bookableItems.value, itemTimes.value, booking.item_ids)
  const found = itemMatches.value
  return [...found, ...bookableItems.value.filter(item => booking.item_ids.includes(item.id) && !found.includes(item))]
})
const activeStaffItems = computed(() => staff.value.filter(person => person.active).map(person => ({ label: person.name, value: person.id })))

// 右下角的统计：没取消的预约，占位不算；没约直接来的按单算，一张单两位员工做也算一位。
const dayBooked = computed(() => [...bookedCount.value.values()].reduce((sum, n) => sum + n, 0))
const walkInOrders = computed(() => new Set(walkIns.value.map(walk => walk.order_id)).size)
const daySummary = computed(() => {
  const live = entries.value.filter(entry => entry.kind === 'appointment')
  const count = (hit: (entry: Appointment) => boolean) => live.filter(hit).length
  return [
    [`${selfOnly.value ? '本人' : ''}预约`, dayBooked.value],
    ['直接到店', walkInOrders.value],
    ['完成', count(entry => toneOf(entry) === 'settled')],
    ['爽约', count(entry => entry.status === 'no_show')]
  ].filter(([, n], i) => n || !i).map(part => part.join(' ')).join('，')
})

// 这天的顾客里谁过敏：写在色块姓名前。没读到要写明，不能看着像都没有。
const allergic = ref(new Set<string>())
const allergyFailed = ref(false)
const allergyGuard = useRequestGuard()
const CUSTOMER_BATCH = 200

async function loadAllergies() {
  const current = allergyGuard.next()
  const ids = [...new Set([...entries.value, ...walkIns.value].map(row => row.customer?.id).filter((id): id is string => !!id))]
  if (!can('customer.view') || !ids.length) {
    allergyFailed.value = false
    return
  }
  const batches = Array.from({ length: Math.ceil(ids.length / CUSTOMER_BATCH) }, (_, i) => ids.slice(i * CUSTOMER_BATCH, (i + 1) * CUSTOMER_BATCH))
  const results = await Promise.all(batches.map(ids => api.POST('/api/ops/get_customers', { body: { ids } })))
  if (!current()) return
  allergyFailed.value = results.some(result => !result.data)
  // 没读全就只加不减，读到过的过敏不收回。
  allergic.value = new Set([
    ...(allergyFailed.value ? allergic.value : []),
    ...results.flatMap(result => result.data?.items ?? []).filter(customer => customer.active_safety_labels.some(label => label.kind === 'allergy')).map(customer => customer.id)
  ])
}

watch(appointments, value => value && void loadAllergies())
const isAllergic = (customer: { id: string } | null, tone: BoardTone) => tone !== 'settled' && tone !== 'gone' && !!customer && allergic.value.has(customer.id)

const agendaEmpty = computed(() => {
  return agendaStaff.value && !selfOnly.value ? `${agendaStaff.value.name}暂无预约` : '暂无预约'
})

// 清单一行点了去哪：预约开详情，到店占用去收银这张单（没有开单权限的只能看）。
function agendaAttrs(item: AgendaItem) {
  if (item.entry) return { 'type': 'button', 'data-entry': item.entry.id, 'data-entry-status': item.entry.status, 'data-entry-kind': item.entry.kind, 'data-entry-staff': item.staff.id }
  const order = item.walkIn!.order_id
  return { 'data-walkin': order, ...(can('order.create') ? { to: `/cashier?order=${order}` } : {}) }
}

// 每位员工当天没取消的预约数，占位不算：合计写在表下面，手机上写在选人的按钮里。
const bookedCount = computed(() => {
  const counts = new Map<string, number>()
  for (const entry of entries.value) {
    if (entry.kind === 'appointment' && entry.status !== 'cancelled') counts.set(entry.staff.id, (counts.get(entry.staff.id) ?? 0) + 1)
  }
  return counts
})

const visibleEntries = (staffID: string) => entries.value.filter(entry => entry.staff.id === staffID && (showCancelled.value || entry.status !== 'cancelled'))
const visibleWalkIns = (staffID: string) => walkInsByStaff.value.get(staffID) ?? []
const walkInTitle = (walk: Walkin) => walk.customer ? walk.customer.name || UNNAMED_CUSTOMER : UNIDENTIFIED_CUSTOMER
const walkInKey = (walk: Walkin) => `walk-${walk.order_id}-${walk.starts_at}`

// 到店占用和预约块一样画成「服务中」；点开去收银这张单。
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
  tone: BoardTone
  state: string
  entry?: Appointment
  walkIn?: Walkin
}

const agenda = computed(() => {
  const people = agendaStaff.value ? [agendaStaff.value] : staffColumns.value
  const items = people.flatMap((person): AgendaItem[] => [
    ...visibleEntries(person.id).map(entry => ({
      key: entry.id, ...entrySpan(entry), title: entryTitle(entry), line: entry.kind === 'block' ? entry.note ?? '' : entryItems(entry), state: stateText(entry), tone: toneOf(entry), staff: entry.staff, entry
    })),
    ...visibleWalkIns(person.id).map(walk => ({
      key: `${walkInKey(walk)}-${person.id}`, ...entrySpan(walk), title: walkInTitle(walk), line: walkInItems.value[walk.order_id] ?? '直接到店', state: `到店，${servingText(walk)}`, tone: 'serving' as const, staff: walk.staff, walkIn: walk
    }))
  ])
  // 空档只给在职的一位算；今天从现在往后，取整到下一刻钟。
  const from = day.value === businessDate.value
    ? Math.max(openMinutes.value, Math.ceil(dayMinutes(day.value, nowClock.value) / SLOT_MINUTES) * SLOT_MINUTES)
    : openMinutes.value
  return agendaRows(items, agendaStaff.value?.active ? { from, to: closeMinutes.value } : null)
})

// 从这天零点起第几分钟到第几分钟；过了零点的接着往后数。
function entrySpan(entry: Pick<Appointment, 'starts_at' | 'ends_at'>) {
  const start = dayMinutes(day.value, entry.starts_at)
  return { start, end: Math.max(start + 1, dayMinutes(day.value, entry.ends_at)) }
}

// 在排班表上画在哪，和悬停时写的真实钟点。
const drawn = (entry: Pick<Appointment, 'starts_at' | 'ends_at'>) => boardSpan(entrySpan(entry), openMinutes.value, boardTo.value)
const timeText = (entry: Pick<Appointment, 'starts_at' | 'ends_at'>) => `${storeTime(entry.starts_at)} 到 ${storeTime(entry.ends_at)}`

// —— 排班表 ——
// 今天各人在不在岗；没有轮牌权限时读不到，就只写约了几位。
const { floor, load: loadFloor } = useStaffFloor()
const viewingToday = computed(() => !!day.value && day.value === businessDate.value)

function dutyOf(staffID: string) {
  if (!viewingToday.value || !floor.value) return ''
  const turns = floor.value.queues.flatMap(queue => queue.entries.filter(turn => turn.staff_id === staffID))
  const working = floor.value.staff.find(row => row.staff.id === staffID)?.open_orders.length
  if (!turns.length || working) return ''
  if (turns.every(turn => turn.status === 'off')) return '未到岗'
  return turns.some(turn => turn.status === 'resting') ? '休息' : ''
}

const rows = computed(() => staffColumns.value.map((person): BoardRow => {
  const mine = visibleEntries(person.id)
  const walks = visibleWalkIns(person.id)
  // 同一段时间有两个块（到店的单压住后面的约、看已取消的）就上下分开画，名字都露出来。
  const lanes = laneLayout([
    ...mine.map(entry => ({ key: entry.id, ...drawn(entry) })),
    ...walks.map(walk => ({ key: walkInKey(walk), ...drawn(walk) }))
  ])
  const lane = (key: string) => lanes.get(key) ?? { lane: 0, lanes: 1 }
  const duty = person.active ? dutyOf(person.id) : '离职'
  const upcoming = mine.some(entry => ['booked', 'pending', 'late'].includes(toneOf(entry)))
  return {
    id: person.id,
    name: person.name,
    active: person.active,
    note: duty,
    urgent: duty === '未到岗' && upcoming,
    blocks: [
      ...mine.map(entry => ({
        key: entry.id, ...drawn(entry), time: timeText(entry), title: entryTitle(entry), line: entryLine(entry), allergy: isAllergic(entry.customer, toneOf(entry)), tone: toneOf(entry), hint: stateText(entry), lane: lane(entry.id), over: serving(entry) && !!overText(entry), entry, move: movable(entry) ? moveSpan(entry) : undefined
      })),
      ...walks.map(walk => ({
        key: walkInKey(walk), ...drawn(walk), time: timeText(walk), title: walkInTitle(walk), line: walkInItems.value[walk.order_id] ?? '直接到店', allergy: isAllergic(walk.customer, 'serving'), tone: 'serving' as const, hint: `到店，${servingText(walk)}`, lane: lane(walkInKey(walk)), over: !!overText(walk), orderId: walk.order_id
      }))
    ]
  }
}))

// 从第几分钟起还能约：过去的日子和今天已经过去的时段后端不收，格子也不给点。
const bookableFrom = computed(() => {
  if (day.value > businessDate.value) return openMinutes.value
  if (!viewingToday.value) return Infinity
  return Math.ceil(dayMinutes(day.value, nowClock.value) / SLOT_MINUTES) * SLOT_MINUTES
})

// 这个时段手上没有约、没有占位、没有单的人；换了日期就看不出来，照名单给。
function isFree(staffID: string, start: number, end: number, except?: string) {
  const hit = (span: { start: number, end: number }) => span.start < end && span.end > start
  return !entries.value.some(entry => entry.id !== except && entry.staff.id === staffID && (entry.status === 'pending' || entry.status === 'confirmed') && hit(entrySpan(entry)))
    && !walkIns.value.some(walk => walk.staff.id === staffID && hit(entrySpan(walk)))
}

// —— 拖着改约 ——
// 还没做的预约才能拖；占位、挂了单的、过去日子的不行。一次只存一条，存完才能再拖。
const moveAction = useGuardedAction()
const movable = (entry: Appointment) => entry.kind === 'appointment' && !entry.order_id && (entry.status === 'pending' || entry.status === 'confirmed') && day.value >= businessDate.value && !moveAction.busy.value

function moveSpan(entry: Appointment) {
  const { start, end } = entrySpan(entry)
  return { start, minutes: end - start }
}

// 不能落在这里的原因；能落就是空。最后以后端检查为准。
function refuseMove(id: string, staffID: string, start: number) {
  const entry = entries.value.find(row => row.id === id)
  if (!entry) return '预约已变动'
  const person = staffColumns.value.find(row => row.id === staffID)
  if (!person?.active) return '已离职'
  if (start < bookableFrom.value) return '时间已过'
  return isFree(staffID, start, start + moveSpan(entry).minutes, id) ? '' : '已有安排'
}

type Place = Pick<Appointment, 'starts_at' | 'ends_at'> & { staff: { id: string, name: string } }

// 先照新位置画出来再存，松手那一刻不等网络；没存上就重读，回到原处。
async function putAppointment(id: string, place: Place) {
  const list = appointments.value
  const late = overtime(dayMinutes(day.value, place.ends_at))
  dayAction.invalidate()
  if (list) appointments.value = { ...list, entries: list.entries.map(row => row.id === id ? { ...row, ...place, staff: { ...row.staff, ...place.staff } } : row) }
  return await moveAction.run(async () => {
    const { data, error } = await api.POST('/api/ops/reschedule_appointment', { body: { id, staff_id: place.staff.id, starts_at: place.starts_at, ends_at: place.ends_at, ...(late && { overtime: true }) } })
    if (!data) toast.add({ title: errorText(error), color: 'error' })
    void loadDay()
    return !!data
  }, 'hold')
}

async function moveAppointment(id: string, staffID: string, start: number) {
  const entry = entries.value.find(row => row.id === id)
  const person = staffColumns.value.find(row => row.id === staffID)
  if (!entry || !person || moveAction.busy.value) return
  heldOrder.value = staffColumns.value.map(row => row.id)
  const before: Place = { staff: { id: entry.staff.id, name: entry.staff.name }, starts_at: entry.starts_at, ends_at: entry.ends_at }
  const saved = await putAppointment(id, {
    staff: { id: person.id, name: person.name },
    starts_at: dayInstant(day.value, start),
    ends_at: dayInstant(day.value, start + moveSpan(entry).minutes)
  })
  if (!saved) return
  const late = overtime(start + moveSpan(entry).minutes) && !overtime(dayMinutes(day.value, before.ends_at))
  // 原来的时间已经过了就改不回去，不给「撤销」。
  const undoable = Date.parse(before.starts_at) > Date.now()
  toast.add({
    title: `${entryTitle(entry)}已改到 ${clockText(start)}${person.id === before.staff.id ? '' : `，${person.name}`}`,
    ...(late && { description: overtimeNote.value }),
    color: 'neutral',
    ...(undoable && {
      duration: 8000,
      orientation: 'horizontal' as const,
      actions: [{ label: '撤销', color: 'neutral' as const, variant: 'link' as const, onClick: () => void undoMove(id, before) }]
    })
  })
}

async function undoMove(id: string, before: Place) {
  if (moveAction.busy.value) return
  if (await putAppointment(id, before)) toast.add({ title: '已改回原来的时间', color: 'neutral' })
}

// 要处理的排成一行：没来的、超时的、发型师没到岗的（红点），再是会被拖晚的、待确认的。
const alerts = computed(() => {
  const out: { key: string, title: string, text: string, hot: boolean, entry?: string, orderId?: string }[] = []
  for (const row of rows.value) {
    const busyTo = Math.max(0, ...row.blocks.filter(block => block.tone === 'serving').map(block => block.over ? nowMinutes.value ?? block.end : block.end))
    for (const block of row.blocks) {
      const text = block.tone === 'late' || block.over
        ? block.hint
        : block.tone !== 'booked' && block.tone !== 'pending'
          ? ''
          : row.urgent ? '发型师未到岗' : block.tone === 'pending' ? '待确认' : viewingToday.value && busyTo > block.start && block.end > (nowMinutes.value ?? 0) ? '可能延后' : ''
      if (text) out.push({ key: block.key, title: block.title, text, hot: block.tone === 'late' || block.over || row.urgent, entry: block.entry?.id, orderId: block.orderId })
    }
  }
  return out.sort((a, b) => Number(b.hot) - Number(a.hot)).slice(0, 12)
})

const legend: { tone: BoardTone, label: string }[] = [
  { tone: 'settled', label: '完成' },
  { tone: 'serving', label: '服务中' },
  { tone: 'late', label: '未到' },
  { tone: 'booked', label: '已约' },
  { tone: 'pending', label: '待确认' },
  { tone: 'hold', label: '占位' }
]

// 图例只列这天表上有的几种；没有取消的，也不放「显示已取消」。
const shownLegend = computed(() => {
  const tones = new Set(rows.value.flatMap(row => row.blocks.map(block => block.tone)))
  return legend.filter(item => tones.has(item.tone))
})
const anyCancelled = computed(() => entries.value.some(entry => entry.status === 'cancelled'))

function entryTitle(entry: Appointment) {
  if (entry.kind === 'block') return '占位'
  return entry.customer?.name || UNNAMED_CUSTOMER
}

function entryItems(entry: Appointment) {
  return entry.items.map(item => item.name).join('、')
}

// 读失败原地给「重试」（DESIGN「读取出错」）：不然网格不出、或者留着前一天的预约，前台会当成这天空着又约一位。
const optionsError = ref('')
const staffRoster = useStaffRoster()
const dayError = ref('')

let optionsRead = false

async function loadOptions() {
  const current = initGuard.next()
  const [todayResult, staffResult, itemsResult] = await Promise.all([
    storeToday.load(),
    staffRoster.load({ force: true }),
    api.POST('/api/ops/list_items', { body: {} })
  ])
  if (!current()) return
  if (!todayResult || !staffResult.data || !itemsResult.data) {
    if (keptOptions.restored && !optionsRead) {
      keptDay.drop()
      day.value = ''
    }
    keptOptions.drop()
    optionsError.value = todayResult ? errorText(staffResult.error ?? itemsResult.error) : storeToday.error.value
    return
  }
  optionsError.value = ''
  const before = businessDate.value
  businessDate.value = todayResult.business_date
  staffOptions.value = staffResult.data.staff
  items.value = itemsResult.data.items
  keptOptions.save()
  void loadItemTimes()
  // 读的时候人已经换了日期就不拉回今天。
  if (!day.value || (!optionsRead && day.value === before && before !== businessDate.value)) day.value = businessDate.value
  else if (!optionsRead) void loadDay()
  optionsRead = true
  await bookFromQuery()
  await showFromQuery()
  openFromQuery()
}

// 首页和 AI 的「新建预约」带着 ?open=new；点开首页空着的员工来，还带着 staff，就约给这位。
function openFromQuery() {
  if (route.query.open !== 'new') return
  const staffID = typeof route.query.staff === 'string' ? route.query.staff : undefined
  void router.replace({ query: { ...route.query, open: undefined, staff: undefined } })
  void newBooking(staffID)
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
  if (!bookingOpen.value) await newBooking()
  if (bookingOpen.value) pickCustomer(res.data)
}

// 从「今天」点「改约、取消」来，带着 ?appointment=<预约>：打开那条预约的详情。
async function showFromQuery() {
  const id = route.query.appointment
  if (typeof id !== 'string') return
  await router.replace({ query: { ...route.query, appointment: undefined } })
  openDetail(id)
}

watch(() => [route.query.book, route.query.appointment, route.query.open], ([book, appointment, fresh]) => {
  if (!businessDate.value) return
  if (book) void bookFromQuery()
  if (appointment) void showFromQuery()
  if (fresh) openFromQuery()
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
      keptDay.drop()
      dayError.value = errorText(appointmentResult.error ?? settingsResult?.error)
      return
    }
    dayError.value = ''
    appointments.value = appointmentResult.data
    const hoursSetting = settings.find(setting => setting.key === 'business_hours')
    dayEnd.value = String(settings.find(setting => setting.key === 'business_day_end')?.value ?? '00:00')
    defaultMinutes.value = Number(settings.find(setting => setting.key === 'booking_default_minutes')?.value ?? 60)
    if (hoursSetting?.value) hours.value = hoursSetting.value as { open: string, close: string }
    keptDay.save()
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
  heldOrder.value = []
  void loadDay()
})

const calendarDay = storeCalendarDay()
const dayTitle = computed(() => {
  if (!day.value) return ''
  const [year, month, date] = day.value.split('-').map(Number)
  const sameYear = businessDate.value.slice(0, 4) === day.value.slice(0, 4)
  return `${sameYear ? '' : `${year}年`}${month}月${date}日 ${weekdayOf(day.value)}`
})

// 当前时间线只画在今天、表画到的时间里。
const nowClock = ref(Date.now())
const nowMinutes = computed(() => {
  if (!viewingToday.value) return null
  const minutes = dayMinutes(day.value, nowClock.value)
  return minutes < openMinutes.value || minutes >= boardTo.value ? null : minutes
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
  void loadFloor()
  clockTimer = setInterval(() => {
    if (document.visibilityState !== 'visible') return
    nowClock.value = Date.now()
    if (viewingToday.value) void loadFloor()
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
onDataChanged(['rotation', 'orders'], () => void loadFloor())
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
// 几点做完：没填结束时间就照项目时长，和后端同一个算法。
const bookingOvertime = computed(() => {
  if (!booking.start_time || timeError(booking.start_time) || bookingEndError.value) return false
  if (booking.end_time) return overtime(formMinutes(booking.end_time, dayEnd.value, true))
  const length = items.value.filter(item => booking.item_ids.includes(item.id)).reduce((sum, item) => sum + item.duration_minutes, 0)
  return overtime(formMinutes(booking.start_time, dayEnd.value) + (length || defaultMinutes.value))
})
const selectedCustomer = ref<Customer | null>(null)
const customerPicker = useTemplateRef('customerPicker')
// 先找老顾客，点了「新顾客」才出姓名、手机号两格：一上来就给空格，容易给老顾客再建一份档案。
const newCustomer = ref(false)
// 找了人却没选定时不让约：搜索框里的名字不会跟着预约存下来。
const customerBlocked = computed(() => !selectedCustomer.value && !newCustomer.value && customerPicker.value?.query.trim() ? '请选择顾客或新建顾客' : '')
// 什么都没填的预约没有用：项目和顾客至少要有一样（电话里常常只报得出其中一样）。
const bookingDayError = computed(() => bookingDay.value && bookingDay.value < businessDate.value ? '日期不能早于今天' : '')
const bookingBlocked = computed(() => customerBlocked.value
  || (bookingDay.value ? bookingDayError.value : '请选择日期')
  || (booking.item_ids.length || selectedCustomer.value || booking.customer_name.trim() || booking.customer_phone.trim() ? '' : '请选择项目或顾客'))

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

// auto：发型师是系统挑的，认出老顾客后可以换成上次给他做的人；从谁的空档点进来的就约谁，不换。
function openBooking(staffID: string, time: string, auto = false) {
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
    selectedCustomer.value = null
    newCustomer.value = false
    customerPicker.value?.reset()
    itemQuery.value = ''
    autoStaff.value = auto
    lastVisit.value = ''
    prefilled = null
    prefillGuard.next()
  })
}

// 「新建预约」「新建占位」默认从下一个整刻钟往后第一个有人空着的时段，只排在岗的人（一个都不在岗才不分），弹窗里都能改。
// 今天已经打烊，或已过午夜（营业日还没切换）时，默认约到下一天开门。
// 指定了 staffID 就只看这位的空档。
function nextSlot(length: number, staffID?: string) {
  if (!activeStaffItems.value.length) {
    toast.add({ title: '暂无在职发型师', description: '请在「员工」页添加员工', color: 'warning' })
    return
  }
  let minutes = Math.max(openMinutes.value, bookableFrom.value)
  if (minutes > closeMinutes.value - SLOT_MINUTES) {
    day.value = day.value < businessDate.value ? businessDate.value : addDays(day.value, 1)
    minutes = openMinutes.value
  }
  // 没有岗位又不在轮牌里的（多半是老板、店长）不接客，不替人约给他们，要约可以自己选；和今天页的照片墙同一个口径。
  const serving = new Set(onWall(floor.value).map(row => row.staff.id))
  const hands = activeStaffItems.value.filter(person => serving.has(person.value))
  const asked = activeStaffItems.value.filter(person => person.value === staffID)
  const crew = asked.length ? asked : hands.length ? hands : activeStaffItems.value
  const onDuty = crew.filter(person => !dutyOf(person.value))
  const people = onDuty.length ? onDuty : crew
  const freeAt = (start: number) => people.filter(person => isFree(person.value, start, start + length))
  let start = minutes
  while (start + length < closeMinutes.value && !freeAt(start).length) start += SLOT_MINUTES
  const free = freeAt(start)
  if (free.length) minutes = start
  const person = free[0] ?? people[0]!
  return { staff: person.value, time: clockText(minutes) }
}

async function newBooking(staffID?: string) {
  if (!floor.value) await loadFloor()
  const slot = nextSlot(30, staffID)
  if (slot) openBooking(slot.staff, slot.time, slot.staff !== staffID)
}

// 从「待回访」点一位：和「新建预约」同一个弹窗，顾客先填好，项目和发型师照上次。
async function bookDue(customer: Customer) {
  bookingOpen.value = false
  await newBooking()
  if (bookingOpen.value) pickCustomer(customer)
}

async function newBlock() {
  if (!floor.value) await loadFloor()
  const slot = nextSlot(60)
  if (slot) openBlock(slot.staff, slot.time)
}

// 选发型师时只列这段时间空着的，已选中的那位一直留着；换了别的日子手上没有那天的预约，照名单列。
function freeStaff(form: { staff_id: string, start_time: string, end_time: string }, date: string) {
  if (date !== day.value || !appointments.value || timeError(form.start_time) || !form.start_time) return activeStaffItems.value
  const start = formMinutes(form.start_time, dayEnd.value)
  const end = form.end_time && !timeError(form.end_time) ? formMinutes(form.end_time, dayEnd.value, true) : start + SLOT_MINUTES
  return activeStaffItems.value.filter(person => person.value === form.staff_id || isFree(person.value, start, end))
}

// 时间或人没变就沿用同一份名单，弹窗里打字不重建下拉。
const bookingStaff = computed(() => freeStaff(booking, bookingDay.value))
const blockStaff = computed(() => freeStaff(blockForm, blockDay.value))

// 这天既没有有效预约、也没有直接到店的客人时，表上写一句暂无预约。
const dayEmpty = computed(() => !loading.value && !walkIns.value.length && !entries.value.some(entry => entry.status !== 'cancelled'))

const itemChecked = (itemID: string) => booking.item_ids.includes(itemID)
const toggleItem = (itemID: string, value: boolean | 'indeterminate') => {
  booking.item_ids = value === true ? [...booking.item_ids, itemID] : booking.item_ids.filter(id => id !== itemID)
}

// 认出老顾客：照最近一次到店填项目和发型师。自己选过的不动；换了顾客，没动过的预填撤回。
const autoStaff = ref(false)
const lastVisit = ref('')
const prefillGuard = useRequestGuard()
let prefilled: { items: string, staff: string, from: string } | null = null

function undoPrefill() {
  if (prefilled && booking.item_ids.join() === prefilled.items) booking.item_ids = []
  if (prefilled?.staff && booking.staff_id === prefilled.staff) booking.staff_id = prefilled.from
  prefilled = null
  lastVisit.value = ''
}

async function prefillLast(customerID: string) {
  const current = prefillGuard.next()
  undoPrefill()
  if (!can('customer.view')) return
  const { data } = await api.POST('/api/ops/list_service_history', { body: { customer_id: customerID, limit: 20 } })
  if (!current() || !bookingOpen.value || selectedCustomer.value?.id !== customerID || booking.item_ids.length) return
  const last = data?.items[0]
  const visit = data?.items.filter(row => row.order_id === last?.order_id && bookableItems.value.some(item => item.id === row.item.id)) ?? []
  if (!last || !visit.length) return
  booking.item_ids = [...new Set(visit.map(row => row.item.id))]
  const from = booking.staff_id
  const free = freeStaff(booking, bookingDay.value)
  const staff = autoStaff.value && bookingScope.value === 'store' ? visit.flatMap(row => row.staff).find(person => free.some(option => option.value === person.id))?.id ?? '' : ''
  if (staff) booking.staff_id = staff
  prefilled = { items: booking.item_ids.join(), staff, from }
  lastVisit.value = shortDate(last.business_date)
}

function changeCustomer() {
  prefillGuard.next()
  undoPrefill()
  selectedCustomer.value = null
}

const pickCustomer = (customer: Customer) => {
  selectedCustomer.value = customer
  void prefillLast(customer.id)
  newCustomer.value = false
  booking.customer_name = ''
  booking.customer_phone = ''
}

// 预约/占位/改约/取消/完成/状态操作统一提交：成功即刷新当天与已打开的详情，仍在当前有效期才关弹窗和提示。
function submitBookingAction<R extends { data?: unknown, error?: unknown }>(
  editor: ReturnType<typeof useModalForm>,
  call: () => Promise<R>,
  successTitle: string,
  opts: { refreshId?: string, close?: boolean, showDay?: string } = {}
) {
  return editor.post(call, () => {
    if (opts.close !== false) editor.open.value = false
    toast.add({ title: successTitle, color: 'success' })
    // 约到了别的日子：翻到那天，看得见刚约的。
    if (opts.showDay) day.value = opts.showDay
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
    starts_at: dayInstant(bookingDay.value, formMinutes(booking.start_time, dayEnd.value)),
    items: booking.item_ids.map(itemID => ({ item_id: itemID }))
  }
  if (booking.end_time) body.ends_at = dayInstant(bookingDay.value, formMinutes(booking.end_time, dayEnd.value, true))
  if (bookingOvertime.value) body.overtime = true
  if (booking.note.trim()) body.note = booking.note.trim()
  if (selectedCustomer.value) {
    body.customer_id = selectedCustomer.value.id
  } else {
    if (booking.customer_name.trim()) body.customer_name = booking.customer_name.trim()
    if (booking.customer_phone.trim()) body.customer_phone = booking.customer_phone.trim()
  }
  await submitBookingAction(bookingEditor, () => api.POST('/api/ops/create_appointment', { body }), '预约已创建', { showDay: bookingDay.value })
}

const blockEditor = useModalForm()
const { open: blockOpen, saving: blockSaving } = blockEditor
const blockForm = reactive({ staff_id: '', start_time: '', end_time: '', note: '' })
const blockEndError = computed(() => endTimeError(blockForm.start_time, blockForm.end_time))
const blockDay = ref('')

function openBlock(staffID: string, time: string) {
  blockEditor.begin(() => {
    blockDay.value = day.value
    const start = formMinutes(time, dayEnd.value)
    const end = Math.min(closeMinutes.value, start + 60)
    Object.assign(blockForm, { staff_id: staffID, start_time: time, end_time: clockText(end > start ? end : start + 30), note: '' })
  })
}

async function saveBlock() {
  if (timeError(blockForm.start_time) || blockEndError.value) return
  const body: components['schemas']['CreateBlockInput'] = {
    staff_id: blockForm.staff_id,
    starts_at: dayInstant(blockDay.value, formMinutes(blockForm.start_time, dayEnd.value)),
    ends_at: dayInstant(blockDay.value, formMinutes(blockForm.end_time, dayEnd.value, true))
  }
  if (blockForm.note.trim()) body.note = blockForm.note.trim()
  await submitBookingAction(blockEditor, () => api.POST('/api/ops/create_block', { body }), '时段已占用')
}

const detailEditor = useModalForm()
const { open: detailOpen, loading: detailLoading, saving: detailSaving } = detailEditor
const detail = ref<Appointment>()
const detailID = ref('')
const now = ref(Date.now())
let nowTimer: ReturnType<typeof setInterval> | undefined

// 顾客的安全提醒、上次配方、卡余额，照收银台那份取。
const { load: loadGlance } = useCustomerGlance()
const glance = ref<CustomerGlance | null>(null)
// 还没做的预约里有烫染：没记过敏的写一句先问清楚。
const { kinds: itemKinds } = useItemKinds()
const detailChemical = computed(() => !!detail.value && ['pending', 'confirmed'].includes(detail.value.status) && isChemical(itemKinds.value, detail.value.items.map(item => item.item_id)))
const glanceFailed = ref(false)
const glanceID = computed(() => detail.value?.kind === 'appointment' ? detail.value.customer?.id : undefined)

async function readGlance() {
  const id = glanceID.value
  if (id && id === glance.value?.customer.id && !glance.value.missing.length) return
  glance.value = null
  glanceFailed.value = false
  if (!id || !can('customer.view')) return
  const data = await loadGlance(id).catch(() => null)
  if (id !== glanceID.value) return
  glance.value = data
  // 没读到要说出来：不然看着像这位没有过敏记录。
  glanceFailed.value = !data
}

watch(glanceID, readGlance)

// 直接到店的占用不带项目，照开着的单写；读不到（没有开单权限、单刚结）就写「直接到店」。
const walkInItems = ref<Record<string, string>>({})

async function loadWalkInItems() {
  if (!can('order.create') || !walkIns.value.length) return
  const { data } = await api.POST('/api/ops/list_open_orders', { body: {} })
  if (!data) return
  walkInItems.value = Object.fromEntries(data.items.map(order => [order.id, order.items.filter(item => !item.removed_at).map(item => item.item_name).join('、')]).filter(([, names]) => names))
}

watch(walkIns, () => void loadWalkInItems())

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
      date: businessDayOf(detail.value!.starts_at, dayEnd.value),
      start_time: storeTime(detail.value!.starts_at),
      end_time: '',
      staff_id: '',
      reason: ''
    })
  })
}

// 没填结束时间就保持原来的时长。
const rescheduleOvertime = computed(() => {
  if (!detail.value || !reschedule.start_time || timeError(reschedule.start_time) || timeError(reschedule.end_time)) return false
  if (reschedule.end_time) return overtime(formMinutes(reschedule.end_time, dayEnd.value, true))
  return overtime(formMinutes(reschedule.start_time, dayEnd.value) + (Date.parse(detail.value.ends_at) - Date.parse(detail.value.starts_at)) / 60_000)
})

async function saveReschedule() {
  const id = detail.value?.id
  if (!id || timeError(reschedule.start_time) || timeError(reschedule.end_time)) return
  const body: components['schemas']['RescheduleAppointmentInput'] = {
    id,
    starts_at: dayInstant(reschedule.date, formMinutes(reschedule.start_time, dayEnd.value))
  }
  if (reschedule.end_time) body.ends_at = dayInstant(reschedule.date, formMinutes(reschedule.end_time, dayEnd.value, true))
  if (rescheduleOvertime.value) body.overtime = true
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
  return `${storeTime(order.opened_at)} 开单，${names}`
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

const eventRange = (event: AppointmentEvent) => event.from_starts_at && event.from_ends_at ? rangeText(event.from_starts_at, event.from_ends_at) : ''
const eventToRange = (event: AppointmentEvent) => rangeText(event.to_starts_at, event.to_ends_at)
const eventStaff = (event: AppointmentEvent) => event.from_staff ? `${event.from_staff.name} → ${event.to_staff.name}` : event.to_staff.name
const actorLabel = (actor: Actor) => actor.kind !== 'customer' || actor.name === '顾客本人' ? actor.name : `顾客 ${actor.name}`
</script>

<template>
  <div class="w-full">
    <div class="px-(--gutter) pt-4 pb-16 sm:pt-6">
      <header class="flex min-h-8 flex-wrap items-center gap-x-2 gap-y-3 sm:gap-x-4">
        <h1 class="sr-only">预约</h1>
        <!-- 营业日还没读到（或读不到）时先写今天，标题的位置不空着。 -->
        <p v-if="!day" class="text-title font-semibold whitespace-nowrap tabular-nums" aria-hidden="true">{{ shortDate(calendarDay) }}<span class="ms-2.5 text-base font-normal text-dimmed">{{ weekdayOf(calendarDay) }}</span></p>
        <DayPicker v-else v-model="day" :title="dayTitle" label="营业日" keys :today="businessDate" data-testid="booking-day-title" @today="goToday" />
        <span class="inline-flex items-center justify-center text-dimmed sm:w-4" role="status" aria-live="polite">
          <template v-if="loading">
            <UIcon name="i-lucide-loader-circle" class="size-4 animate-spin" aria-hidden="true" />
            <span class="sr-only">加载中</span>
          </template>
        </span>
        <div class="ms-auto flex items-center gap-2">
          <UButton color="neutral" variant="ghost" :disabled="!businessDate" @click="newBlock">新建占位</UButton>
          <PrimaryAction>
            <UButton class="shrink-0" :disabled="!businessDate" @click="newBooking()">新建预约</UButton>
          </PrimaryAction>
        </div>
      </header>

      <LoadError v-if="optionsError" class="mt-8" title="预约页加载失败" :hint="optionsError" @retry="loadOptions()" />
      <LoadError v-else-if="dayError" class="mt-8" title="当日预约加载失败" :hint="dayError" @retry="loadDay()" />
      <ListSkeleton v-else-if="phone && (!businessDate || !appointments)" class="mt-6" :rows="8" />
      <!-- 照排班表的样子占位：左边头像和名字，右边一条营业时间。 -->
      <div v-else-if="!businessDate" class="mt-16 space-y-2" role="status" data-testid="list-skeleton">
        <div v-for="i in 8" :key="i" class="flex h-12 animate-pulse items-center motion-reduce:animate-none" aria-hidden="true"><span class="me-3 size-11.5 rounded-photo bg-fill" /><span class="me-auto h-4 w-16 rounded-md bg-fill" /><span class="h-full w-[calc(100%-176px)] rounded-md bg-working" /></div>
        <span class="sr-only">加载中</span>
      </div>
      <EmptyState v-else-if="!staffColumns.length" class="mt-8" title="暂无在职员工" />
      <template v-else>
        <ul v-if="alerts.length" class="mt-5 flex flex-wrap gap-1.5" aria-label="待处理" data-testid="booking-alerts">
          <li v-for="alert in alerts" :key="alert.key">
            <component
              :is="alert.entry ? 'button' : can('order.create') ? NuxtLink : 'span'"
              v-bind="alert.entry ? { type: 'button' } : can('order.create') ? { to: `/cashier?order=${alert.orderId}` } : {}"
              class="grid-cell flex h-7 items-center rounded-md px-2.5 text-meta font-medium ring ring-inset ring-(--ui-border-input) transition-colors hover:bg-row-hover"
              @click="alert.entry && openDetail(alert.entry)"
            >
              <i v-if="alert.hot" class="me-1.5 size-1.5 shrink-0 rounded-full bg-error" aria-hidden="true" />
              <span class="max-w-40 truncate">{{ alert.title }}</span>
              <span class="ms-2 font-normal whitespace-nowrap text-muted tabular-nums">{{ alert.text }}</span>
            </component>
          </li>
        </ul>

        <template v-if="phone">
          <div v-if="!selfOnly && staffColumns.length > 1" class="people -mx-4 mt-5 flex gap-1.5 overflow-x-auto px-4" role="group" aria-label="筛选员工" data-testid="booking-people">
            <button
              v-for="person in [{ id: '', name: '全店' }, ...staffColumns]"
              :key="person.id"
              type="button"
              class="flex shrink-0 min-h-8 items-center gap-1.5 rounded-md px-3 text-sm font-medium"
              :class="person.id === (agendaStaff?.id ?? '') ? 'bg-fill text-default' : 'text-dimmed'"
              :aria-pressed="person.id === (agendaStaff?.id ?? '')"
              @click="onlyStaff = person.id"
            >
              {{ person.name }}<span v-if="bookedCount.get(person.id)" class="font-normal tabular-nums">{{ bookedCount.get(person.id) }}</span>
            </button>
          </div>
          <!-- empty-state-exempt: 下面还有空档可以点，这里只说一句这天没人约 -->
          <p v-if="!agenda.some(row => row.kind === 'entry')" class="mt-5 text-sm text-dimmed" data-testid="booking-day-empty">{{ agendaEmpty }}</p>
          <ol v-if="agenda.length" class="mt-4 space-y-1.5" role="list" data-testid="booking-agenda">
            <li v-for="row in agenda" :key="row.key" class="flex gap-3">
              <span class="w-11 shrink-0 pt-3 text-meta text-dimmed tabular-nums">{{ clockText(row.start) }}</span>
              <button v-if="row.kind === 'gap'" type="button" class="flex min-h-11 min-w-0 flex-1 items-center rounded-card bg-working px-4 text-start text-sm text-dimmed" :data-gap="clockText(row.start)" :aria-label="`${agendaStaff!.name} ${clockText(row.start)} 到 ${clockText(row.end)} 空闲，新增`" @click="openBooking(agendaStaff!.id, clockText(row.start))">
                空闲至 {{ clockText(row.end) }}
                <UIcon name="i-lucide-plus" class="ms-auto size-5 shrink-0" aria-hidden="true" />
              </button>
              <component
                :is="row.item.entry ? 'button' : can('order.create') ? NuxtLink : 'div'"
                v-else
                v-bind="agendaAttrs(row.item)"
                class="flex min-h-16 min-w-0 flex-1 items-center gap-3 rounded-card px-4 py-2.5 text-start"
                :class="row.item.tone"
                @click="row.item.entry && openDetail(row.item.entry.id)"
              >
                <span class="min-w-0 flex-1">
                  <span class="block text-base font-medium break-words">{{ row.item.title }}</span>
                  <span v-if="row.item.line" class="block text-meta">{{ row.item.line }}</span>
                </span>
                <span class="max-w-2/3 shrink-0 text-end text-meta break-keep tabular-nums">
                  <span v-if="!agendaStaff" class="block">{{ row.item.staff.name }}</span>
                  <span v-if="row.item.state" class="block">{{ row.item.state }}</span>
                </span>
              </component>
            </li>
          </ol>
        </template>
        <template v-else>
          <BookingDue v-if="dayEmpty && day >= businessDate && can('customer.view')" @pick="bookDue" />
          <!-- empty-state-exempt: 下面的表还要能点，这里只说一句 -->
          <p v-else-if="dayEmpty" class="mt-5 text-sm text-dimmed" data-testid="booking-day-empty">暂无预约</p>
          <LoadError v-if="allergyFailed" class="mt-3" title="顾客资料加载失败" hint="过敏提醒未显示" data-testid="allergy-error" @retry="loadAllergies" />
          <BookingBoard class="mt-4" :rows="rows" :from="openMinutes" :to="boardTo" :close="closeMinutes" :now="nowMinutes" :bookable-from="bookableFrom" :can-order="can('order.create')" :refuse="refuseMove" @slot="openBooking" @entry="openDetail" @move="moveAppointment" />
        </template>

        <div class="mt-4 flex flex-wrap items-center gap-x-5 gap-y-2 text-meta text-dimmed">
          <span v-for="item in shownLegend" :key="item.tone" class="flex items-center gap-2 max-sm:hidden"><i class="size-3.5 rounded-tick" :class="item.tone" aria-hidden="true" />{{ item.label }}</span>
          <span v-if="appointments" class="tabular-nums sm:ms-auto" data-testid="booking-day-summary">{{ daySummary }}</span>
          <USwitch v-if="anyCancelled || showCancelled" v-model="showCancelled" size="sm" label="显示已取消" class="shrink-0" />
        </div>

        <QueueWall v-if="viewingToday && can('queue.view')" class="mt-16" :floor="floor" @changed="loadFloor" />
        <BookingWeek class="mt-16" :day="day" :day-end="dayEnd" :in-scope="inBookingScope" @pick="day = $event" />
      </template>
    </div>

    <FormModal v-model:open="bookingOpen" title="新建预约" :description="selfOnly ? `${me?.staff.name}（本人）` : undefined" :submit-label="bookingOvertime ? '加班预约' : '新建预约'" :loading="bookingSaving" :blocked="bookingBlocked" @submit="saveBooking">
      <UFormField label="顾客">
        <div v-if="selectedCustomer" class="flex items-center gap-3">
          <p class="min-w-0 flex-1 truncate text-base"><span class="font-medium">{{ customerLabel(selectedCustomer) }}</span><span v-if="selectedCustomer.phone" class="text-muted tabular-nums">，{{ selectedCustomer.phone }}</span></p>
          <UButton color="neutral" variant="ghost" size="sm" @click="changeCustomer">更换</UButton>
        </div>
        <CustomerPicker v-else-if="!newCustomer" ref="customerPicker" mode="list" @picked="pickCustomer" @create="startNewCustomer" />
        <div v-else class="space-y-2">
          <div class="grid grid-cols-2 gap-2">
            <UInput v-model="booking.customer_name" autofocus aria-label="姓名" placeholder="新顾客姓名" class="w-full" />
            <UInput v-model="booking.customer_phone" aria-label="手机号" placeholder="新顾客手机号" inputmode="tel" class="w-full" />
          </div>
          <UButton size="sm" color="neutral" variant="ghost" @click="findCustomer">搜索已有顾客</UButton>
        </div>
      </UFormField>
      <UFormField label="项目" :hint="lastVisit ? `按上次到店 ${lastVisit}` : undefined" data-testid="booking-items">
        <div v-if="bookableItems.length" class="space-y-2">
          <UInput v-if="bookableItems.length > COMMON_ITEMS" v-model="itemQuery" icon="i-lucide-search" placeholder="搜全部项目" aria-label="搜索项目" class="w-full" />
          <EmptyState v-if="itemQuery.trim() && !itemMatches.length" title="未找到项目" />
          <div class="-mx-3 space-y-0.5">
            <ItemOption v-for="item in shownItems" :key="item.id" :item="item" :checked="itemChecked(item.id)" @toggle="toggleItem(item.id, !itemChecked(item.id))" />
          </div>
        </div>
        <EmptyState v-else title="暂无可预约的服务项目" />
      </UFormField>
      <div class="grid grid-cols-1 gap-4 sm:grid-cols-[1.35fr_1fr_1fr]">
        <UFormField label="日期" :error="bookingDayError || undefined"><DateInput v-model="bookingDay" :min="businessDate" aria-label="预约日期" class="w-full" /></UFormField>
        <UFormField label="开始时间" :error="timeError(booking.start_time)"><TimeInput v-model="booking.start_time" aria-label="开始时间" class="w-full" /></UFormField>
        <UFormField label="结束时间" hint="选填" :error="bookingEndError"><TimeInput v-model="booking.end_time" aria-label="结束时间" class="w-full" /></UFormField>
      </div>
      <p v-if="bookingOvertime" class="-mt-2 text-sm" role="status" data-testid="overtime-note">{{ overtimeNote }}</p>
      <UFormField v-if="bookingScope === 'store'" label="发型师"><USelect v-model="booking.staff_id" :items="bookingStaff" aria-label="发型师" class="w-full" @update:model-value="autoStaff = false" /></UFormField>
      <UFormField label="备注"><UInput v-model="booking.note" :maxlength="200" aria-label="备注" class="w-full" /></UFormField>
    </FormModal>

    <FormModal v-model:open="blockOpen" title="占位" :description="formDescription(blockDay)" submit-label="占位" :loading="blockSaving" @submit="saveBlock">
      <UFormField v-if="bookingScope === 'store'" label="员工"><USelect v-model="blockForm.staff_id" :items="blockStaff" aria-label="员工" class="w-full" /></UFormField>
      <div class="grid grid-cols-1 gap-4 sm:grid-cols-2">
        <UFormField label="开始时间" :error="timeError(blockForm.start_time)"><TimeInput v-model="blockForm.start_time" aria-label="开始时间" class="w-full" /></UFormField>
        <UFormField label="结束时间" :error="blockEndError"><TimeInput v-model="blockForm.end_time" aria-label="结束时间" class="w-full" /></UFormField>
      </div>
      <UFormField label="备注"><UInput v-model="blockForm.note" :maxlength="200" aria-label="备注" class="w-full" /></UFormField>
    </FormModal>

    <UModal v-model:open="detailOpen" title="预约详情" :ui="{ content: 'sm:max-w-[480px]' }">
      <template #content>
        <div class="flex min-h-0 flex-col p-6">
          <ListSkeleton v-if="detailLoading" :rows="4" />
          <div v-else-if="detail" class="-mx-2 min-h-0 overflow-y-auto px-2" data-appointment-detail :data-detail-id="detail.id" :data-detail-status="detail.status">
            <header class="flex items-baseline gap-3 pe-6">
              <h2 class="min-w-0 truncate text-title leading-tight font-semibold" data-detail-customer>{{ entryTitle(detail) }}</h2>
              <span class="ms-auto shrink-0 text-sm tabular-nums" :class="toneOf(detail) === 'late' || (serving(detail) && overText(detail)) ? 'text-error' : 'text-muted'" :data-testid="serving(detail) ? 'detail-serving' : undefined">{{ stateText(detail) }}</span>
            </header>
            <p v-if="detail.items.length" class="mt-3 text-base">{{ detail.items.map(item => item.duration_minutes ? `${item.name} ${item.duration_minutes} 分钟` : item.name).join('、') }}</p>
            <p class="mt-3 flex items-center gap-2.5 text-sm tabular-nums">
              <StaffFace :name="detail.staff.name" class="size-7 rounded-full text-xs" />{{ detail.staff.name }}，{{ rangeText(detail.starts_at, detail.ends_at) }}
            </p>
            <LoadError v-if="glanceFailed" title="顾客资料加载失败" hint="过敏等安全提醒未显示" class="mt-2" data-testid="glance-error" @retry="readGlance" />
            <LoadError v-if="glance?.missing.length" :title="`${glance.missing.join('、')}加载失败`" class="mt-2" data-testid="glance-partial" @retry="readGlance" />
            <dl class="props -mx-2 mt-4">
              <template v-if="glance && (glance.customer.active_safety_labels.length || detailChemical)">
                <dt>安全提醒</dt>
                <dd><SafetyNote :labels="glance.customer.active_safety_labels" :chemical="detailChemical" /></dd>
              </template>
              <template v-if="detail.customer?.phone"><dt>电话</dt><dd class="tabular-nums">{{ detail.customer.phone }}</dd></template>
              <template v-if="glance?.last"><dt>上次到店</dt><dd>{{ [dayLabel(glance.last.date), glance.last.staff, glance.last.items, glance.last.result].filter(Boolean).join('，') }}</dd></template>
              <template v-if="glance?.formula"><dt>上次配方</dt><dd>{{ glance.formula.formula }}</dd></template>
              <template v-if="glance?.balance"><dt>卡余额</dt><dd class="tabular-nums">{{ yuan(money(glance.balance)) }}</dd></template>
              <template v-if="glance?.counts"><dt>次卡剩余</dt><dd class="tabular-nums">{{ glance.counts }} 次</dd></template>
              <template v-if="glance?.customer.preferences"><dt>偏好</dt><dd class="said">{{ glance.customer.preferences }}</dd></template>
              <template v-if="detail.note"><dt>备注</dt><dd class="said">{{ detail.note }}</dd></template>
              <dt>预约人</dt>
              <dd data-detail-created-by :data-actor-kind="detail.created_by.kind">{{ actorLabel(detail.created_by) }}<span class="ms-2 text-dimmed tabular-nums">{{ storeDateTime(detail.created_at) }}</span></dd>
              <template v-if="detail.order_id">
                <dt>收银单</dt>
                <dd>
                  <UButton v-if="can('order.create') && detail.order?.status === 'open'" :to="`/cashier?order=${detail.order.id}`" size="sm" color="neutral" variant="ghost" data-testid="booking-order-link">服务中，前往收银</UButton>
                  <template v-else-if="detail.order">{{ detail.order.status === 'open' ? '服务中' : linkedOrderText(detail) }}</template>
                  <template v-else>已关联收银单</template>
                </dd>
              </template>
            </dl>
            <UButton v-if="detail.kind === 'appointment' && detail.customer && can('customer.view')" :to="`/customers/${detail.customer.id}`" class="mt-3" size="sm" color="neutral" variant="ghost">查看档案</UButton>

            <section class="mt-6">
              <h3 class="text-sm font-medium">变更记录</h3>
              <ol class="mt-1 divide-y divide-line">
                <li v-for="event in detail.events" :key="event.id" class="py-2 text-meta" data-event-row :data-event-kind="event.kind">
                  <p data-event-actor :data-actor-kind="event.actor.kind">
                    <span class="font-medium">{{ eventLabels[event.kind] }}</span>
                    <span class="ms-2 text-dimmed">{{ actorLabel(event.actor) }}</span><span class="ms-2 text-dimmed tabular-nums">{{ storeDateTime(event.created_at) }}</span>
                  </p>
                  <p v-if="event.kind === 'create' || event.from_starts_at" class="text-muted tabular-nums">
                    <template v-if="event.from_starts_at">{{ eventRange(event) }} → </template>{{ eventToRange(event) }}
                  </p>
                  <p v-if="event.from_staff" class="text-muted">发型师 {{ eventStaff(event) }}</p>
                  <p v-if="event.reason" class="text-muted">原因：{{ event.reason }}</p>
                  <p v-if="event.note" class="said text-muted">{{ event.note }}</p>
                </li>
              </ol>
            </section>
          </div>
          <LoadError v-else title="预约加载失败" class="pe-6" @retry="loadDetail(detailID)" />
          <footer v-if="detail && !detailLoading && detailActionable" class="mt-5 flex shrink-0 flex-wrap items-center gap-2">
            <UButton v-if="detail.kind === 'block' && detail.status === 'confirmed'" color="neutral" variant="ghost" :loading="detailSaving" @click="cancelBlock">取消占位</UButton>
            <template v-if="detail.kind === 'appointment'">
              <UButton color="neutral" variant="ghost" @click="askCancel">取消预约</UButton>
              <!-- 五个按钮一排放不下：「记爽约」和「不开单，直接完成」都在时收进「更多」。 -->
              <MoreMenu v-if="noShowAllowed && arrivalAllowed" label="更多" above :loading="detailSaving" :items="[{ label: '记爽约', run: markNoShow }, { label: '不开单，直接完成', run: askComplete }]" />
              <UButton v-else-if="noShowAllowed" color="neutral" variant="ghost" :loading="detailSaving" @click="markNoShow">记爽约</UButton>
              <div class="ms-auto flex gap-2">
                <UButton color="neutral" variant="ghost" @click="askReschedule">改约</UButton>
                <UButton v-if="detail.status === 'pending'" :loading="detailSaving" @click="confirmAppointment">确认</UButton>
                <UButton v-if="detail.status === 'confirmed' && !(noShowAllowed && arrivalAllowed)" :color="arrivalAllowed ? 'neutral' : 'primary'" :variant="arrivalAllowed ? 'ghost' : 'solid'" :loading="detailSaving" @click="askComplete">{{ arrivalAllowed ? '不开单，直接完成' : '完成' }}</UButton>
                <UButton v-if="arrivalAllowed" :to="`/cashier?open=appointment&appointment=${detail.id}`" data-testid="booking-arrive">到店开单</UButton>
              </div>
            </template>
          </footer>
          <UButton icon="i-lucide-x" color="neutral" variant="ghost" aria-label="关闭" class="absolute end-5 top-7 size-7 min-h-0 justify-center bg-transparent p-0 text-muted hover:text-default" @click="detailOpen = false" />
        </div>
      </template>
    </UModal>

    <FormModal v-model:open="rescheduleOpen" title="改约预约" :description="selfOnly ? formDescription(reschedule.date) : undefined" :submit-label="rescheduleOvertime ? '加班改约' : '改约'" :loading="rescheduleSaving" @submit="saveReschedule">
      <UFormField label="开始日期"><DateInput v-model="reschedule.date" aria-label="改约日期" class="w-full" /></UFormField>
      <div class="grid grid-cols-1 gap-4 sm:grid-cols-2">
        <UFormField label="开始时间" :error="timeError(reschedule.start_time)"><TimeInput v-model="reschedule.start_time" aria-label="开始时间" class="w-full" /></UFormField>
        <UFormField label="结束时间" :error="timeError(reschedule.end_time)"><TimeInput v-model="reschedule.end_time" aria-label="结束时间" class="w-full" /></UFormField>
      </div>
      <p v-if="rescheduleOvertime" class="-mt-2 text-sm" role="status" data-testid="overtime-note">{{ overtimeNote }}</p>
      <UFormField v-if="bookingScope === 'store'" label="发型师"><USelect v-model="reschedule.staff_id" :items="activeStaffItems" placeholder="保持原发型师" aria-label="发型师" class="w-full" /></UFormField>
      <UFormField label="改约说明"><UInput v-model="reschedule.reason" :maxlength="200" aria-label="改约说明" class="w-full" /></UFormField>
    </FormModal>

    <FormModal
      v-model:open="cancelOpen"
      title="取消预约"
      cancel-label="返回"
      submit-label="取消预约"
      submit-color="error"
      :blocked="cancelDisabled ? '选择「其他」时须填写说明' : ''"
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
        <ListView :loading="completeLoading" :error="completeOrdersFailed" :empty="!completeOrders.length" :rows="2" error-title="当日订单加载失败" empty-title="该顾客当日无已结账订单，可直接完成。" @retry="detail && loadCompleteOrders(detail)">
          <!-- 至多选一张、再点一下取消：用切换按钮（aria-pressed），不用不能取消的单选。 -->
          <div role="group" aria-label="关联的单" class="-mx-2">
            <button
              v-for="order in completeOrders"
              :key="order.id"
              type="button"
              :aria-pressed="complete.order_id === order.id"
              :data-order-id="order.id"
              class="flex w-full items-center gap-3 rounded-md px-2 py-2 text-start text-sm hover:bg-hover focus-visible:outline-2 focus-visible:outline-primary"
              :class="complete.order_id === order.id ? 'bg-picked' : ''"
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
.people {
  scrollbar-width: none;
}
.people::-webkit-scrollbar {
  display: none;
}

/* 色块的六种状态，和 BookingBoard 同一套。 */
.settled { background: var(--color-settled); color: var(--ui-text-muted); }
.serving { background: var(--color-serving); }
.late { background: var(--color-late); color: var(--color-tag-red-text); }
.booked { background: var(--color-booked); }
.pending { background: var(--color-page); box-shadow: inset 0 0 0 1px var(--color-booked-line); }
.gone { color: var(--ui-text-dimmed); text-decoration: line-through; }
.hold { background: repeating-linear-gradient(135deg, var(--color-hatch) 0 5px, var(--color-row-hover) 5px 10px); color: var(--ui-text-muted); }
</style>
