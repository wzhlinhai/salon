<script setup lang="ts">
import type { MoreAction } from '~/components/MoreMenu.vue'
import type { components } from '~/utils/api'
import { isImeKey } from '~/utils/ime'

definePageMeta({ permission: 'queue.view', title: '轮牌' })

type Queue = components['schemas']['Queue']
type Rotation = components['schemas']['Rotation']
type Turn = components['schemas']['Turn']
type RotationEvent = components['schemas']['RotationEvent']
type SkipReason = components['schemas']['SkipStaffInput']['reason']

const api = useApi()
const route = useRoute()
const toast = useToast()
const { can, me } = useMe()
const canOperate = computed(() => can('queue.operate'))

// 本人在列表和记录里写「我」。
function who(s: { id: string, name: string } | null | undefined) {
  if (!s) return ''
  return s.id === me.value?.staff.id ? '我' : s.name
}

// ---- 队列 ----
const QUEUE_KEY = 'salon-rotation-queue'
const queues = ref<Queue[]>([])
const queuesLoaded = ref(false)
const queuesError = ref('')
const queueId = ref('')
const activeQueues = computed(() => queues.value.filter(q => q.active))
const inactiveQueues = computed(() => queues.value.filter(q => !q.active))
const queue = computed(() => activeQueues.value.find(q => q.id === queueId.value) ?? null)

const queuesGuard = useRequestGuard()

async function loadQueues() {
  const request = queuesGuard.next()
  queuesError.value = ''
  try {
    const { data, error } = await api.POST('/api/ops/list_rotation_queues', { body: {} })
    if (!request()) return
    if (!data) {
      const msg = errorText(error)
      if (!queues.value.length) queuesError.value = msg
      else toast.add({ title: msg, color: 'error' })
      return
    }
    queuesError.value = ''
    queues.value = data.entries
    if (!activeQueues.value.some(q => q.id === queueId.value)) {
      // 链接里带 ?queue= 的先用它（例如从首页轮牌点进来），其次是这台电脑上次看的队列。
      const wanted = [String(route.query.queue ?? ''), localStorage.getItem(QUEUE_KEY) ?? '']
      queueId.value = wanted.map(id => activeQueues.value.find(q => q.id === id)?.id).find(Boolean) ?? activeQueues.value[0]?.id ?? ''
    }
  } finally {
    if (request()) queuesLoaded.value = true
  }
}

function pickQueue(id: string) {
  queueId.value = id
  localStorage.setItem(QUEUE_KEY, id)
}

// ---- 今天的轮牌 ----
const rotation = ref<Rotation | null>(null)
const rotationAction = useGuardedAction()
const { busy: rotationLoading } = rotationAction

async function loadRotation(quiet = false) {
  const id = queueId.value
  if (!id) {
    rotationAction.invalidate()
    rotation.value = null
    return
  }
  const apply = (data: Rotation) => {
    rotation.value = data
    loadEvents()
  }
  if (quiet) {
    const request = rotationAction.next()
    const { data } = await api.POST('/api/ops/get_rotation', { body: { queue_id: id } })
    if (request() && data) apply(data)
    return
  }
  await rotationAction.post(() => api.POST('/api/ops/get_rotation', { body: { queue_id: id } }), apply)
}

watch(queueId, () => {
  rotation.value = null
  events.value = []
  loadRotation()
})

// 别的设备也在操作、休息到点会自动恢复：页面开着时每 30 秒静默刷新一次。
let timer: ReturnType<typeof setInterval> | undefined
let active = true
// AI 排了牌、让人休息（含对话里确认的草稿），牌面跟着重读（#616）。
onDataChanged(['rotation'], () => void loadRotation(true))

onMounted(async () => {
  loadRules()
  await loadQueues()
  if (!active) return
  timer = setInterval(() => {
    if (document.visibilityState === 'visible' && !busy.value) loadRotation(true)
  }, 30_000)
})
onBeforeUnmount(() => {
  active = false
  clearInterval(timer)
})

const turns = computed(() => [...(rotation.value?.entries ?? [])].sort((a, b) => a.position - b.position))
const onDuty = computed(() => turns.value.filter(t => t.status !== 'off'))
const waiting = computed(() => onDuty.value.filter(t => t.status === 'waiting'))
// 轮到谁只认后端：get_rotation 和每个写操作返回的视图都带 next_staff_id（和「接散客」派的是同一人，有约占着的会被跳过），
// 前端不自己推。在岗状态（手上的单、几点有约）另读一份，牌面一变就重读；它只管那句话，不管轮到谁。
const staffFloor = useStaffFloor()
watch(rotation, () => void staffFloor.load())
const nextUp = computed(() => {
  const id = rotation.value?.next_staff_id
  return id ? waiting.value.find(t => t.staff.id === id) ?? null : null
})

