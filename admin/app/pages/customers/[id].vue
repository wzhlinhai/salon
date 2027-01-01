<script setup lang="ts">
import type { components } from '~/utils/api'
import type { StripItem } from '~/components/FigureStrip.vue'
import { isImeKey } from '~/utils/ime'

// 顾客档案：页头是姓名和过敏信息，下面一条关键数字；左边上次到店（可以按此开单）、历史到店和资料，右边偏好禁忌、卡项、红包、欠款和到店间隔。
definePageMeta({ permission: 'customer.view', title: '顾客', canvas: true })

type Customer = components['schemas']['Customer']
type LabelInput = components['schemas']['AddSafetyLabelInput']
type Overview = components['schemas']['CustomerOverview']
type HistoryItem = components['schemas']['ServiceHistoryItem']
type MemoryField = 'hair_texture' | 'preferences' | 'dislikes' | 'note'

const route = useRoute()
const router = useRouter()
const crumbTitle = useState('page-crumb-title', () => '')
const id = computed(() => String(route.params.id))
const props = reactive({ id })
const api = useApi()
const toast = useToast()
const { can } = useMe()
const rosterMemo = useRosterMemo()
const NONE = 'none'

// 详情资料
const customer = ref<Customer | null>(null)
// 从名册点进来的：名字和手机号先写上，资料读到了原地换。
const incoming = shallowRef(takeName(props.id))
const nameEl = useTemplateRef<HTMLElement>('nameEl')
const loadError = ref('')
const { businessDate: today, error: todayError, load: loadToday } = useStoreToday()
const profileEditor = useModalForm()
const { open: editing } = profileEditor
const profile = reactive({
  name: '',
  gender: NONE,
  source: NONE,
  note: '',
  aliases: [] as string[]
})
const customerGuard = useRequestGuard()
const savingIds = ref(new Set<string>())
const saving = computed(() => savingIds.value.has(props.id))
const sources = ref<components['schemas']['CustomerSource'][]>([])
const staffOptions = ref<components['schemas']['StaffOption'][]>([])
const staffRoster = useStaffRoster()
const genderItems = [
  { label: '未填写', value: NONE },
  { label: '男', value: 'male' },
  { label: '女', value: 'female' }
]
const genderName = (value: string | null) => value === 'male' ? '男' : value === 'female' ? '女' : '未填写'
const customerName = (c: Customer) => c.name || (c.unidentified ? UNIDENTIFIED_CUSTOMER : UNNAMED_CUSTOMER)
const sourceItems = computed(() => [
  { label: '不设来源', value: NONE },
  ...sources.value
    .filter(s => s.active || s.id === customer.value?.source?.id)
    .map(s => ({ label: s.name + (s.active ? '' : '（已停用）'), value: s.id }))
])
const detailGuard = useRequestGuard()
const kept = useKept('customer', { customer }, () => [props.id])
// 刚看过这位：第一次读的时候留着上次的，读到了原地换。
let revisit = kept.restored

// withHistory=false：只改了顾客资料（记住的事、负责人），做过的头发不用重取，免得「上次」闪一下、前面点开的那次退回最近一次。
// 做过的头发等读到顾客再取：已合并的顾客，记录都转到了保留的那位，后端按不存在回 404。
// 清了记录就欠一次重取：被后一次 load(false) 顶掉或断网，由当前这次在 finally 里还上，不会一直停在加载骨架。
let historyOwed = false

async function load(withHistory = true) {
  const id = props.id
  const request = detailGuard.next()
  loadError.value = ''
  const keep = revisit
  revisit = false
  if (customer.value) crumbTitle.value = customerName(customer.value)
  // 修改记录收在侧滑里，开着才读；关着先清掉，下次打开重读，看到的总是最新的。
  if (can('audit_log.view') && logsOpen.value) logs.reload()
  else logs.clear()
  loadOverview()
  if (withHistory) {
    historyAction.invalidate()
    if (!keep) {
      historyItems.value = []
      historyHasMore.value = false
    }
    historyPending.value = true
    historyOwed = true
  }
  let found: Customer | undefined
  try {
    const res = await api.POST('/api/ops/get_customer', { body: { id } })
    if (id !== props.id || !request()) return
    found = res.data
    if (res.data) {
      customer.value = res.data
      crumbTitle.value = customerName(res.data)
      kept.save()
    } else {
      kept.drop()
      loadError.value = errorText(res.error)
      toast.add({ title: loadError.value, color: 'error' })
    }
  } finally {
    if (historyOwed && id === props.id && request()) {
      historyOwed = false
      if (found && !found.merged_into) void fetchHistory(0, keep)
      else {
        historyPending.value = false
        historyItems.value = []
      }
    }
  }
}

// 按发起时的顾客保存：成功总是刷新列表，仅当前顾客提示并执行后续操作（默认重载详情）。
async function act<R>(
  request: (id: string) => Promise<{ data?: R, error?: unknown }>,
  message: string,
  onDone: (data: R) => void = () => {
    load()
  },
  notify: () => boolean = () => true
): Promise<boolean> {
  const id = props.id
  if (savingIds.value.has(id)) return false
  const current = customerGuard.hold()
  savingIds.value.add(id)
  try {
    const { data, error } = await request(id)
    if (id !== props.id || !current()) {
      if (!data) toast.add({ title: errorText(error), color: 'error' })
      return false
    }
    if (notify()) toast.add({ title: data ? message : errorText(error), color: data ? 'success' : 'error' })
    if (data) onDone(data)
    return !!data
  } finally {
    savingIds.value.delete(id)
  }
}

function edit() {
  const c = customer.value!
  profileEditor.begin(() => Object.assign(profile, {
    name: c.name ?? '',
    gender: c.gender ?? NONE,
    source: c.source?.id ?? NONE,
    note: c.note ?? '',
    aliases: [...c.aliases]
  }))
}

