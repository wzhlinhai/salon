<script setup lang="ts">
import type { components } from '~/utils/api'
import { isImeKey } from '~/utils/ime'

// 顾客档案（DESIGN.md 顾客档案）：整页，左边是做过的头发（上次那一次是主角，可以照着开单），右边是卡、欠款、红包、记住的事。
// 页头自己画（名字、一句话），外壳只在顶栏写「顾客 / 名字」。
definePageMeta({ permission: 'customer.view', title: '顾客', bare: true })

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
const onPhone = usePhone()
const { can } = useMe()
const NONE = 'none'

// 详情资料
const customer = ref<Customer | null>(null)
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
const customerName = (c: Customer) => c.name || (c.unidentified ? '未识别顾客' : '未填写姓名')
const sourceItems = computed(() => [
  { label: '不设来源', value: NONE },
  ...sources.value
    .filter(s => s.active || s.id === customer.value?.source?.id)
    .map(s => ({ label: s.name + (s.active ? '' : '（已停用）'), value: s.id }))
])
const detailGuard = useRequestGuard()

// withHistory=false：只改了顾客资料（记住的事、负责人），做过的头发不用重取，免得「上次」闪一下、前面点开的那次退回最近一次。
// 做过的头发等读到顾客再取：已合并的顾客，记录都转到了保留的那位，后端按不存在回 404。
// 清了记录就欠一次重取：被后一次 load(false) 顶掉或断网，由当前这次在 finally 里还上，不会一直停在加载骨架。
let historyOwed = false