// 在等的人用在岗状态那句话：轮到 / 轮到·在忙 / 服务中·谁·至几点 / 几点有预约 / 等待中。在岗状态没读到时轮到的人照样写轮到。
function chairStatus(t: Turn) {
  if (t.status !== 'waiting') return null
  const next = rotation.value?.next_staff_id ?? null
  return staffFloor.statusOf(t.staff.id, { queueID: queueId.value, next }) ?? (t === nextUp.value ? { text: '轮到', strong: true } : null)
}

// 未到岗：当天名单里还没上牌的，加上「先到先排」时还没出现在名单里的成员。
const offDuty = computed(() => {
  const listed = new Set(turns.value.map(t => t.staff.id))
  // 当天停用的人留着 off 行但已不是成员，不列出（到岗会被拒）。
  const members = new Set((queue.value?.members ?? []).map(m => m.staff.id))
  const off = turns.value.filter(t => t.status === 'off' && members.has(t.staff.id)).map(t => t.staff)
  const absent = [...(queue.value?.members ?? [])].sort((a, b) => a.sort_order - b.sort_order).map(m => m.staff).filter(s => !listed.has(s.id))
  return [...off, ...absent]
})

// ---- 操作 ----
const turnAction = useGuardedAction()
const { busy } = turnAction

// 所有轮牌写操作都返回当天的轮牌：成功就直接换上，并刷新记录。
type Call = (queueId: string) => Promise<{ data?: Rotation, error?: unknown }>

async function act(call: Call, done: (r: Rotation) => string): Promise<boolean> {
  const id = queueId.value
  if (!id || busy.value) return false
  return !!(await turnAction.post(
    () => call(id),
    (data) => {
      if (queueId.value === id) {
        rotationAction.invalidate()
        rotation.value = data
        loadEvents()
      }
      toast.add({ title: done(data), color: 'success' })
    },
    { onError: () => void loadRotation(true) }
  ))
}

function assignNext() {
  const before = new Set(onDuty.value.filter(t => t.status === 'serving').map(t => t.staff.id))
  act(q => api.POST('/api/ops/assign_turn', { body: { queue_id: q } }), r => `轮到${r.entries.find(t => t.status === 'serving' && !before.has(t.staff.id))?.staff.name ?? '下一位'}接客`)
}

type StaffTurnOp = '/api/ops/release_turn' | '/api/ops/join_rotation' | '/api/ops/leave_rotation' | '/api/ops/cover_turn' | '/api/ops/end_rest' | '/api/ops/uncover_turn'
const staffAct = (path: StaffTurnOp, staffId: string, text: string) => act(q => api.POST(path, { body: { queue_id: q, staff_id: staffId } }), () => text)

// 在做的人也能接点他的客（#479）：记一位穿插点客，不动他在牌上的位置。
const designate = (t: Turn) => act(q => api.POST('/api/ops/assign_turn', { body: { queue_id: q, staff_id: t.staff.id, designated: true } }), () => t.status === 'serving' ? `${t.staff.name} 加接点客` : `${t.staff.name} 点客接客`)
// 撤销的是整段服务：穿插的点客一起撤掉。
const release = (t: Turn) => staffAct('/api/ops/release_turn', t.staff.id, t.serving_extra ? `已撤销 ${t.staff.name} 本次服务（含另 ${t.serving_extra} 位点客），不计轮次` : `已撤销 ${t.staff.name} 本次接客，不计轮次`)
const join = (s: { id: string, name: string }) => staffAct('/api/ops/join_rotation', s.id, `${s.name} 已到岗`)
const leave = (t: Turn) => staffAct('/api/ops/leave_rotation', t.staff.id, `${t.staff.name} 已离岗，位置保留至当日营业结束`)
const cover = (t: Turn) => staffAct('/api/ops/cover_turn', t.staff.id, `${t.staff.name} 已盖牌`)
const endRest = (t: Turn) => staffAct('/api/ops/end_rest', t.staff.id, `${t.staff.name} 已结束休息`)
const uncover = (t: Turn) => staffAct('/api/ops/uncover_turn', t.staff.id, `${t.staff.name} 已取消盖牌`)

// 跳过 / 临时休息 / 调整顺序
const modalErrors = useFieldErrors()
const { errors: formErrors } = modalErrors
const skipEl = useTemplateRef<HTMLElement>('skipEl')
const restEl = useTemplateRef<HTMLElement>('restEl')
const moveEl = useTemplateRef<HTMLElement>('moveEl')
const nameEl = useTemplateRef<HTMLElement>('nameEl')