// 资料是整体替换：没在改的字段原样带回去，免得被清空。
function profileBody(id: string, patch: Partial<Record<'name' | 'gender' | 'source' | MemoryField, string>>) {
  const c = customer.value!
  const value = (key: 'name' | MemoryField) => (key in patch ? patch[key] : c[key]) || undefined
  const gender = 'gender' in patch ? patch.gender : c.gender ?? NONE
  const source = 'source' in patch ? patch.source : c.source?.id ?? NONE
  return {
    id,
    name: value('name'),
    gender: gender === NONE ? undefined : gender as 'male' | 'female',
    source_id: source === NONE ? undefined : source,
    note: value('note'),
    hair_texture: value('hair_texture'),
    preferences: value('preferences'),
    dislikes: value('dislikes')
  }
}

async function saveProfile() {
  await profileEditor.save(async (current) => {
    // 资料和别名一次保存。重开同一位顾客时，写完原来的内容，不能借用新表单或关掉它。
    if (!await act(id => api.POST('/api/ops/update_customer_profile', {
      body: {
        ...profileBody(id, { name: profile.name, gender: profile.gender, source: profile.source, note: profile.note }),
        aliases: [...profile.aliases]
      }
    }), '资料已保存', () => load(false), current)) return
    if (current()) editing.value = false
  })
}

// 记住的事：点一条就地改，保存只改这一条。
const memoryFields: { key: MemoryField, label: string }[] = [
  { key: 'hair_texture', label: '发质' },
  { key: 'preferences', label: '偏好' },
  { key: 'dislikes', label: '禁忌' },
  { key: 'note', label: '备注' }
]
const memoryEditing = ref<MemoryField | null>(null)
const memoryDraft = ref('')
// 记过的一项一行；没记的并成一行，点哪项就记哪项。
const memoryShown = computed(() => memoryFields.filter(field => customer.value?.[field.key] || memoryEditing.value === field.key))
const memoryBlank = computed(() => memoryFields.filter(field => !memoryShown.value.includes(field)))

function editMemory(key: MemoryField) {
  memoryDraft.value = customer.value?.[key] ?? ''
  memoryEditing.value = key
}

async function saveMemory() {
  const key = memoryEditing.value
  if (!key) return
  if (await act(id => api.POST('/api/ops/update_customer_profile', {
    body: profileBody(id, { [key]: memoryDraft.value.trim() })
  }), '已记录', () => load(false))) {
    memoryEditing.value = null
  }
}

// 负责人：在资料里直接换，只有能分配负责人的人能改。
const responsibleItems = computed(() => {
  const now = customer.value?.responsible
  const staff = staffOptions.value.filter(s => s.active || s.id === now?.id).map(s => ({ label: s.name, value: s.id }))
  if (now && !staff.some(s => s.value === now.id)) staff.unshift({ label: now.name, value: now.id })
  return [{ label: '不设负责人', value: NONE }, ...staff]
})

async function assignResponsible(staffID: string | null) {
  await act(id => api.POST('/api/ops/assign_customer_responsible', {
    body: { customer_ids: [id], staff_id: staffID ?? undefined }
  }), '负责人已改', () => load(false))
}

// 与列表共用顾客概况：已结订单、消费间隔、下次预约。
const overview = ref<Overview | null>(null)
const overviewGuard = useRequestGuard()
const keptOverview = useKept('customer-overview', { overview }, () => [props.id])

const overviewFailed = ref('')

// 同一位顾客重读时留着旧数，顶上的数字不闪；换了人才清掉。
async function loadOverview() {
  const current = overviewGuard.next()
  if (overview.value?.customer.id !== props.id) overview.value = null
  overviewFailed.value = ''
  const { data, error } = await api.POST('/api/ops/list_customer_overview', { body: { customer_id: props.id, limit: 1 } })
  if (!current()) return
  if (!data) {
    keptOverview.drop()
    overviewFailed.value = errorText(error)
    return
  }
  overview.value = data.items.find(row => row.customer.id === props.id) ?? null
  keptOverview.save()
}

// 做过的项目按单分组，新的在前：最近一次放在「上次到店」，更早的列在「历史到店」。
const historyAction = useGuardedAction()
const historyItems = ref<HistoryItem[]>([])
const historyHasMore = ref(false)
const historyPending = ref(false)
const keptHistory = useKept('customer-history', { historyItems, historyHasMore }, () => [props.id])
const historyLoading = computed(() => historyPending.value || historyAction.busy.value)

async function fetchHistory(offset: number, keep = false) {
  if (!offset && !keep) {
    historyItems.value = []
    historyHasMore.value = false
  }
  historyPending.value = false
  await historyAction.post(
    () => api.POST('/api/ops/list_service_history', { body: { customer_id: props.id, limit: SERVICE_HISTORY_PAGE, offset } }),
    (data) => {
      historyItems.value = offset ? [...historyItems.value, ...data.items] : data.items
      historyHasMore.value = historyItems.value.length < data.total
      keptHistory.save()
    },
    { onError: keptHistory.drop }
  )
}

interface Visit { orderID: string, date: string, items: HistoryItem[], staff: string, lead: string }
const visits = computed(() => {
  const list: Visit[] = []
  for (const item of historyItems.value) {
    let visit = list.find(v => v.orderID === item.order_id)
    if (!visit) list.push(visit = { orderID: item.order_id, date: item.business_date, items: [], staff: '', lead: '' })
    visit.items.push(item)
  }
  for (const visit of list) {
    const names = [...new Set(visit.items.flatMap(item => item.staff.map(s => s.name)))]
    visit.staff = names.join('、')
    visit.lead = names[0] ?? ''
  }
  return list
})
const lastVisit = computed(() => visits.value[0] ?? null)
const earlier = computed(() => visits.value.slice(1))
const EARLIER_SHOWN = 4
const showAll = ref(false)
const againLink = (visit: Visit) => `/cashier?open=customer&customer=${props.id}&items=${[...new Set(visit.items.map(item => item.item.id))].join(',')}`