async function load(withHistory = true) {
  const id = props.id
  const request = detailGuard.next()
  loadError.value = ''
  // 修改记录收在侧滑里，开着才读；关着先清掉，下次打开重读，看到的总是最新的。
  if (can('audit_log.view') && logsOpen.value) logs.reload()
  else logs.clear()
  loadOverview()
  if (withHistory) {
    historyAction.invalidate()
    historyItems.value = []
    historyHasMore.value = false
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
    } else {
      loadError.value = errorText(res.error)
      toast.add({ title: loadError.value, color: 'error' })
    }
  } finally {
    if (historyOwed && id === props.id && request()) {
      historyOwed = false
      if (found && !found.merged_into) void fetchHistory(0)
      else historyPending.value = false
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
const memoryFields: { key: MemoryField, label: string, empty: string }[] = [
  { key: 'hair_texture', label: '发质', empty: '未记录' },
  { key: 'preferences', label: '偏好', empty: '未记录' },
  { key: 'dislikes', label: '禁忌', empty: '未记录' },
  { key: 'note', label: '备注', empty: '没有备注' }
]
const memoryEditing = ref<MemoryField | null>(null)
const memoryDraft = ref('')

function editMemory(key: MemoryField) {
  memoryDraft.value = customer.value?.[key] ?? ''
  memoryEditing.value = key
}

async function saveMemory() {
  const key = memoryEditing.value
  if (!key) return
  if (await act(id => api.POST('/api/ops/update_customer_profile', {
    body: profileBody(id, { [key]: memoryDraft.value.trim() })
  }), '已记下', () => load(false))) {
    memoryEditing.value = null
  }
}

// 负责人：一句话里点名字就换，只有能分配负责人的人能点。
const responsibleItems = computed(() => [[
  { label: '不设负责人', onSelect: () => assignResponsible(null) },
  ...staffOptions.value.filter(s => s.active).map(s => ({ label: s.name, onSelect: () => assignResponsible(s.id) }))
]])

async function assignResponsible(staffID: string | null) {
  await act(id => api.POST('/api/ops/assign_customer_responsible', {
    body: { customer_ids: [id], staff_id: staffID ?? undefined }
  }), '负责人已改', () => load(false))
}

// 与列表共用顾客概况：已结订单、消费间隔、下次预约。
const overview = ref<Overview | null>(null)
const overviewGuard = useRequestGuard()

async function loadOverview() {
  const current = overviewGuard.next()
  overview.value = null
  const { data } = await api.POST('/api/ops/list_customer_overview', { body: { customer_id: props.id, limit: 1 } })
  if (current() && data) overview.value = data.items.find(row => row.customer.id === props.id) ?? null
}

// 做过的头发：按单分组，一次来店一个色块，新的在前；点一块，下面写那次做了什么。
const HISTORY_PAGE = 20
const historyAction = useGuardedAction()
const historyItems = ref<HistoryItem[]>([])
const historyHasMore = ref(false)
const historyPending = ref(false)
const historyLoading = computed(() => historyPending.value || historyAction.busy.value)

async function fetchHistory(offset: number) {
  if (!offset) {
    historyItems.value = []
    historyHasMore.value = false
  }
  historyPending.value = false
  await historyAction.post(
    () => api.POST('/api/ops/list_service_history', { body: { customer_id: props.id, limit: HISTORY_PAGE, offset } }),
    (data) => {
      historyItems.value = offset ? [...historyItems.value, ...data.items] : data.items
      historyHasMore.value = historyItems.value.length < data.total
    }
  )
}

interface Visit { orderID: string, date: string, items: HistoryItem[], staff: string }
const visits = computed(() => {
  const list: Visit[] = []
  for (const item of historyItems.value) {
    let visit = list.find(v => v.orderID === item.order_id)
    if (!visit) list.push(visit = { orderID: item.order_id, date: item.business_date, items: [], staff: '' })
    visit.items.push(item)
  }
  for (const visit of list) visit.staff = [...new Set(visit.items.flatMap(item => item.staff.map(s => s.name)))].join('、')
  return list
})
const openVisitID = ref('')
// 没点过、或点的那次不在名单里时，看最近一次。
const openVisit = computed(() => visits.value.find(visit => visit.orderID === openVisitID.value) ?? visits.value[0] ?? null)

function pickVisit(visit: Visit) {
  if (visit === openVisit.value) return
  openVisitID.value = visit.orderID
  recordEditing.value = null
}

// 就地记配方：同一时间只开一处。从收银「记配方」「改配方」来时网址带 ?record=项目行，读到这一行就直接打开并滚过去。
const recordEditing = ref<string | null>(null)
const FORMULA_SERVICES = /[染烫漂拉焗色护]/
const isFormulaService = (item: HistoryItem) => FORMULA_SERVICES.test(`${item.category?.name ?? ''} ${item.item.name}`)
const recordLabel = (item: HistoryItem) => {
  if (item.record) return `编辑${item.item.name}的记录`
  return isFormulaService(item) ? `记录${item.item.name}的配方` : `记录${item.item.name}的发型/记录`
}

// 保存期间做过的头发可能被重读过，按项目行找当前那一份再写上。
function recordSaved(item: HistoryItem, record: components['schemas']['ServiceRecord']) {
  const current = historyItems.value.find(row => row.order_item_id === item.order_item_id)
  if (current) current.record = record
  recordEditing.value = null
}

watch(() => [route.query.record, historyItems.value] as const, async ([target]) => {
  const found = historyItems.value.find(item => item.order_item_id === target)
  if (typeof target !== 'string' || !found) return
  openVisitID.value = found.order_id
  recordEditing.value = target
  router.replace({ query: { ...route.query, record: undefined } })
  await nextTick()
  document.querySelector(`[data-record-form="${target}"]`)?.scrollIntoView({ block: 'center' })
})
const feedbackNames: Record<string, string> = { satisfied: '满意', neutral: '一般', unsatisfied: '不满意' }
const againLink = computed(() => openVisit.value
  ? `/cashier?open=customer&customer=${props.id}&items=${[...new Set(openVisit.value.items.map(item => item.item.id))].join(',')}`
  : '')

// 已结订单按单计数，平均间隔按不同营业日算。
const rhythm = computed(() => {
  const o = overview.value
  if (!o) return ''
  const cycle = o.cycle_days ? (o.cycle_days >= 14 ? `平均间隔 ${Math.round(o.cycle_days / 7)} 周` : `平均间隔 ${o.cycle_days} 天`) : ''
  return [settledOrderCount(o), cycle].filter(Boolean).join('，')
})
const overdueText = computed(() => {
  const days = overview.value?.overdue_days ? overview.value.days_since_last_visit : null
  if (!days) return ''
  return days >= 14 ? `距上次结账 ${Math.floor(days / 7)} 周` : `距上次结账 ${days} 天`
})

// 页头 ··· 菜单：发红包、登记历史欠款、手机号、安全标签、合并。
const redPackets = ref<{ editIssue: () => void } | null>(null)
const debts = ref<{ editHistory: () => void } | null>(null)
const moreItems = computed(() => {
  const c = customer.value
  if (!c || c.merged_into) return []
  return [[
    ...(can('card.sell') ? [{ label: '发放红包', icon: 'i-lucide-gift', onSelect: () => redPackets.value?.editIssue() }] : []),
    ...(can('data.import_export') && today.value ? [{ label: '登记历史欠款', icon: 'i-lucide-notebook-pen', onSelect: () => debts.value?.editHistory() }] : [])
  ], [
    ...((!c.phone && can('customer.edit')) || (c.phone && can('customer.merge')) ? [{ label: c.phone ? '修改手机号' : '添加手机号', icon: 'i-lucide-phone', onSelect: openPhone }] : []),
    ...(can('customer.safety_label') && today.value ? [{ label: '添加安全标签', icon: 'i-lucide-shield-alert', onSelect: openLabel }] : []),
    ...(can('customer.merge') ? [{ label: '合并重复顾客', icon: 'i-lucide-merge', onSelect: openMerge }] : [])
  ]].filter(group => group.length)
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
const labelNames: Record<string, string> = {
  allergy: '过敏',
  scalp_sensitive: '头皮敏感',
  recent_chemical: '近期烫染'
}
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
    `${labelNames[l.kind]}（${labelSources[l.source]}，${l.observed_on}，${l.note || '无备注'}）`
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
  customer.value = null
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
  <div>
    <div class="pb-10" data-testid="customer-profile">
      <template v-if="customer">
        <header class="flex flex-wrap items-start gap-x-4 gap-y-2">
          <div class="min-w-0 flex-1">
            <div class="flex items-baseline gap-2 max-sm:flex-wrap">
              <h1 class="font-display text-amount font-thin tracking-tighter max-sm:max-w-[calc(100%-3.25rem)] max-sm:text-title max-sm:wrap-anywhere sm:truncate">{{ customerName(customer) }}</h1>
              <span v-if="customer.aliases.length" class="truncate text-sm text-muted max-sm:order-last max-sm:basis-full" data-testid="customer-aliases">也叫 {{ customer.aliases.join('、') }}</span>
              <UButton v-if="!customer.merged_into && can('customer.edit')" size="sm" color="neutral" variant="ghost" icon="i-lucide-pencil" aria-label="修改资料" @click="edit" />
            </div>
            <p class="mt-1 flex flex-wrap items-center gap-x-2 gap-y-1 text-sm text-muted" data-testid="customer-summary">
              <span class="tabular-nums">{{ customer.phone || '未留手机号' }}</span>
              <span aria-hidden="true">·</span>
              <UDropdownMenu v-if="can('customer.assign') && !customer.merged_into" :items="responsibleItems">
                <button type="button" class="-mx-1 inline-flex items-center gap-0.5 rounded-md px-1 hover:bg-hover hover:text-default focus-visible:underline" data-testid="customer-responsible">
                  <span>{{ customer.responsible ? `负责人 ${customer.responsible.name}` : '不设负责人' }}</span>
                  <UIcon name="i-lucide-chevron-down" class="size-3.5 text-dimmed" aria-hidden="true" />
                </button>
              </UDropdownMenu>
              <span v-else>{{ customer.responsible ? `负责人 ${customer.responsible.name}` : '不设负责人' }}</span>
              <template v-if="rhythm">
                <span aria-hidden="true">·</span>
                <span>{{ rhythm }}</span>
              </template>
              <span v-if="overdueText" class="tag bg-tag-yellow">{{ overdueText }}</span>
              <span v-for="l in customer.active_safety_labels" :key="l.id" class="tag bg-tag-red">{{ labelNames[l.kind] }}</span>
              <template v-if="overview?.next_appointment">
                <span aria-hidden="true">·</span>
                <span class="tabular-nums">下次 {{ nextText(overview.next_appointment.starts_at) }} {{ overview.next_appointment.staff.name }}</span>
              </template>
            </p>
          </div>
          <div v-if="!customer.merged_into" class="flex items-center gap-2">
            <PrimaryAction>
              <UButton v-if="can('order.create')" :to="`/cashier?open=customer&customer=${customer.id}`" :color="openVisit && !onPhone ? 'neutral' : 'primary'" :variant="openVisit && !onPhone ? 'ghost' : 'solid'" icon="i-lucide-plus">开单</UButton>
            </PrimaryAction>
            <UDropdownMenu v-if="moreItems.length" :items="moreItems" :content="{ align: 'end' }">
              <UButton color="neutral" variant="ghost" icon="i-lucide-ellipsis" aria-label="顾客操作" />
            </UDropdownMenu>
          </div>
        </header>

        <UAlert v-if="customer.merged_into" class="mt-6" title="已合并到另一位顾客" color="warning" variant="subtle">
          <template #description>
            <UButton size="sm" color="neutral" variant="ghost" class="mt-1" :to="`/customers/${customer.merged_into}`" icon="i-lucide-arrow-right">查看保留的顾客</UButton>
          </template>
        </UAlert>

        <div class="mt-8 grid gap-10 lg:grid-cols-[minmax(0,1fr)_20rem]">
          <div class="min-w-0 space-y-8">
            <template v-if="!customer.merged_into">
              <section data-testid="customer-last">
                <h2 class="sec mt-0!">做过的项目</h2>
                <ListSkeleton v-if="historyLoading && !visits.length" :rows="2" />
                <EmptyState v-else-if="!openVisit" title="还没有服务记录" />
                <template v-else>
                  <!-- 一次来店一块，新的在左边；多了往右滑。只来过一次就不用挑，直接写在下面。 -->
                  <div v-if="visits.length > 1" class="-mx-3 mb-6 flex gap-1 overflow-x-auto p-1" role="group" aria-label="来店日期">
                    <button
                      v-for="visit in visits"
                      :key="visit.orderID"
                      type="button"
                      data-testid="customer-visit"
                      class="flex w-24 shrink-0 flex-col items-start gap-1 rounded-card p-2 text-start transition-colors focus-visible:outline-2 focus-visible:outline-primary"
                      :class="visit === openVisit ? 'bg-picked' : 'hover:bg-hover'"
                      :aria-pressed="visit === openVisit"
                      :title="visit.items.map(item => item.item.name).join(' · ')"
                      @click="pickVisit(visit)"
                    >
                      <ItemMark :ids="visit.items.map(item => item.item.id)" :scale="3" />
                      <span class="text-meta tabular-nums" :class="visit === openVisit ? 'font-semibold text-picked-text' : 'text-default'">{{ shortDate(visit.date) }}</span>
                      <span class="w-full truncate text-xs text-muted">{{ visit.items.map(item => item.item.name).join(' · ') }}</span>
                    </button>
                    <UButton v-if="historyHasMore" :loading="historyLoading" size="sm" color="neutral" variant="ghost" icon="i-lucide-chevron-right" class="shrink-0 self-center" @click="fetchHistory(historyItems.length)">加载更多</UButton>
                  </div>
                  <div class="space-y-4" data-testid="customer-open-visit">
                    <div class="flex flex-wrap items-start gap-x-4 gap-y-2">
                      <div class="min-w-0 flex-1 basis-60 space-y-1">
                        <p class="text-meta text-muted tabular-nums">{{ shortDate(openVisit.date) }} · {{ weekdayOf(openVisit.date) }}<template v-if="openVisit.staff"> · {{ openVisit.staff }}</template></p>
                        <p class="figure flex items-center gap-2"><ItemMark v-if="visits.length === 1" :ids="openVisit.items.map(item => item.item.id)" :scale="1.5" />{{ openVisit.items.map(item => item.item.name).join(' · ') }}</p>
                      </div>
                      <UButton v-if="can('order.create')" :to="againLink" :color="onPhone ? 'neutral' : 'primary'" :variant="onPhone ? 'ghost' : 'solid'" icon="i-lucide-plus" :class="onPhone && '-ms-3'">按此开单</UButton>
                    </div>
                    <div v-for="item in openVisit.items" :key="item.order_item_id" class="space-y-2" :data-record-item="item.order_item_id">
                      <CustomerServiceRecord v-if="recordEditing === item.order_item_id" :item="item" @saved="recordSaved(item, $event)" @cancel="recordEditing = null" />
                      <template v-else>
                        <div v-if="item.record?.formula" class="text-sm">
                          <p class="text-meta text-muted">{{ item.item.name }} · {{ isFormulaService(item) ? '配方' : '发型/记录' }}</p>
                          <p class="mt-1 text-base whitespace-pre-wrap tabular-nums">{{ item.record.formula }}</p>
                        </div>
                        <p v-if="item.record?.result" class="text-sm"><span class="me-2 text-meta text-muted">效果</span>{{ item.record.result }}</p>
                        <p v-if="item.record?.feedback" class="text-sm"><span class="me-2 text-meta text-muted">顾客评价</span>{{ feedbackNames[item.record.feedback] }}</p>
                        <UButton size="sm" color="neutral" variant="ghost" icon="i-lucide-pencil" class="-ms-2" @click="recordEditing = item.order_item_id">{{ recordLabel(item) }}</UButton>
                      </template>
                    </div>
                  </div>
                </template>
              </section>
            </template>
          </div>

          <aside class="space-y-8" data-testid="customer-rail">
            <!-- 已合并的顾客，卡、欠款、红包都随合并转到保留的那位，后端对这里按不存在处理：不挂载，免得读一次弹一次错。 -->
            <template v-if="!customer.merged_into">
              <CustomerCards :id="customer.id" @changed="loadOverview" />
              <CustomerDebts :id="customer.id" ref="debts" :today="today" />
              <CustomerRedPackets :id="customer.id" ref="redPackets" />
            </template>
            <section data-testid="customer-memory">
              <h2 class="mb-2 flex h-7 items-center text-base font-semibold text-default">顾客偏好</h2>
              <div class="divide-y divide-default text-sm">
                <div v-for="field in memoryFields" :key="field.key" :data-memory="field.key" class="py-1">
                  <template v-if="memoryEditing === field.key">
                    <div class="py-1">
                      <UTextarea v-model="memoryDraft" :aria-label="field.label" autoresize :rows="2" autofocus class="w-full" @keydown.esc.stop="memoryEditing = null" />
                      <div class="mt-2 flex justify-end gap-2">
                        <UButton size="sm" color="neutral" variant="ghost" @click="memoryEditing = null">取消</UButton>
                        <UButton size="sm" :loading="saving" @click="saveMemory">保存</UButton>
                      </div>
                    </div>
                  </template>
                  <button
                    v-else
                    type="button"
                    class="group/mem -mx-2 flex w-[calc(100%+1rem)] items-center gap-3 rounded-md px-2 py-2 text-start transition-colors enabled:cursor-pointer enabled:hover:bg-hover disabled:cursor-default"
                    :disabled="!can('customer.edit') || !!customer.merged_into"
                    :aria-label="`编辑${field.label}：${customer[field.key] || field.empty}`"
                    @click="editMemory(field.key)"
                  >
                    <span class="w-8 shrink-0 text-meta text-muted">{{ field.label }}</span>
                    <span class="min-w-0 flex-1 whitespace-pre-wrap break-words" :class="customer[field.key] ? 'said' : 'text-dimmed group-hover/mem:text-muted'">{{ customer[field.key] || (can('customer.edit') && !customer.merged_into ? '点击记录' : field.empty) }}</span>
                    <UIcon
                      v-if="can('customer.edit') && !customer.merged_into"
                      name="i-lucide-pencil"
                      class="size-3.5 shrink-0 text-dimmed opacity-0 transition-opacity group-hover/mem:opacity-100 group-focus-visible/mem:opacity-100 any-pointer-coarse:opacity-100"
                      aria-hidden="true"
                    />
                  </button>
                </div>
              </div>
            </section>
            <section v-if="customer.active_safety_labels.length" data-testid="customer-labels">
              <h2 class="mb-2 flex h-7 items-center text-base font-semibold text-default">安全标签</h2>
              <div v-for="l in customer.active_safety_labels" :key="l.id" class="group/row flex items-start gap-3 border-t border-default py-2 text-sm first-of-type:border-t-0">
                <span class="tag bg-tag-red shrink-0">{{ labelNames[l.kind] }}</span>
                <div class="min-w-0 flex-1 space-y-0.5">
                  <p class="text-meta text-muted">{{ labelSources[l.source] }} · {{ l.observed_on }}</p>
                  <p class="whitespace-pre-wrap" :class="l.note && 'said'">{{ l.note || '无备注' }}</p>
                </div>
                <UButton v-if="!customer.merged_into && can('customer.safety_label')" size="xs" color="error" variant="ghost" icon="i-lucide-undo-2" class="opacity-0 group-hover/row:opacity-100 focus-visible:opacity-100 any-pointer-coarse:opacity-100" :aria-label="`撤销${labelNames[l.kind]}`" @click="revokeTarget = l">撤销</UButton>
              </div>
            </section>
            <footer class="space-y-1 border-t border-default pt-3 text-meta text-muted">
              <p>{{ customer.source?.name ? `来源 ${customer.source.name}` : '来源未填' }} · {{ customer.gender ? genderName(customer.gender) : '性别未填' }} · <span class="tabular-nums">{{ createdOn }} 建档</span></p>
              <UButton v-if="can('audit_log.view')" size="sm" color="neutral" variant="ghost" class="-mx-2" trailing-icon="i-lucide-chevron-right" @click="logsOpen = true">修改记录</UButton>
            </footer>
          </aside>
        </div>
      </template>
      <LoadError v-else-if="loadError" title="顾客档案加载失败" :hint="loadError" @retry="load()" />
      <ListSkeleton v-else :rows="6" />
    </div>
    <USlideover v-model:open="logsOpen" title="修改记录">
      <template #body>
        <div data-testid="customer-logs" class="text-sm">
          <EmptyState v-if="!logs.items.value.length" title="还没有修改记录" />
          <div v-for="{ entry, changes } in logEntries" :key="entry.id" data-testid="customer-log-entry" class="space-y-1 border-t border-default py-2 first:border-t-0">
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
            <p v-if="!changes.length" class="text-muted">资料没有变化</p>
          </div>
          <UButton v-if="logs.hasMore.value" :loading="logs.loading.value" size="xs" color="neutral" variant="ghost" icon="i-lucide-chevron-down" class="mt-2" @click="logs.loadMore">加载更多</UButton>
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
          <USelect v-model="label.kind" :items="Object.entries(labelNames).map(([value, label]) => ({ value, label }))" class="w-full" />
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
      :title="`撤销「${labelNames[revokeTarget?.kind ?? ''] ?? ''}」标签？`"
      description="以前的记录照样留着。"
      submit-label="撤销"
      submit-color="error"
      :loading="saving"
      @update:open="setRevokeOpen"
      @submit="revoke"
    />
    <!-- 先挑人、再确认，两步在同一个弹窗里换内容（Apple HIG：一次只开一个弹窗）。 -->
    <FormModal
      v-model:open="mergeOpen"
      :title="mergeConfirm ? '合并这两位顾客？' : '合并重复顾客'"
      :description="mergeConfirm ? '合并后不能撤销，被合并顾客的安全标签等记录都归到保留的顾客名下。' : undefined"
      :ui="{ content: 'sm:max-w-2xl' }"
      body-class=""
      :cancel-label="mergeConfirm ? '返回' : '取消'"
      :submit-label="mergeConfirm ? '合并' : '继续合并'"
      submit-color="error"
      :loading="mergeConfirm && saving"
      :blocked="!mergeConfirm && !other ? '先选要合并的另一位顾客' : ''"
      @submit="mergeConfirm ? merge() : (mergeConfirm = true)"
    >
      <div v-if="mergeConfirm && customer && other" class="divide-y divide-default border-y border-default text-sm">
        <p class="flex items-baseline justify-between gap-4 py-2"><span class="text-muted">保留</span><span class="font-medium">{{ customerName(keepID === id ? customer : other) }}</span></p>
        <p class="flex items-baseline justify-between gap-4 py-2"><span class="text-muted">被合并</span><span>{{ customerName(keepID === id ? other : customer) }}</span></p>
      </div>
      <div v-else class="space-y-5">
        <UInput v-model="mergeQuery" icon="i-lucide-search" placeholder="手机号、后四位或姓名" aria-label="搜索另一位顾客" :loading="searching" class="w-full" @keydown.enter="!isImeKey($event) && searchCandidates()" />
        <div v-if="candidates.length" class="-mx-2 max-h-48 overflow-y-auto" role="group" aria-label="另一位顾客">
          <button
            v-for="c in candidates"
            :key="c.id"
            type="button"
            :data-customer-id="c.id"
            :aria-pressed="other?.id === c.id"
            class="flex w-full items-center gap-3 rounded-md px-2 py-2 text-start text-sm hover:bg-hover focus-visible:outline-2 focus-visible:outline-primary"
            :class="other?.id === c.id ? 'bg-selected' : ''"
            @click="selectCandidate(c)"
          >
            <span class="min-w-0 flex-1 truncate">{{ customerName(c) }}</span>
            <span class="shrink-0 text-muted tabular-nums">{{ c.phone || '未留手机号' }}</span>
            <span class="shrink-0 text-muted tabular-nums">{{ storeDateTime(c.created_at) }}</span>
          </button>
        </div>
        <p v-else-if="!searching" class="text-sm text-muted">没找到别的顾客</p>
        <div v-if="mergeOffset > 0 || mergeHasNext" class="flex items-center gap-2 text-sm text-muted">
          <UButton color="neutral" variant="ghost" size="sm" icon="i-lucide-chevron-left" aria-label="上一页" :disabled="mergeOffset === 0 || searching" @click="changeMergePage(-1)" />
          <span class="tabular-nums">第 {{ mergeOffset / 50 + 1 }} 页</span>
          <UButton color="neutral" variant="ghost" size="sm" icon="i-lucide-chevron-right" aria-label="下一页" :disabled="!mergeHasNext || searching" @click="changeMergePage(1)" />
        </div>
        <div v-if="customer && other" class="grid grid-cols-1 gap-3 sm:grid-cols-2">
          <div v-for="c in [customer, other]" :key="c.id" class="rounded-card bg-elevated p-4">
            <dl class="space-y-2 text-sm">
              <dt class="font-medium">{{ customerName(c) }}</dt>
              <dd>手机号：{{ c.phone || '未填写' }}</dd>
              <dd>性别：{{ genderName(c.gender) }}</dd>
              <dd>来源：{{ c.source?.name || '未填写' }}</dd>
              <dd>负责人：{{ c.responsible?.name || '不设' }}</dd>
              <dd class="whitespace-pre-wrap">备注：{{ c.note || '无' }}</dd>
              <dd>建档时间：{{ storeDateTime(c.created_at) }}</dd>
              <dd>
                <span v-for="l in c.active_safety_labels" :key="l.id" class="tag mr-1 bg-tag-red">{{ labelNames[l.kind] }}</span>
              </dd>
            </dl>
            <UButton class="mt-3" color="neutral" variant="ghost" :icon="keepID === c.id ? 'i-lucide-check' : undefined" :class="keepID === c.id && 'bg-selected'" :aria-pressed="keepID === c.id" @click="keepID = c.id">保留这位顾客</UButton>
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