const SKIP_REASONS: SkipReason[] = ['迟到', '休息', '服务中', '顾客指定他人', '其他']
const skipOpen = ref(false)
const skipTarget = ref<Turn | null>(null)
const skipForm = reactive({ reason: '迟到' as SkipReason, note: '' })

watch(() => skipForm.reason, () => modalErrors.clear('skipNote'))

function askSkip(t: Turn) {
  skipTarget.value = t
  skipForm.reason = '迟到'
  skipForm.note = ''
  modalErrors.clear('skipNote')
  skipOpen.value = true
}

async function submitSkip() {
  const t = skipTarget.value
  if (!t) return
  const note = skipForm.note.trim()
  if (skipForm.reason === '其他' && !note) {
    modalErrors.fail('skipNote', '选择「其他」时须填写说明', skipEl.value)
    return
  }
  modalErrors.clear('skipNote')
  const ok = await act(q => api.POST('/api/ops/skip_staff', { body: { queue_id: q, staff_id: t.staff.id, reason: skipForm.reason, note: note || undefined } }), () => `已跳过 ${t.staff.name}`)
  if (ok) skipOpen.value = false
}

// 临时休息
const REST_PRESETS = [15, 30, 60]
const restOpen = ref(false)
const restTarget = ref<Turn | null>(null)
const restMinutes = ref(30)

function pickRestMinutes(m: number) {
  restMinutes.value = m
  modalErrors.clear('restMinutes')
}

function askRest(t: Turn) {
  restTarget.value = t
  restMinutes.value = 30
  modalErrors.clear('restMinutes')
  restOpen.value = true
}

async function submitRest() {
  const t = restTarget.value
  if (!t) return
  const mins = Number(restMinutes.value)
  if (!Number.isInteger(mins) || mins < 1 || mins > 240) {
    modalErrors.fail('restMinutes', '休息时长须为 1–240 分钟的整数', restEl.value)
    return
  }
  modalErrors.clear('restMinutes')
  const ok = await act(q => api.POST('/api/ops/rest_staff', { body: { queue_id: q, staff_id: t.staff.id, minutes: mins } }), () => `${t.staff.name} 休息 ${mins} 分钟，到时自动恢复等待`)
  if (ok) restOpen.value = false
}

// 调整顺序
const moveOpen = ref(false)
const moveTarget = ref<Turn | null>(null)
const moveForm = reactive({ to: 1, reason: '' })
// 序号和在岗列表一致（只数在岗的人）；提交的是后端位置，后端位置还包括未到岗的人。
const moveOptions = computed(() => onDuty.value.map((t, i) => ({ label: `第 ${i + 1} 位${t.staff.id === moveTarget.value?.staff.id ? '（现在）' : `（${t.staff.name} 的位置）`}`, value: t.position })))

function askMove(t: Turn) {
  moveTarget.value = t
  moveForm.to = t.position
  moveForm.reason = ''
  modalErrors.clear('moveReason')
  moveOpen.value = true
}

async function submitMove() {
  const t = moveTarget.value
  if (!t) return
  const reason = moveForm.reason.trim()
  if (!reason) {
    modalErrors.fail('moveReason', '请填写调整原因', moveEl.value)
    return
  }
  modalErrors.clear('moveReason')
  const place = onDuty.value.findIndex(x => x.position === moveForm.to) + 1
  const ok = await act(q => api.POST('/api/ops/drag_turn', { body: { queue_id: q, staff_id: t.staff.id, to_position: moveForm.to, reason } }), () => `${t.staff.name} 已移到第 ${place} 位`)
  if (ok) moveOpen.value = false
}

function rowActions(t: Turn): MoreAction[] {
  // 撤销是补救用的，不和「点客」并排。
  if (t.status === 'serving') return [{ label: '撤销接客', run: () => release(t) }]
  const items: MoreAction[] = []
  if (t.status === 'waiting') {
    items.push(
      { label: '跳过', run: () => askSkip(t) },
      { label: '临时休息', run: () => askRest(t) },
      { label: '盖牌', run: () => cover(t) },
      { label: '调整顺序', run: () => askMove(t) }
    )
  }
  items.push({ label: '离岗', run: () => leave(t) })
  return items
}

// ---- 今日记录 ----
const events = ref<RotationEvent[]>([])
const eventsGuard = useRequestGuard()
const showAllEvents = ref(false)