function dayText(value: string) {
  if (value === today.value) return '今天'
  return `${value.slice(0, 4) === (today.value || storeCalendarDay()).slice(0, 4) ? '' : `${value.slice(0, 4)}年`}${shortDate(value)}`
}

// 就地记配方：同一时间只开一处。从收银「记配方」「改配方」来时网址带 ?record=项目行，读到这一行就直接打开并滚过去。
const recordEditing = ref<string | null>(null)

// 保存期间做过的头发可能被重读过，按项目行找当前那一份再写上。
function recordSaved(item: HistoryItem, record: components['schemas']['ServiceRecord']) {
  const current = historyItems.value.find(row => row.order_item_id === item.order_item_id)
  if (current) current.record = record
  recordEditing.value = null
}

watch(() => [route.query.record, historyItems.value] as const, async ([target]) => {
  const found = historyItems.value.find(item => item.order_item_id === target)
  if (typeof target !== 'string' || !found) return
  if (earlier.value.slice(EARLIER_SHOWN).some(visit => visit.orderID === found.order_id)) showAll.value = true
  recordEditing.value = target
  router.replace({ query: { ...route.query, record: undefined } })
  await nextTick()
  document.querySelector(`[data-record-form="${target}"]`)?.scrollIntoView({ block: 'center' })
})

// 到店间隔：相邻两个营业日隔几天，画最近 12 次。同一天的几单算一天。
const gaps = computed(() => {
  const days = [...new Set(visits.value.map(visit => visit.date))].sort()
  return days.slice(1).map((day, i) => ({ from: days[i]!, to: day, days: Math.round((Date.parse(day) - Date.parse(days[i]!)) / 86400000) })).slice(-12)
})
const gapPeak = computed(() => Math.max(1, ...gaps.value.map(gap => gap.days)))
const gapAt = ref<number | null>(null)
const gapText = computed(() => {
  const gap = gapAt.value === null ? null : gaps.value[gapAt.value]
  return gap ? `${dayText(gap.from)}至${dayText(gap.to)}，${gap.days} 天` : ''
})
// 页面顶上的关键数字：没有的写「—」，不写成零。
const strip = computed<StripItem[] | undefined>(() => {
  const o = overview.value
  if (!o) return undefined
  const since = o.days_since_last_visit
  const next = o.next_appointment
  return [
    { key: 'stored_balance', label: '储值余额', money: zeroText(o.stored_balance) ? undefined : o.stored_balance, note: o.count_remaining ? `次卡另剩 ${countText(o.count_remaining)} 次` : '' },
    { key: 'total_spend', label: '累计消费', money: o.visit_count ? o.total_spend : undefined, note: settledOrderCount(o) },
    { key: 'since_last', label: '距上次到店', text: since === null ? '' : since ? countText(since) : '今天', unit: since ? '天' : '', note: next ? `下次 ${nextText(next.starts_at)} ${next.staff.name}` : '' },
    { key: 'cycle_days', label: o.cycle_days ? '平均间隔' : '到店间隔', text: o.cycle_days ? countText(o.cycle_days) : '', unit: '天', note: o.overdue_days ? `已超 ${countText(o.overdue_days)} 天` : '' }
  ]
})

// 页头「更多」菜单
const cards = ref<{ open: () => void } | null>(null)
const redPackets = ref<{ editIssue: () => void } | null>(null)
const debts = ref<{ editHistory: () => void } | null>(null)
const moreItems = computed(() => {
  const c = customer.value
  if (!c || c.merged_into) return []
  return [
    ...(can('card.sell') ? [{ label: '开卡', run: () => cards.value?.open() }, { label: '发放红包', run: () => redPackets.value?.editIssue() }] : []),
    ...(can('data.import_export') && today.value ? [{ label: '登记历史欠款', run: () => debts.value?.editHistory() }] : []),
    ...((!c.phone && can('customer.edit')) || (c.phone && can('customer.merge')) ? [{ label: c.phone ? '修改手机号' : '添加手机号', run: openPhone }] : []),
    ...(can('customer.safety_label') && today.value ? [{ label: '添加安全标签', run: openLabel }] : []),
    ...(can('customer.merge') ? [{ label: '合并重复顾客', run: openMerge }] : [])
  ]
})
const facts = computed(() => {
  const c = customer.value
  if (!c) return []
  return [
    { label: '来源', text: c.source?.name ?? '未填写' },
    { label: '性别', text: genderName(c.gender) },
    { label: '建档', text: createdOn.value }
  ]
})

// 修改记录从右侧滑出，开着时网址带 ?tab=logs，刷新和转发都还在。
const logsOpen = computed({
  get: () => route.query.tab === 'logs' && can('audit_log.view'),
  set: open => router.replace({ query: { ...route.query, tab: open ? 'logs' : undefined } })
})

watch(logsOpen, (open) => {
  if (open) logs.reload()
})

const createdOn = computed(() => customer.value
  ? storeCalendarDay(customer.value.created_at)
  : '')

// 手机号
const phoneOpen = ref(false)
const phone = ref('')

function openPhone() {
  phone.value = ''
  phoneOpen.value = true
}

async function savePhone() {
  const path = customer.value?.phone ? '/api/ops/change_customer_phone' : '/api/ops/add_customer_phone'
  if (await act(id => api.POST(path, { body: { id, phone: phone.value } }), '手机号已保存')) {
    phoneOpen.value = false
  }
}

// 安全标签
const labelOpen = ref(false)
const label = reactive({
  kind: 'allergy' as LabelInput['kind'],
  source: 'customer_said' as LabelInput['source'],
  observed_on: '',
  note: ''
})
const revokeTarget = ref<components['schemas']['SafetyLabel'] | null>(null)
const labelSources: Record<string, string> = {
  customer_said: '顾客自述',
  staff_observed: '员工观察'
}

function openLabel() {
  Object.assign(label, {
    kind: 'allergy',
    source: 'customer_said',
    observed_on: today.value,
    note: ''
  })
  labelOpen.value = true
}

async function addLabel() {
  if (await act(id => api.POST('/api/ops/add_safety_label', {
    body: { ...label, customer_id: id, note: label.note || undefined }
  }), '安全标签已添加')) {
    labelOpen.value = false
  }
}

function setRevokeOpen(open: boolean) {
  if (!open) {
    revokeTarget.value = null
  }
}

async function revoke() {
  const target = revokeTarget.value
  if (!target) return
  if (await act(id => api.POST('/api/ops/revoke_safety_label', {
    body: { customer_id: id, id: target.id }
  }), '安全标签已撤销')) {
    revokeTarget.value = null
  }
}

// 合并
const mergeOpen = ref(false)
const mergeQuery = ref('')
const mergeOffset = ref(0)
const mergeHasNext = ref(false)
const candidates = ref<Customer[]>([])
const other = ref<Customer | null>(null)
const keepID = ref('')
const mergeConfirm = ref(false)
let timer: ReturnType<typeof setTimeout> | undefined
const mergeSearchAction = useGuardedAction()
const { busy: searching } = mergeSearchAction

function openMerge() {
  mergeQuery.value = ''
  mergeOffset.value = 0
  candidates.value = []
  other.value = null
  keepID.value = props.id
  mergeConfirm.value = false
  mergeOpen.value = true
  searchMerge()
}

async function searchMerge() {
  clearTimeout(timer)
  await mergeSearchAction.post(
    () => api.POST('/api/ops/search_customers', {
      body: {
        query: mergeQuery.value,
        include_unidentified: true,
        limit: 50,
        offset: mergeOffset.value
      }
    }),
    (data) => {
      candidates.value = data.items.filter(c => c.id !== props.id)
      mergeHasNext.value = data.items.length === 50
    }
  )
}

function searchCandidates() {
  mergeOffset.value = 0
  searchMerge()
}

function changeMergePage(change: number) {
  mergeOffset.value += change * 50
  searchMerge()
}

function selectCandidate(c: Customer) {
  other.value = c
  keepID.value = props.id
}

watch(mergeQuery, () => {
  mergeSearchAction.invalidate()
  clearTimeout(timer)
  candidates.value = []
  other.value = null
  keepID.value = props.id
  timer = setTimeout(searchCandidates, 300)
})

async function merge() {
  const target = other.value
  if (!target) return
  await act(id => api.POST('/api/ops/merge_customers', {
    body: {
      keep_id: keepID.value,
      merged_id: keepID.value === id ? target.id : id
    }
  }), '顾客已合并', (data) => {
    mergeConfirm.value = false
    mergeOpen.value = false
    if (data.keep.id === props.id) load()
    else navigateTo(`/customers/${data.keep.id}`)
  })
}

// 操作日志
const logs = useCursorList(async (beforeId) => {
  const { data, error } = await api.POST('/api/ops/list_audit_log', {
    body: { target_id: props.id, before_id: beforeId }
  })
  return { data: data?.entries, error }
})

const actions: Record<string, string> = {
  create_customer: '新建顾客',
  update_customer_profile: '修改资料',
  add_customer_phone: '添加手机号',
  change_customer_phone: '修改手机号',
  add_safety_label: '添加安全标签',
  revoke_safety_label: '撤销安全标签',
  merge_customers: '合并顾客',
  assign_customer_responsible: '分配负责人',
  hand_over_customers: '负责人交接'
}

// 一条修改记录只列出改动的字段；新建等没有改前的记录列出填了的字段。
interface LogField { label: string, value: string, empty: boolean }
interface LogChange { label: string, before: string | null, after: string }

function logFields(value: unknown): LogField[] | null {
  if (!value || typeof value !== 'object') return null
  const c = value as Customer
  const labels = c.active_safety_labels?.map(l =>
    `${safetyLabelNames[l.kind]}（${labelSources[l.source]}，${l.observed_on}，${l.note || '无备注'}）`
  ).join('、')
  const field = (label: string, text: string | null | undefined, fallback: string) => ({ label, value: text || fallback, empty: !text })
  return [
    field('姓名', c.unidentified ? '未识别顾客' : c.name, '未填写'),
    field('手机号', c.phone, '未留'),
    field('性别', c.gender ? genderName(c.gender) : '', '未填写'),
    field('来源', c.source?.name, '未填写'),
    field('负责人', c.responsible?.name, '不设'),
    field('备注', c.note, '无'),
    field('安全标签', labels, '无'),
    field('状态', c.merged_into ? '已合并' : '', '正常')
  ]
}

const phoneActions = new Set(['add_customer_phone', 'change_customer_phone'])

function logChanges(entry: { action: string, before?: unknown, after?: unknown }): LogChange[] {
  const before = logFields(entry.before)
  const after = logFields(entry.after) ?? []
  if (!before) return after.filter(f => !f.empty).map(f => ({ label: f.label, before: null, after: f.value }))
  const changes: LogChange[] = after
    .map((f, i) => ({ label: f.label, before: before[i]!.value, after: f.value }))
    .filter(change => change.before !== change.after)
  // 看不到完整号码时，只改中间四位的前后打码相同，仍要说明号码改过
  if (phoneActions.has(entry.action) && !changes.some(c => c.label === '手机号')) {
    changes.unshift({ label: '手机号', before: null, after: '已修改' })
  }
  return changes
}

const logEntries = computed(() => logs.items.value.map(entry => ({ entry, changes: logChanges(entry) })))

// 读取档案及营业日，切换顾客时关闭编辑入口
watch(() => props.id, () => {
  customerGuard.next()
  memoryEditing.value = null
  recordEditing.value = null
  showAll.value = false
  gapAt.value = null
  customer.value = null
  incoming.value = null
  editing.value = false
  phoneOpen.value = false
  labelOpen.value = false
  mergeOpen.value = false
  mergeConfirm.value = false
  revokeTarget.value = null
  other.value = null
  candidates.value = []
  mergeSearchAction.invalidate()
  clearTimeout(timer)
  load()
})