async function loadEvents() {
  const day = rotation.value?.business_date
  const id = queueId.value
  const request = eventsGuard.next()
  if (!day || !id) return
  const { data } = await api.POST('/api/ops/list_rotation_events', { body: { queue_id: id, from: day, to: day } })
  if (!request() || !data || id !== queueId.value) return
  // 后端按发生先后（同一刻再按 id）给，倒过来就是新的在上；不按时间字符串比，小数位数不一会比反。
  events.value = [...data.entries].reverse()
  // 顾客名取不到只是少写几个字，断网时不报错。
  void loadOrders().catch(() => {})
}

const shownEvents = computed(() => showAllEvents.value ? events.value : events.value.slice(0, 8))

// ---- 今天的轮次：谁接了谁，轮到的还是点的 ----
// 撤销接客抵掉这人上一次接客。接的是哪位顾客：这人接客之后第一次结账记下的单；还在做的，找他名下最近开的挂单。
type Order = components['schemas']['Order']
interface Round { id: string, at: string, staff: RotationEvent['staff'], designated: boolean, orderId: string | null, parallel: boolean }

const rounds = computed<Round[]>(() => {
  const asc = [...events.value].reverse()
  const kept: Round[] = []
  const stacks: Record<string, Round[]> = {}
  for (const e of asc) {
    const stack = (stacks[e.staff.id] ??= [])
    if (e.kind === 'assign' || e.kind === 'assign_parallel') {
      const parallel = e.kind === 'assign_parallel'
      // 撤销只影响这段服务；首单换人后不能连上一段已结清的接客一起撤掉。
      if (!parallel) stack.length = 0
      const round = { id: e.id, at: e.created_at, staff: e.staff, designated: parallel || !!e.designated, orderId: e.order_id, parallel }
      stack.push(round)
      kept.push(round)
    } else if (e.kind === 'release') {
      // 撤销整段服务：穿插的点客连同这段服务的第一次接客一起抵掉。
      let dropped = stack.pop()
      while (dropped) {
        kept.splice(kept.indexOf(dropped), 1)
        if (!dropped.parallel) break
        dropped = stack.pop()
      }
    } else if (e.kind === 'release_on_checkout') {
      // 单上换了人：这次接客不算他的（#476）。
      let at = stack.findLastIndex(r => r.orderId === e.order_id)
      if (at < 0) at = stack.findLastIndex(r => !r.orderId && !r.parallel)
      const dropped = at >= 0 ? stack.splice(at, 1)[0] : undefined
      if (dropped) kept.splice(kept.indexOf(dropped), 1)
    } else if (e.order_id && e.kind.startsWith('advance') && !stack.some(r => r.orderId === e.order_id)) {
      const open = stack.findLast(r => !r.orderId)
      if (open) open.orderId = e.order_id
    }
  }
  // 已经认过的单不再配给别人。
  const claimed = new Set(kept.map(r => r.orderId).filter(Boolean))
  for (const turn of onDuty.value) {
    if (turn.status !== 'serving') continue
    const last = stacks[turn.staff.id]?.at(-1)
    if (!last || last.orderId) continue
    last.orderId = turn.serving_order_id ?? servingOrder(turn.staff.id, last.at, claimed)?.id ?? null
    if (last.orderId) claimed.add(last.orderId)
  }
  return kept.reverse()
})

// 每人今天接了几位：轮到的和点的分开数。
const tally = computed(() => {
  const out: Record<string, { round: number, designated: number }> = {}
  for (const r of rounds.value) {
    const row = (out[r.staff.id] ??= { round: 0, designated: 0 })
    if (r.designated) row.designated++
    else row.round++
  }
  return out
})

function tallyText(staffId: string) {
  const row = tally.value[staffId]
  if (!row) return '今日未接客'
  return [`今天 ${row.round + row.designated} 位`, row.round && `轮 ${row.round}`, row.designated && `点 ${row.designated}`].filter(Boolean).join('，')
}

const canOrders = computed(() => can('order.create'))
const orders = ref<Order[]>([])
// 单上顾客的称呼从名册批量取；没有 customer.view 时名册不取，只写「接客」。
const roster = useCustomerRoster()
const ordersGuard = useRequestGuard()

// 和轮牌一起刷新；没有开单权限的只写「接客」，不写接的是谁。
async function loadOrders() {
  if (!canOrders.value) return
  const request = ordersGuard.next()
  const [open, done] = await Promise.all([
    api.POST('/api/ops/list_open_orders', { body: {} }),
    api.POST('/api/ops/list_orders', { body: { limit: 100 } })
  ])
  if (!request() || !open.data) return
  orders.value = [...open.data.items, ...(done.data?.items ?? [])]
  await roster.resolve(orders.value.map(o => o.customer_id))
}

// 接客之后开的、他在单上、还没被别人认走的挂单里，最早开的那张。
function servingOrder(staffId: string, since: string, claimed: Set<string | null>) {
  const from = Date.parse(since)
  return orders.value
    .filter(o => o.status === 'open' && !claimed.has(o.id) && Date.parse(o.opened_at) >= from && o.items.some(i => !i.removed_at && i.positions.some(p => p.staff_id === staffId)))
    .sort((a, b) => Date.parse(a.opened_at) - Date.parse(b.opened_at))[0] ?? null
}

function orderOf(id: string | null) {
  return id ? orders.value.find(o => o.id === id) ?? null : null
}

function customerOf(order: Order | null) {
  return order ? roster.label(order.customer_id, '') : ''
}

function roundText(r: Round) {
  const order = orderOf(r.orderId)
  const name = customerOf(order)
  return { who: name ? `接 ${name}` : '接客', name, items: order ? orderItemNames(order) : '' }
}

// 认得出的顾客点名字弹小卡片；未识别顾客没有档案可看。
function peekId(r: Round) {
  const order = orderOf(r.orderId)
  return order && can('customer.view') && roster.identified(order.customer_id) ? order.customer_id : null
}

// 椅子上那一行：在做的写做谁，其余写在干什么。
function doingText(t: Turn) {
  if (t.status === 'serving') {
    const last = rounds.value.find(r => r.staff.id === t.staff.id)
    const name = customerOf(orderOf(last?.orderId ?? null))
    return [name ? `做${name}` : '服务中', t.serving_designated && '点客', t.serving_extra && `另有 ${t.serving_extra} 位点客`].filter(Boolean).join('，')
  }
  if (t.status === 'resting') return `休息到 ${formatAttendanceTime(t.rest_until)}`
  if (t.status === 'covered') return '盖牌'
  return '等待中'
}

const STATIC_EVENT_TEXT: Record<string, string> = {
  join: '到岗', leave: '离岗', assign_parallel: '服务中加接点客',
  release: '撤销接客，不计轮次', release_on_checkout: '更换服务人员，不计本次接客',
  cover: '盖牌', uncover: '取消盖牌', rest_end: '休息结束，回到等待',
  advance_whole: '结账，计一轮，排到队尾', advance_half: '结账，计半轮',
  advance_designated_no_turn: '点客结账，不占轮', advance_parallel: '本单已结账，仍有服务中顾客，位置不变'
}

function eventText(e: RotationEvent): string {
  const reason = e.reason ? `（${e.reason}${e.note ? `：${e.note}` : ''}）` : ''
  if (e.kind === 'assign') return e.designated ? '点客接客' : '轮牌接客'
  if (e.kind === 'skip') return `被跳过${reason}`
  if (e.kind === 'auto_skip') return `自动跳过${reason}`
  if (e.kind === 'rest') return `临时休息 ${e.minutes ?? ''} 分钟`
  if (e.kind === 'drag') return `${(e.to_position ?? 0) < (e.from_position ?? 0) ? '顺序提前' : '顺序延后'}${reason}`
  return STATIC_EVENT_TEXT[e.kind] ?? e.kind
}

// ---- 门店规则（只读，改在门店设置） ----
const storeToday = useStoreToday()
const rules = computed(() => storeToday.settings.value.filter(s => ['rotation_order_rule', 'rotation_skip_policy', 'rotation_half_rule'].includes(s.key)))

async function loadRules() {
  if (!await storeToday.load()) toast.add({ title: storeToday.error.value, color: 'error' })
}

const rulesText = computed(() => rules.value
  .filter(s => s.key !== 'rotation_half_rule')
  .map(s => s.options?.find(o => o.value === s.value)?.label ?? '').filter(Boolean).join('，'))
// 半轮项目清单只在「按项目记半轮」时才有用，其它规则下不出现入口。
const halfByItem = computed(() => rules.value.some(s => s.key === 'rotation_half_rule' && s.value === 'by_item'))

// ---- 队列设置 ----
const members = ref<{ start: (q: Queue) => void } | null>(null)
const halfItems = ref<{ start: () => void } | null>(null)
const nameModal = useModalForm()
const { open: nameOpen, saving: nameSaving } = nameModal
const nameForm = reactive({ id: '', name: '' })

function askName(q: Queue | null) {
  nameModal.begin(() => {
    nameForm.id = q?.id ?? ''
    nameForm.name = q?.name ?? ''
    modalErrors.clear('queueName')
  })
}