const businessDateGuard = useRequestGuard()

// AI 改了顾客档案、卡、欠款或她的预约（档案上显示下一次预约），档案跟着重读（#616）。
onDataChanged(['customers', 'cards', 'appointments'], () => void load())
// 告诉 AI 员工正在看这位顾客的档案（见 usePageContext.ts）；后端按员工权限重新查。
usePageContext(() => ({ page: '顾客档案', kind: 'customer', id: id.value }))

onMounted(() => {
  if (incoming.value) flyName(nameEl.value, incoming.value)
})
const scrollKept = useScrollKept()
onBeforeRouteLeave((to) => {
  if (!customer.value || !nameEl.value || to.fullPath !== rosterMemo.value?.path) return
  handOffName(props.id, customerName(customer.value), customer.value.phone ?? '', nameEl.value)
  scrollKept.value = true
})

onMounted(async () => {
  const current = businessDateGuard.next()
  load()
  api.POST('/api/ops/list_customer_sources', { body: {} }).then(({ data }) => {
    if (data) sources.value = data.items
  })
  if (can('customer.assign')) {
    staffRoster.load({ force: true }).then(({ data }) => {
      if (data) staffOptions.value = data.staff
    })
  }
  const loaded = await loadToday()
  if (!current()) return
  if (!loaded) toast.add({ title: todayError.value, color: 'error' })
})

onBeforeUnmount(() => {
  clearTimeout(timer)
  crumbTitle.value = ''
})
</script>