async function submitName() {
  const name = nameForm.name.trim()
  const id = nameForm.id
  if (!name) {
    modalErrors.fail('queueName', '请填写队列名称', nameEl.value)
    return
  }
  modalErrors.clear('queueName')
  await nameModal.post(
    () => id
      ? api.POST('/api/ops/update_rotation_queue', { body: { id, name } })
      : api.POST('/api/ops/create_rotation_queue', { body: { name } }),
    async (data) => {
      toast.add({ title: id ? '已改名' : `已新建「${data.name}」，请选择成员`, color: 'success' })
      nameOpen.value = false
      await loadQueues()
      if (!id) {
        pickQueue(data.id)
        members.value?.start(data)
      }
    }
  )
}

const deactivateOpen = ref(false)
const activeAction = useGuardedAction()
const { busy: activeSaving } = activeAction

async function setActive(q: Queue, active: boolean) {
  if (activeSaving.value) return
  await activeAction.post(
    () => api.POST('/api/ops/update_rotation_queue', { body: { id: q.id, active } }),
    async () => {
      toast.add({ title: active ? `已启用「${q.name}」` : `已停用「${q.name}」`, color: 'success' })
      deactivateOpen.value = false
      await loadQueues()
      if (active) pickQueue(q.id)
    }
  )
}

const settingsMenu = computed<MoreAction[]>(() => {
  const current = queue.value
  return [
    ...(current
      ? [
          { label: '成员和顺序', run: () => members.value?.start(current) },
          { label: '改名', run: () => askName(current) }
        ]
      : []),
    { label: '新建队列', run: () => askName(null) },
    ...inactiveQueues.value.map(q => ({ label: `启用「${q.name}」`, run: () => void setActive(q, true) })),
    ...(halfByItem.value ? [{ label: '记半轮的项目', run: () => halfItems.value?.start() }] : []),
    { label: '轮牌规则', run: () => void navigateTo('/settings') },
    ...(current
      ? [{ label: '停用队列', danger: true, run: () => {
          deactivateOpen.value = true
        } }]
      : [])
  ]
})

function onMembersSaved() {
  loadQueues().then(() => loadRotation(true))
}
</script>