<template>
  <div class="w-full">
    <div class="px-(--gutter) pt-4 pb-16 sm:pt-6" data-testid="customer-profile">
      <NuxtLink :to="rosterMemo?.path ?? '/customers'" class="back-link tap-area max-sm:hidden"><UIcon name="i-lucide-chevron-left" class="size-4" aria-hidden="true" />顾客</NuxtLink>
      <header v-if="customer || incoming" class="flex flex-wrap items-center gap-x-2 gap-y-3">
        <div class="me-auto flex min-w-0 flex-wrap items-baseline gap-x-3 gap-y-1">
          <h1 ref="nameEl" class="text-name font-semibold wrap-anywhere">{{ customer ? customerName(customer) : incoming?.name }}</h1>
          <span v-if="customer?.aliases.length" class="text-sm wrap-anywhere text-muted" data-testid="customer-aliases">别名：{{ customer.aliases.join('、') }}</span>
          <span class="text-sm text-muted tabular-nums">{{ (customer ?? incoming)?.phone || '未留手机号' }}</span>
        </div>
        <template v-if="customer && !customer.merged_into">
          <MoreMenu v-if="moreItems.length" label="更多" :items="moreItems" />
          <UButton v-if="can('booking.manage')" :to="`/bookings?book=${customer.id}`" color="neutral" variant="ghost">新建预约</UButton>
          <PrimaryAction>
            <UButton v-if="can('order.create')" :to="`/cashier?open=customer&customer=${customer.id}`">开单</UButton>
          </PrimaryAction>
        </template>
      </header>

      <template v-if="customer">
        <div v-if="customer.merged_into" class="mt-4 flex flex-wrap items-center gap-3 text-base">
          <span>已合并到其他顾客</span>
          <UButton size="sm" color="neutral" variant="ghost" :to="`/customers/${customer.merged_into}`">查看保留的顾客</UButton>
        </div>

        <div v-if="customer.active_safety_labels.length" class="mt-3 space-y-1" data-testid="customer-labels">
          <div v-for="l in customer.active_safety_labels" :key="l.id" class="flex min-h-8 flex-wrap items-center gap-x-3 text-base">
            <span class="flex items-center gap-2 font-semibold" :class="l.kind === 'allergy' && 'text-error'"><UIcon name="i-lucide-triangle-alert" class="size-5" aria-hidden="true" /><span>{{ safetyLabelNames[l.kind] }}</span></span>
            <span class="whitespace-pre-wrap wrap-anywhere">{{ l.note || '无备注' }}</span>
            <span class="text-meta text-muted tabular-nums">{{ labelSources[l.source] }}，{{ dayText(l.observed_on) }}</span>
            <UButton v-if="!customer.merged_into && can('customer.safety_label')" size="sm" color="neutral" variant="ghost" :aria-label="`撤销${safetyLabelNames[l.kind]}`" @click="revokeTarget = l">撤销</UButton>
          </div>
        </div>
        <div v-if="!customer.merged_into && !customer.active_safety_labels.some(l => l.kind === 'allergy')" class="mt-3 flex min-h-8 flex-wrap items-center gap-3 text-base">
          <span>{{ ASK_ALLERGY }}</span>
          <UButton v-if="can('customer.safety_label') && today" size="sm" color="neutral" variant="ghost" @click="openLabel">添加安全标签</UButton>
        </div>

        <LoadError v-if="!customer.merged_into && overviewFailed" class="mt-6" title="余额和消费加载失败" :hint="overviewFailed" @retry="loadOverview()" />
        <FigureStrip v-else-if="!customer.merged_into" class="mt-6" :items="strip" data-testid="customer-summary" />

        <!-- 两列各排各的，框跟着内容高。 -->
        <div class="mt-6 grid items-start gap-6 md:grid-cols-[minmax(0,1.3fr)_minmax(0,1fr)]" data-columns>
          <div class="min-w-0 space-y-6">
            <BoxSection v-if="!customer.merged_into" title="上次到店" data-testid="customer-last">
              <template v-if="lastVisit" #aside><span class="text-muted">{{ dayText(lastVisit.date) }}，{{ lastVisit.staff }}</span></template>
              <ListSkeleton v-if="historyLoading && !visits.length" :rows="2" />
              <EmptyState v-else-if="!lastVisit" title="暂无服务记录" />
              <div v-else class="space-y-5" data-testid="customer-open-visit">
                <ServiceNote
                  v-for="(item, i) in lastVisit.items"
                  :key="item.order_item_id"
                  large
                  :item="item"
                  :editing="recordEditing === item.order_item_id"
                  @update:editing="recordEditing = $event ? item.order_item_id : null"
                  @saved="recordSaved(item, $event)"
                >
                  <UButton v-if="!i && can('order.create')" size="sm" color="neutral" variant="ghost" :to="againLink(lastVisit)">按此开单</UButton>
                </ServiceNote>
              </div>
            </BoxSection>

            <BoxSection v-if="earlier.length" title="历史到店" data-testid="customer-history">
              <!-- 头像之间一道竖线，把几次串成一条时间线；最后一次下面没有线。 -->
              <ol>
                <li v-for="visit in showAll ? earlier : earlier.slice(0, EARLIER_SHOWN)" :key="visit.orderID" class="group/visit relative flex gap-4 pb-6 last:pb-0" data-testid="customer-visit">
                  <i class="absolute top-10 bottom-1 left-4.5 border-l border-fill-hover group-last/visit:hidden" aria-hidden="true" />
                  <StaffFace :name="visit.lead" class="size-9 rounded-full text-sm" />
                  <div class="min-w-0 flex-1">
                    <div class="flex min-h-9 flex-wrap items-center gap-x-3 gap-y-1">
                      <p class="text-base font-medium tabular-nums">{{ dayText(visit.date) }}</p>
                      <p class="min-w-0 text-sm wrap-anywhere text-muted">{{ visit.staff }}</p>
                    </div>
                    <div class="mt-1 space-y-2">
                      <ServiceNote
                        v-for="(item, n) in visit.items"
                        :key="item.order_item_id"
                        :item="item"
                        :editing="recordEditing === item.order_item_id"
                        @update:editing="recordEditing = $event ? item.order_item_id : null"
                        @saved="recordSaved(item, $event)"
                      >
                        <UButton v-if="!n && can('order.create')" size="sm" color="neutral" variant="ghost" :to="againLink(visit)" :aria-label="`按${dayText(visit.date)}的项目开单`">按此开单</UButton>
                      </ServiceNote>
                    </div>
                  </div>
                </li>
              </ol>
              <div v-if="earlier.length > EARLIER_SHOWN" class="mt-4 flex items-center gap-5">
                <ShowAll v-model="showAll" :total="earlier.length" :short="EARLIER_SHOWN" :more="historyHasMore" unit="次" class="mt-0!" />
                <UButton v-if="showAll && historyHasMore" :loading="historyLoading" size="sm" color="neutral" variant="ghost" @click="fetchHistory(historyItems.length)">加载更多</UButton>
              </div>
            </BoxSection>

            <BoxSection title="资料">
              <template #aside>
                <span class="flex gap-2">
                  <UButton v-if="can('audit_log.view')" size="sm" color="neutral" variant="ghost" @click="logsOpen = true">修改记录</UButton>
                  <UButton v-if="!customer.merged_into && can('customer.edit')" size="sm" color="neutral" variant="ghost" @click="edit">修改资料</UButton>
                </span>
              </template>
              <dl class="-my-2 divide-y divide-line text-base tabular-nums [&>div]:flex [&>div]:min-h-11 [&>div]:items-center [&_dt]:w-24 [&_dt]:shrink-0 [&_dt]:text-sm [&_dt]:text-muted">
                <div>
                  <dt>负责人</dt>
                  <dd class="min-w-0 flex-1" data-testid="customer-responsible">
                    <USelect v-if="can('customer.assign') && !customer.merged_into" :model-value="customer.responsible?.id ?? NONE" :items="responsibleItems" aria-label="负责人" class="w-full max-w-50" @update:model-value="assignResponsible($event === NONE ? null : $event)" />
                    <template v-else>{{ customer.responsible?.name ?? '不设负责人' }}</template>
                  </dd>
                </div>
                <div v-for="fact in facts" :key="fact.label"><dt>{{ fact.label }}</dt><dd class="min-w-0 flex-1">{{ fact.text }}</dd></div>
              </dl>
            </BoxSection>
          </div>

          <div class="min-w-0 space-y-6">
            <BoxSection title="偏好与禁忌" data-testid="customer-memory">
              <div>
                <div v-for="field in memoryShown" :key="field.key" :data-memory="field.key">
                  <div v-if="memoryEditing === field.key" class="py-2">
                    <p class="mb-1 text-sm text-muted">{{ field.label }}</p>
                    <UTextarea v-model="memoryDraft" :aria-label="field.label" autoresize :rows="2" autofocus class="w-full" @keydown.esc.stop="memoryEditing = null" />
                    <div class="mt-2 flex justify-end gap-2">
                      <UButton size="sm" color="neutral" variant="ghost" @click="memoryEditing = null">取消</UButton>
                      <UButton size="sm" :loading="saving" @click="saveMemory">保存</UButton>
                    </div>
                  </div>
                  <button
                    v-else
                    type="button"
                    class="group/mem -mx-3 grid w-[calc(100%+1.5rem)] grid-cols-[3.5rem_minmax(0,1fr)_auto] items-baseline rounded-md px-3 py-1 text-start transition-colors enabled:cursor-pointer enabled:hover:bg-row-hover disabled:cursor-default"
                    :disabled="!can('customer.edit') || !!customer.merged_into"
                    :aria-label="`编辑${field.label}：${customer[field.key]}`"
                    @click="editMemory(field.key)"
                  >
                    <span class="text-sm text-muted">{{ field.label }}</span>
                    <span class="text-base whitespace-pre-wrap wrap-anywhere" :class="field.key === 'dislikes' && 'font-semibold'">{{ customer[field.key] }}</span>
                    <UIcon
                      v-if="can('customer.edit') && !customer.merged_into"
                      name="i-lucide-pencil"
                      class="ms-3 size-4 self-center text-dimmed opacity-0 transition-opacity group-hover/mem:opacity-100 group-focus-visible/mem:opacity-100 any-pointer-coarse:opacity-100"
                      aria-hidden="true"
                    />
                  </button>
                </div>
                <div v-if="memoryBlank.length" class="flex min-h-7 flex-wrap items-center gap-2 text-sm" data-testid="memory-blank">
                  <span class="me-1 text-muted">未记录</span>
                  <template v-for="field in memoryBlank" :key="field.key">
                    <UButton v-if="can('customer.edit') && !customer.merged_into" size="sm" color="neutral" variant="ghost" :aria-label="`编辑${field.label}：未记录`" @click="editMemory(field.key)">{{ field.label }}</UButton>
                    <span v-else class="text-muted">{{ field.label }}</span>
                  </template>
                </div>
              </div>
            </BoxSection>

            <!-- 已合并的顾客，卡、欠款、红包都随合并转到保留的那位，后端对这里按不存在处理：不挂载，免得读一次弹一次错。 -->
            <aside v-if="!customer.merged_into" class="space-y-6" data-testid="customer-rail">
              <CustomerCards :id="customer.id" ref="cards" @changed="loadOverview()" />
              <CustomerRedPackets :id="customer.id" ref="redPackets" />
              <CustomerDebts :id="customer.id" ref="debts" :today="today" />
              <BoxSection v-if="gaps.length > 1" title="到店间隔" data-testid="customer-gaps" @mouseleave="gapAt = null">
                <template v-if="gapText" #aside><span class="text-muted">{{ gapText }}</span></template>
                <!-- 次数少时每根一样宽、靠左排，不撑满一栏。 -->
                <div :style="{ maxWidth: `${Math.max(gaps.length * 56, 200)}px` }">
                  <ol class="flex h-38 gap-1.5 tabular-nums" aria-label="最近到店间隔">
                    <li v-for="(gap, i) in gaps" :key="gap.to" class="flex flex-1 flex-col items-center justify-end" @mouseenter="gapAt = i">
                      <small class="mb-1 text-meta text-muted">{{ gap.days }}<span class="sr-only"> 天</span></small>
                      <i class="w-full max-w-8 rounded-tick" :class="i === gaps.length - 1 ? 'bg-ink' : gapAt === i ? 'bg-bar-hover' : 'bg-bar'" :style="{ height: `calc((100% - 28px) * ${gap.days / gapPeak})` }" aria-hidden="true" />
                    </li>
                  </ol>
                  <p class="mt-2 flex justify-between gap-3 text-meta whitespace-nowrap text-muted tabular-nums"><span>{{ dayText(gaps[0]!.from) }}</span><span>{{ dayText(gaps[gaps.length - 1]!.to) }}</span></p>
                </div>
              </BoxSection>
            </aside>
          </div>
        </div>
      </template>
      <LoadError v-else-if="loadError" title="顾客档案加载失败" :hint="loadError" @retry="load()" />
      <CustomerSkeleton v-else :named="!!incoming" />
    </div>
    <USlideover v-model:open="logsOpen" title="修改记录">
      <template #body>
        <div data-testid="customer-logs" class="text-sm">
          <EmptyState v-if="!logs.items.value.length" title="暂无修改记录" />
          <div v-for="{ entry, changes } in logEntries" :key="entry.id" data-testid="customer-log-entry" class="space-y-1 border-t border-line py-2 first:border-t-0">
            <p class="flex flex-wrap items-center gap-x-2 text-meta text-muted">
              <span class="font-medium text-default">{{ actions[entry.action] || entry.action }}</span>
              <span>{{ entry.actor?.name ?? '系统' }}</span>
              <span class="ms-auto tabular-nums">{{ storeDateTime(entry.at) }}</span>
            </p>
            <p v-for="change in changes" :key="change.label" data-testid="log-change">
              <span class="me-2 text-meta text-muted">{{ change.label }}</span>
              <template v-if="change.before !== null">
                <span class="sr-only">原为</span>
                <span data-testid="log-before" class="text-muted line-through">{{ change.before }}</span>
                <span class="mx-1 text-dimmed" aria-hidden="true">→</span>
                <span class="sr-only">改为</span>
              </template>
              <span data-testid="log-after">{{ change.after }}</span>
            </p>
            <!-- empty-state-exempt: 一条修改记录里的说明，不是列表空了 -->
            <p v-if="!changes.length" class="text-muted">资料无变化</p>
          </div>
          <UButton v-if="logs.hasMore.value" :loading="logs.loading.value" size="xs" color="neutral" variant="ghost" class="mt-2" @click="logs.loadMore">加载更多</UButton>
        </div>
      </template>
    </USlideover>
    <FormModal v-model:open="editing" title="修改顾客资料" submit-label="保存" :loading="saving" @submit="saveProfile">
      <UFormField label="姓名">
        <UInput v-model="profile.name" class="w-full" />
      </UFormField>
      <div class="grid grid-cols-2 gap-4">
        <UFormField label="性别">
          <USelect v-model="profile.gender" :items="genderItems" class="w-full" />
        </UFormField>
        <UFormField label="顾客来源">
          <USelect v-model="profile.source" :items="sourceItems" class="w-full" />
        </UFormField>
      </div>
      <AliasField v-model="profile.aliases" />
      <UFormField label="备注">
        <UTextarea v-model="profile.note" class="w-full" />
      </UFormField>
    </FormModal>
    <FormModal v-model:open="phoneOpen" :title="customer?.phone ? '修改手机号' : '添加手机号'" body-class="" submit-label="保存" :loading="saving" @submit="savePhone">
      <UFormField label="手机号">
        <UInput v-model="phone" type="tel" class="w-full" />
      </UFormField>
    </FormModal>
    <FormModal
      v-model:open="labelOpen"
      title="添加安全标签"
      submit-label="保存"
      :loading="saving"
      :blocked="!label.observed_on ? '选择观察日期后再保存' : label.observed_on > today ? '观察日期不能晚于今天' : ''"
      @submit="addLabel"
    >
      <div class="grid grid-cols-2 gap-4">
        <UFormField label="类型">
          <USelect v-model="label.kind" :items="Object.entries(safetyLabelNames).map(([value, label]) => ({ value, label }))" class="w-full" />
        </UFormField>
        <UFormField label="来源">
          <USelect v-model="label.source" :items="Object.entries(labelSources).map(([value, label]) => ({ value, label }))" class="w-full" />
        </UFormField>
      </div>
      <UFormField label="观察日期">
        <DateInput v-model="label.observed_on" :max="today" />
      </UFormField>
      <UFormField label="备注">
        <UTextarea v-model="label.note" class="w-full" />
      </UFormField>
    </FormModal>
    <FormModal
      :open="!!revokeTarget"
      :title="`撤销「${safetyLabelNames[revokeTarget?.kind ?? ''] ?? ''}」标签？`"
      description="历史记录保留。"
      submit-label="撤销"
      submit-color="error"
      :loading="saving"
      @update:open="setRevokeOpen"
      @submit="revoke"
    />
    <!-- 先挑人、再确认，两步在同一个弹窗里换内容（Apple HIG：一次只开一个弹窗）。 -->
    <FormModal
      v-model:open="mergeOpen"
      :title="mergeConfirm ? '合并两位顾客？' : '合并重复顾客'"
      :description="mergeConfirm ? '合并后不可撤销，被合并顾客的全部记录归入保留的顾客。' : undefined"
      :ui="{ content: 'sm:max-w-2xl' }"
      body-class=""
      :cancel-label="mergeConfirm ? '返回' : '取消'"
      :submit-label="mergeConfirm ? '合并' : '继续合并'"
      submit-color="error"
      :loading="mergeConfirm && saving"
      :blocked="!mergeConfirm && !other ? '请选择要合并的顾客' : ''"
      @submit="mergeConfirm ? merge() : (mergeConfirm = true)"
    >
      <div v-if="mergeConfirm && customer && other" class="row-list text-sm">
        <p class="flex items-baseline justify-between gap-4 py-2"><span class="text-muted">保留</span><span class="font-medium">{{ customerName(keepID === id ? customer : other) }}</span></p>
        <p class="flex items-baseline justify-between gap-4 py-2"><span class="text-muted">被合并</span><span>{{ customerName(keepID === id ? other : customer) }}</span></p>
      </div>
      <div v-else class="space-y-5">
        <UInput v-model="mergeQuery" icon="i-lucide-search" placeholder="手机号、后四位或姓名" aria-label="搜索其他顾客" :loading="searching" class="w-full" @keydown.enter="!isImeKey($event) && searchCandidates()" />
        <div v-if="candidates.length" class="-mx-2 max-h-48 overflow-y-auto" role="group" aria-label="其他顾客">
          <button
            v-for="c in candidates"
            :key="c.id"
            type="button"
            :data-customer-id="c.id"
            :aria-pressed="other?.id === c.id"
            class="flex w-full items-center gap-3 rounded-md px-2 py-2 text-start text-sm hover:bg-hover focus-visible:outline-2 focus-visible:outline-primary"
            :class="other?.id === c.id ? 'bg-picked' : ''"
            @click="selectCandidate(c)"
          >
            <span class="min-w-0 flex-1 truncate">{{ customerName(c) }}</span>
            <span class="shrink-0 text-muted tabular-nums">{{ c.phone || '未留手机号' }}</span>
            <span class="shrink-0 text-muted tabular-nums">{{ storeDateTime(c.created_at) }}</span>
          </button>
        </div>
        <p v-else-if="!searching" class="text-sm text-muted">未找到其他顾客</p>
        <div v-if="mergeOffset > 0 || mergeHasNext" class="flex items-center gap-2 text-sm text-muted">
          <UButton color="neutral" variant="ghost" size="sm" icon="i-lucide-chevron-left" aria-label="上一页" :disabled="mergeOffset === 0 || searching" @click="changeMergePage(-1)" />
          <span class="tabular-nums">第 {{ mergeOffset / 50 + 1 }} 页</span>
          <UButton color="neutral" variant="ghost" size="sm" icon="i-lucide-chevron-right" aria-label="下一页" :disabled="!mergeHasNext || searching" @click="changeMergePage(1)" />
        </div>
        <div v-if="customer && other" class="grid grid-cols-1 gap-6 sm:grid-cols-2">
          <div v-for="c in [customer, other]" :key="c.id" class="min-w-0">
            <dl class="space-y-2 text-sm">
              <dt class="text-figure font-semibold">{{ customerName(c) }}</dt>
              <dd>手机号：{{ c.phone || '未填写' }}</dd>
              <dd>性别：{{ genderName(c.gender) }}</dd>
              <dd>来源：{{ c.source?.name || '未填写' }}</dd>
              <dd>负责人：{{ c.responsible?.name || '不设' }}</dd>
              <dd class="whitespace-pre-wrap">备注：{{ c.note || '无' }}</dd>
              <dd>建档时间：{{ storeDateTime(c.created_at) }}</dd>
              <dd>
                <span v-for="l in c.active_safety_labels" :key="l.id" class="mr-2 text-ink-red">{{ safetyLabelNames[l.kind] }}</span>
              </dd>
            </dl>
            <UButton class="mt-3" color="neutral" variant="ghost" :icon="keepID === c.id ? 'i-lucide-check' : undefined" :class="keepID === c.id && 'bg-picked'" :aria-pressed="keepID === c.id" @click="keepID = c.id">保留该顾客</UButton>
          </div>
        </div>
      </div>
      <template v-if="mergeConfirm" #footer>
        <ModalActions cancel-label="返回" @cancel="mergeConfirm = false">
          <UButton :loading="saving" color="error" @click="merge">合并</UButton>
        </ModalActions>
      </template>
    </FormModal>
  </div>
</template>