<template>
  <div>
    <PageActions v-if="canOperate"><MoreMenu :items="settingsMenu" label="更多" aria-label="队列设置" /></PageActions>
    <div v-if="activeQueues.length > 1 || rulesText" class="flex flex-wrap items-center justify-between gap-x-6 gap-y-1">
      <ViewTabs
        v-if="activeQueues.length > 1"
        :model-value="queueId"
        :items="activeQueues.map(q => ({ key: q.id, label: q.name, count: q.members.length }))"
        label="轮牌队列"
        @update:model-value="pickQueue"
      />
      <p v-if="rulesText" class="text-meta text-muted">{{ rulesText }}</p>
    </div>

    <ListView :loading="!queuesLoaded" :error="queuesError" :empty="!activeQueues.length" error-title="轮牌加载失败" empty-title="暂无轮牌队列" @retry="loadQueues()">
      <template #empty-action>
        <UButton v-if="canOperate" @click="askName(null)">新建队列</UButton>
      </template>
      <ListSkeleton v-if="rotationLoading && !rotation" />

      <template v-else-if="rotation">
        <!-- 照片墙：按轮牌顺序排开，轮到的那位状态加粗、带主按钮；没到岗的另列在下面。 -->
        <ol v-if="onDuty.length" class="wall mt-6" role="list" data-testid="on-duty">
          <li
            v-for="(t, i) in onDuty"
            :key="t.staff.id"
            class="flex min-w-0 flex-col"
            :data-staff="t.staff.name"
            :data-status="t.status"
          >
            <div class="relative">
              <StaffFace :name="t.staff.name" class="aspect-4/5 w-full rounded-photo text-item" :class="['resting', 'covered'].includes(t.status) && 'opacity-60'" />
              <b class="absolute bottom-2.5 left-2.5 text-base font-semibold tabular-nums">{{ i + 1 }}</b>
              <MoreMenu v-if="canOperate" class="absolute! end-2 top-2" :items="rowActions(t)" :aria-label="`${t.staff.name} 的操作`" :disabled="busy" />
            </div>
            <p class="mt-2.5 truncate text-base font-medium" :title="t.staff.name" :data-testid="t === nextUp ? 'next-up' : undefined">{{ who(t.staff) }}</p>
            <p class="text-meta" :class="t.status === 'serving' ? 'text-default' : 'text-muted'">
              <StaffStatusLabel v-if="chairStatus(t)" :status="chairStatus(t)" /><template v-else>{{ doingText(t) }}</template><span v-if="t.half_pending" class="text-muted">，已记半轮</span>
            </p>
            <p class="truncate text-meta text-dimmed tabular-nums">{{ tallyText(t.staff.id) }}</p>
            <div v-if="canOperate" class="mt-auto flex flex-wrap items-center gap-2 pt-3">
              <template v-if="t === nextUp">
                <UButton :disabled="busy" data-testid="assign-next" @click="assignNext">接散客</UButton>
                <UButton color="neutral" variant="ghost" :disabled="busy" @click="askSkip(t)">跳过</UButton>
              </template>
              <UButton v-else-if="t.status === 'waiting' || t.status === 'serving'" size="sm" color="neutral" variant="ghost" :disabled="busy" @click="designate(t)">点客</UButton>
              <UButton v-else-if="t.status === 'resting'" size="sm" color="neutral" variant="ghost" :disabled="busy" @click="endRest(t)">结束休息</UButton>
              <UButton v-else-if="t.status === 'covered'" size="sm" color="neutral" variant="ghost" :disabled="busy" @click="uncover(t)">取消盖牌</UButton>
            </div>
          </li>
        </ol>
        <!-- empty-state-exempt: 轮到谁那一栏的状态句，下一句告诉前台怎么办 -->
        <p v-if="!waiting.length && (onDuty.length || offDuty.length)" class="mt-6 text-sm text-muted">{{ onDuty.length ? '暂无等待员工' : '暂无到岗员工' }}</p>
        <p v-else-if="waiting.length && !nextUp" class="mt-6 text-sm text-muted" data-testid="all-booked">等待员工均有预约，仅可接点客</p>

        <section v-if="offDuty.length" class="mt-10">
          <h2 class="sec mt-0!">未到岗<span class="ms-1 font-normal text-dimmed">{{ offDuty.length }}</span></h2>
          <ul class="grid gap-x-12 sm:grid-cols-2 xl:grid-cols-3" role="list" data-testid="off-duty">
            <li v-for="s in offDuty" :key="s.id" class="flex min-h-14 items-center gap-3 border-b border-default" :data-staff="s.name">
              <StaffFace :name="s.name" class="size-7.5 rounded-full text-meta" />
              <p class="min-w-0 flex-1 truncate text-base font-medium" :title="s.name">{{ who(s) }}</p>
              <UButton v-if="canOperate" size="sm" color="neutral" variant="ghost" :disabled="busy" @click="join(s)">到岗</UButton>
            </li>
          </ul>
        </section>

        <EmptyState v-if="!onDuty.length && !offDuty.length" title="队列暂无成员">
          <UButton v-if="canOperate && queue" @click="members?.start(queue)">选成员</UButton>
        </EmptyState>

        <section class="mt-12">
          <h2 class="mb-3 text-section font-semibold">今日接客<span v-if="rounds.length" class="ms-2 text-base font-normal text-dimmed tabular-nums">{{ rounds.length }}</span></h2>
          <ol v-if="rounds.length" class="row-list" data-testid="rotation-rounds">
            <li v-for="r in rounds" :key="r.id" class="flex min-h-14 items-center gap-3 text-sm">
              <span class="w-12 shrink-0 text-muted tabular-nums">{{ formatAttendanceTime(r.at) }}</span>
              <StaffFace :name="r.staff.name" class="size-7.5 rounded-full text-meta" />
              <span class="min-w-0 flex-1 truncate" :title="`${r.staff.name} ${roundText(r).who} ${roundText(r).items}`">
                <b class="text-base font-medium">{{ who(r.staff) }}</b>
                <template v-if="peekId(r)">
                  接
                  <CustomerPeek :customer-id="peekId(r)!">
                    <button type="button" class="tap-area hover:underline focus-visible:underline" aria-haspopup="dialog">{{ roundText(r).name }}</button>
                  </CustomerPeek>
                </template>
                <template v-else>{{ ' ' }}{{ roundText(r).who }}</template>
                <span v-if="roundText(r).items" class="ms-3 text-muted">{{ roundText(r).items }}</span>
              </span>
              <span class="shrink-0 text-meta text-muted">{{ r.designated ? '点客' : '轮牌' }}</span>
            </li>
          </ol>
          <EmptyState v-else title="今日暂无接客记录" />

          <!-- 跳过、休息、调顺序这些也都记着，收在下面，要查再展开。 -->
          <details v-if="events.length" class="mt-6">
            <summary class="unfold">全部记录 {{ events.length }} 条</summary>
            <ul class="mt-3 space-y-2 text-sm" data-testid="rotation-events">
              <li v-for="e in shownEvents" :key="e.id" class="flex gap-3">
                <span class="w-12 shrink-0 text-muted tabular-nums">{{ formatAttendanceTime(e.created_at) }}</span>
                <span>
                  <b class="font-medium">{{ who(e.staff) }}</b> {{ eventText(e) }}<span v-if="e.kind === 'skip' || e.kind === 'drag'" class="text-muted">，{{ who(e.actor) }} 操作</span>
                </span>
              </li>
            </ul>
            <UButton v-if="events.length > 8" size="sm" color="neutral" variant="ghost" class="mt-3" @click="showAllEvents = !showAllEvents">
              {{ showAllEvents ? '收起' : `显示全部 ${events.length} 条` }}
            </UButton>
          </details>
        </section>
      </template>
    </ListView>

    <FormModal v-model:open="skipOpen" :title="`跳过 ${skipTarget?.staff.name ?? ''}`" description="跳过将记入接客记录，按门店设置排到队尾或保留原位。" body-class="" submit-label="跳过" :loading="busy" @submit="submitSkip">
      <div ref="skipEl">
        <UFormField label="原因">
          <URadioGroup v-model="skipForm.reason" :items="SKIP_REASONS" orientation="horizontal" />
        </UFormField>
        <UFormField v-if="skipForm.reason === '其他'" label="说明" class="mt-4" required :error="formErrors.skipNote || undefined" data-field="skipNote">
          <UInput v-model="skipForm.note" maxlength="100" class="w-full" @update:model-value="modalErrors.clear('skipNote')" />
        </UFormField>
      </div>
    </FormModal>

    <FormModal v-model:open="restOpen" :title="`${restTarget?.staff.name ?? ''} 临时休息`" description="休息期间不接客，到时自动恢复等待，位置不变。" body-class="" submit-label="开始休息" :loading="busy" @submit="submitRest">
      <div ref="restEl">
        <UFormField label="休息时长（分钟）" :error="formErrors.restMinutes || undefined">
          <div class="flex flex-wrap items-center gap-2">
            <button v-for="m in REST_PRESETS" :key="m" type="button" :aria-pressed="restMinutes === m" class="h-8 rounded-full px-3 text-meta tabular-nums transition-colors" :class="restMinutes === m ? 'bg-picked text-picked-text' : 'text-muted hover:bg-hover hover:text-default'" @click="pickRestMinutes(m)">{{ m }}</button>
            <UInputNumber v-model="restMinutes" :min="1" :max="240" class="w-32" data-field="restMinutes" @update:model-value="modalErrors.clear('restMinutes')" />
          </div>
        </UFormField>
      </div>
    </FormModal>

    <FormModal v-model:open="moveOpen" :title="`调整 ${moveTarget?.staff.name ?? ''} 的顺序`" body-class="" submit-label="调整" :loading="busy" @submit="submitMove">
      <div ref="moveEl" class="space-y-5">
        <UFormField label="移到">
          <USelect v-model="moveForm.to" :items="moveOptions" class="w-full" />
        </UFormField>
        <UFormField label="原因" required :error="formErrors.moveReason || undefined" data-field="moveReason">
          <UInput v-model="moveForm.reason" maxlength="200" placeholder="例如：顾客等候过久，优先安排" class="w-full" @update:model-value="modalErrors.clear('moveReason')" />
        </UFormField>
      </div>
    </FormModal>

    <FormModal v-model:open="nameOpen" :title="nameForm.id ? '队列改名' : '新建轮牌队列'" body-class="" :submit-label="nameForm.id ? '保存' : '新建'" :loading="nameSaving" :blocked="nameForm.name.trim() ? '' : '请填写名称'" @submit="submitName">
      <div ref="nameEl">
        <UFormField label="名称" required :error="formErrors.queueName || undefined" data-field="queueName">
          <UInput v-model="nameForm.name" maxlength="20" placeholder="例如：剪发牌" class="w-full" @update:model-value="modalErrors.clear('queueName')" @keydown.enter="!isImeKey($event) && submitName()" />
        </UFormField>
      </div>
    </FormModal>

    <FormModal v-model:open="deactivateOpen" :title="`停用「${queue?.name ?? ''}」？`" description="停用后不再显示，记录保留，可重新启用。" submit-label="停用" submit-color="error" :loading="activeSaving" @submit="queue && setActive(queue, false)" />

    <RotationMembersModal ref="members" @saved="onMembersSaved" />
    <RotationHalfItemsModal ref="halfItems" />
  </div>
</template>

<style scoped>
.wall { display: grid; grid-template-columns: repeat(auto-fill, minmax(8rem, 1fr)); gap: 32px 18px; }
</style>
