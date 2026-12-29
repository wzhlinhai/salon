<script setup lang="ts">
import type { components } from '~/utils/api'
import { SCAN_INTENT_LABEL, scanIntent, scanQuery } from '~/utils/scanInput'
import { orderServing, servingText } from '~/utils/staffFloor'

// 收银页「今天」这一天的柜台：找顾客和验券、进行中的单、今天已结的单；选中一张单，右边换成这张单收款。
// 当前单、团购券面板、未关联券、开单弹窗各是一个组件，这里只管它们之间的联动（开了单就选中、关联了券就刷新挂单等）。
// 看别的日子时整块藏起来不卸载：填了一半的分开付还在。右边平时放什么由页面给（side 插槽）。
const props = defineProps<{ today: string, backfillMaxDays: number, active: boolean, refreshKey: number, windowDays: number }>()
const emit = defineEmits<{ moved: [], aftersale: [order: Order] }>()

type Order = components['schemas']['Order']
type Customer = components['schemas']['Customer']
type Item = components['schemas']['Item']
type StaffOption = components['schemas']['StaffOption']
type Deal = components['schemas']['Deal']
type Redemption = components['schemas']['Redemption']
type Platform = components['schemas']['CreateDealInput']['platform']

const api = useApi()
const route = useRoute()
const router = useRouter()
const toast = useToast()
const { can } = useMe()
const canCollect = computed(() => can('payment.collect'))
const canGroupbuy = computed(() => can('groupbuy.redeem'))
const canCustomer = computed(() => can('customer.view'))
const panel = useTemplateRef('panel')
const coupon = useTemplateRef('coupon')
const unlinkedList = useTemplateRef('unlinkedList')
const openOrderModal = useTemplateRef('openOrderModal')

// —— 设置、项目、员工 ——
// 营业日等项目、员工一起读到了才填（填了才认网址里的开单请求），设置值随读随用。
const businessDate = ref('')
const items = ref<Item[]>([])
const staffOptions = ref<StaffOption[]>([])
const initGuard = useRequestGuard()
const { load: loadItemTimes } = useItemTimes()
const staffItems = computed(() => staffOptions.value.map(s => ({ label: s.name, value: s.id })))
const activeStaffIds = computed(() => staffOptions.value.filter(s => s.active).map(s => s.id))
const activeItems = computed(() => items.value.filter(i => i.active))

// 读失败原地给「重试」：不然页面空着，在做列表写「没有进行中的订单」，前台以为没人在做。
const initError = ref('')
const staffRoster = useStaffRoster()
const ordersError = ref('')

// 仅桌面端（精细指针）自动聚焦扫码框，避免平板/手机一进来或完成操作后弹出软键盘盖住「开单」等主按钮。
function focusScanIfFinePointer() {
  if (typeof window !== 'undefined' && window.matchMedia('(pointer: fine)').matches) focusScan()
}

async function init() {
  const current = initGuard.next()
  initError.value = ''
  const [i, st] = await Promise.all([
    api.POST('/api/ops/list_items', { body: {} }),
    staffRoster.load({ force: true })
  ])
  if (!current()) return
  if (!i.data || !st.data) {
    kept.drop()
    initError.value = errorText(i.error ?? st.error)
    return
  }
  businessDate.value = props.today
  items.value = i.data.items
  staffOptions.value = st.data.staff
  // 在做的单和没关联的团购券互不依赖，一起读（团购券列表是子组件，等它渲染出来再读）。
  await nextTick()
  await Promise.all([loadOrders(), loadUnlinked(), loadItemTimes()])
  if (!await openFromQuery()) focusScanIfFinePointer()
}

// 网址带 ?open= 时直接开单：walkin 是散客，从首页点空着的员工来时带着 staff，选了项目就派给这位；customer 是从顾客档案或全局搜索来，为这位顾客开单，「照这个开单」还带着上次的项目；
// appointment 是从预约详情「到店开单」来，顾客、项目、发型师照预约带过来，开好单挂回这条预约。
// 已经在收银页时从全局搜索再来一次，页面不重新挂载，所以也盯着网址。开了单返回 true。
function warnOrderOpen() {
  toast.add({ title: '当前订单尚未完成', description: '请先完成或取消当前开单', color: 'warning' })
}

async function fetchQueryCustomer(customerID: string, current: () => boolean) {
  const { data, error } = await api.POST('/api/ops/get_customer', { body: { id: customerID } })
  if (!current()) return null
  if (!data) toast.add({ title: errorText(error), color: 'error' })
  return data ?? null
}

async function openFromQuery() {
  const current = initGuard.hold()
  if (route.query.open === 'walkin') {
    const staffID = typeof route.query.staff === 'string' ? route.query.staff : ''
    await router.replace({ query: { ...route.query, open: undefined, staff: undefined } })
    if (openOrderModal.value?.open) return (warnOrderOpen(), true)
    openOrderModal.value?.begin(null, null, null, [], null, staffID)
    return true
  }
  if (route.query.open === 'customer' && typeof route.query.customer === 'string') {
    const customerID = route.query.customer
    const itemIDs = typeof route.query.items === 'string' ? route.query.items.split(',').filter(Boolean) : []
    await router.replace({ query: { ...route.query, open: undefined, customer: undefined, items: undefined } })
    if (openOrderModal.value?.open) return (warnOrderOpen(), true)
    const customer = await fetchQueryCustomer(customerID, current)
    if (customer) openOrderModal.value?.begin(customer, null, null, itemIDs)
    return true
  }
  if (route.query.open === 'appointment' && typeof route.query.appointment === 'string') {
    const appointmentID = route.query.appointment
    await router.replace({ query: { ...route.query, open: undefined, appointment: undefined } })
    if (openOrderModal.value?.open) return (warnOrderOpen(), true)
    const found = await api.POST('/api/ops/get_appointment', { body: { id: appointmentID } })
    if (!current()) return true
    const appointment = found.data
    if (!appointment) return (toast.add({ title: errorText(found.error), color: 'error' }), true)
    // 别人刚在预约页点了完成、取消或者已经开过单：不再开第二张。
    if (appointment.kind !== 'appointment' || appointment.status !== 'confirmed' || appointment.order_id || !appointment.customer) {
      toast.add({ title: '该预约已无法开单', description: '预约可能已完成、取消或开单', color: 'warning' })
      return true
    }
    const customer = await fetchQueryCustomer(appointment.customer.id, current)
    if (!customer) return true
    // 等这两次读取的时候前台可能自己点开了开单，不盖掉它。
    if (openOrderModal.value?.open) return (warnOrderOpen(), true)
    openOrderModal.value?.begin(customer, null, null, [], appointment)
    return true
  }
  // 预约页点到店占用带 ?order=：直接选中这张挂单；已经结了或撤了就说一声。
  if (typeof route.query.order === 'string') {
    const orderID = route.query.order
    await router.replace({ query: { ...route.query, order: undefined } })
    let target = openOrders.value.find(o => o.id === orderID)
    if (!target) {
      await loadOrders()
      target = openOrders.value.find(o => o.id === orderID)
    }
    if (target) await selectOrder(target)
    else toast.add({ title: '该订单已结账或撤单', color: 'warning' })
    return true
  }
  return false
}

watch(() => [route.query.open, route.query.order], ([open, order]) => {
  if ((open || order) && businessDate.value) void openFromQuery()
})

// —— 挂单列表 ——
const openOrders = ref<Order[]>([])
const ordersAction = useGuardedAction()
const { busy: ordersLoading } = ordersAction
const selectedOrderID = ref('')
const checkoutSaving = ref(false)
// AI 改了单、正赶上提交结账：结完要补读一次（见 reloadAfterAIChange）。
let reloadWanted = false
// 顾客名在名册里批量取（没有 customer.view 就不取，只写「顾客」）。
const roster = useCustomerRoster()
// 刚看过收银页：先列上次在做的单，营业日读到前点不动。
const listed = ref(false)
const kept = useKept('cashier-open', { listed, openOrders, staffOptions, names: roster.entries })
// 已识别顾客才能挂账，和结账规则一致；要靠名册得知，所以没有 customer.view 时不显示挂账。
const identifiedCustomers = computed(() => Object.fromEntries(Object.entries(roster.entries.value).map(([id, entry]) => [id, entry.identified])))

function customerName(id: string) {
  return roster.label(id, '顾客')
}

const staffFloor = useStaffFloor()

function orderStaffIDs(order: Order) {
  return [...new Set(order.items.filter(i => !i.removed_at).flatMap(i => i.positions.map(p => p.staff_id)).filter((id): id is string => !!id))]
}

// 关联券时只认人和开单时间，不把随排班变化的预计结束时间当作单号的替代。
function orderStaffNames(order: Order) {
  return orderStaffIDs(order).map(staffName).join('、')
}

// 在做列表第三行：谁做到几点（和首页时间线同一句、同样单起一行，设计审查视觉统一）；手机宽度第二行的项目截断了也看得到。
// 做到几点取在岗状态里的挂单；没有 queue.view 或还没读到时只写名字。做的人去重，没填的不写。
// 过了点还没做完的标红，写超出几分钟，和今天页一样；没过点的不写剩余，行里放不下。
const now = ref(Date.now())
let clock: ReturnType<typeof setInterval> | undefined
onMounted(() => {
  clock = setInterval(() => {
    now.value = Date.now()
  }, 60_000)
})
onBeforeUnmount(() => clearInterval(clock))
const isOver = (endsAt: string) => now.value - Date.parse(endsAt) >= 60_000
const overOrders = computed(() => new Set(openOrders.value.filter(order => [...orderServing(staffFloor.floor.value, order.id).values()].some(isOver)).map(order => order.id)))
const servingLines = computed(() => new Map(openOrders.value.map((order) => {
  const ends = orderServing(staffFloor.floor.value, order.id)
  // 超时的人排最前：窄屏截断时先看到的是超时。
  const late = (id: string) => isOver(ends.get(id) ?? '')
  return [order.id, orderStaffIDs(order).toSorted((a, b) => Number(late(b)) - Number(late(a))).map((id) => {
    const endsAt = ends.get(id)
    return endsAt ? servingText(staffName(id), endsAt, isOver(endsAt) ? now.value : undefined) : staffName(id)
  }).join('，')]
})))

function staffName(id: string | null | undefined) {
  return formatStaffName(staffOptions.value, id)
}

// 撞上的预约是谁也一起取，进行中那一行要写「会晚 15 分（15:00 黄梓涵）」。
async function resolveNames(orders: Order[]) {
  await roster.resolve(orders.flatMap(o => [o.customer_id, ...o.booking_conflicts.flatMap(c => (c.customer_id ? [c.customer_id] : []))]))
}

// 设计审查 P1-6：撞单只标在这一行上（和首页时间线同一句），不进待处理。
function clashText(order: Order) {
  return lateText(order.booking_conflicts.map(c => ({ startsAt: c.starts_at, until: c.occupied_until, who: c.customer_id ? customerName(c.customer_id) : '私约' })))
}

async function loadOrders() {
  await ordersAction.run(async (current) => {
    const { data, error } = await api.POST('/api/ops/list_open_orders', { body: { include_actions: true } })
    if (!current()) return
    if (!data) {
      kept.drop()
      ordersError.value = errorText(error)
      if (openOrders.value.length && !pickedCustomer.value) toast.add({ title: ordersError.value, color: 'error' })
      return
    }
    ordersError.value = ''
    openOrders.value = data.items
    // 做到几点跟着列表一起重读：开单、加项、结账之后挂单的时段都变了。
    void staffFloor.load()
    await resolveNames(data.items)
    if (!current()) return
    listed.value = true
    kept.save()
    // 正在提交结账时不清右栏：正在结的单可能已经不在列表里了，清掉会丢掉结账的结果；结完 onCheckedOut 会再读列表。
    if (!checkoutSaving.value && selectedOrderID.value && !data.items.some(o => o.id === selectedOrderID.value)) panel.value?.clear()
  })
}

// 选单或从查人返回时，详情可能已经改过价、换过人。只更新列表里还在的这张，不另发请求。
function syncOpenOrder(order: Order) {
  const index = openOrders.value.findIndex(o => o.id === order.id)
  if (index !== -1) openOrders.value[index] = order
}

// 窄屏小票排在挂单之后；宽屏长列表也可能把右侧小票滚到屏幕外。
const panelBox = useTemplateRef<HTMLElement>('panelBox')

async function selectOrder(order: Order, fromPicker = false) {
  if (checkoutSaving.value) return
  // 扫码查人时也能从预约、验券点到一张单；迟到的查人结果不能再盖上来。
  scanAction.invalidate()
  const current = scanAction.next()
  paused.value = false
  pickedCustomer.value = null
  customerMatches.value = []
  // 手机上退回列表又点开同一张：填了一半的收款还在，确认单子没变就接着收。
  const same = phone.value && selectedOrderID.value === order.id && await panel.value?.refreshIfChanged()
  if (!same) await panel.value?.select(order)
  if (!current() || picking.value || (selectedOrderID.value && selectedOrderID.value !== order.id)) return
  if (fromPicker) focusPickedOrder()
  else scrollToOrder()
}

function scrollToOrder() {
  if (phone.value) return void showOrder()
  const box = panelBox.value
  if (!box) return
  const behavior = window.matchMedia('(prefers-reduced-motion: reduce)').matches ? 'instant' : 'smooth'
  if (window.matchMedia('(min-width: 1024px)').matches) {
    // 宽屏只有标题出视区时才移动，不打断两栏同时可见时的操作。
    box.querySelector('h2')?.scrollIntoView({ block: 'nearest', inline: 'nearest', behavior })
  } else {
    box.scrollIntoView({ block: 'start', inline: 'nearest', behavior })
  }
}

function focusPickedOrder() {
  const heading = panelBox.value?.querySelector('h2')
  if (!heading || !selectedOrderID.value) return focusScanIfFinePointer()
  scrollToOrder()
  // 手机上要等列表换成单子，标题看得见了才接得住焦点。
  void nextTick(() => heading.focus({ preventScroll: true }))
}

async function loadUnlinked() {
  await unlinkedList.value?.load()
}

// —— 扫码框 ——
const scanValue = ref('')
const scanKind = ref('')
const scanAction = useGuardedAction()
const { key: scanBusyKey } = scanAction
const scanLoading = computed(() => scanBusyKey.value === 'search')
const checkingOriginal = computed(() => scanBusyKey.value === 'return')
const customerMatches = ref<Customer[]>([])
// 框里的字一改（清空、换一张券、换个号码），上一次的结果就不算数了：「识别为…」、找到的顾客、
// 还在查的号码、还没核销的验券结果都清掉，免得点到上一张券的「核销」或上一个号码的顾客。核销过的券面板留着。
watch(scanValue, (value) => {
  if (value) pickedCustomer.value = null
  scanKind.value = ''
  scanAction.invalidate()
  customerMatches.value = []
  customerMissed.value = ''
  newPhone.value = ''
  coupon.value?.dropUnredeemed()
})
const pickedCustomer = ref<Customer | null>(null)
const platform = ref<Platform>('meituan')
// 扫码框旁的下拉单看「美团」不知道在选什么，写成「美团券」。
const couponPlatformItems = platformItems.map(p => ({ ...p, label: `${p.label}券` }))
// 找人没找到时写一句（名字、尾号）；手机号没找到时首行给「用这个号新建顾客」，「当券码验」退到次要。
const customerMissed = ref('')
const newPhone = ref('')
const createOpen = ref(false)

// 回车：先看框里是什么（设计审查 P0-1）。名字、尾号、手机号只找人，不去验券；只找到一位就直接选上，同名的要点。
// 其余数字和字母可能是券码也可能是名字的拼写：验券和找人一起做，结果分「顾客」「券」两组。平台照旧手选。
// 空回车把焦点交给可选的动作；不能替前台决定继续哪张单或另开新单。
async function submitScan() {
  if (checkoutSaving.value) return
  const value = scanValue.value.trim()
  if (!value) {
    pickedBox.value?.querySelector<HTMLButtonElement>('[data-pick-action]:enabled')?.focus()
    return
  }
  scanAction.invalidate()
  customerMatches.value = []
  customerMissed.value = ''
  newPhone.value = ''
  const intent = scanIntent(value)
  const findPerson = intent !== 'code' && canCustomer.value
  scanKind.value = findPerson || !canGroupbuy.value ? '' : SCAN_INTENT_LABEL.code
  if (findPerson) {
    const found = await searchCustomers(scanQuery(value))
    if (!found) return
    const only = found.length === 1 ? found[0] : undefined
    if (only) pickCustomer(only)
    else if (!found.length && intent === 'phone') newPhone.value = scanQuery(value)
    else if (!found.length) customerMissed.value = value
    return
  }
  await Promise.all([
    canCustomer.value ? searchCustomers(scanQuery(value)) : undefined,
    canGroupbuy.value ? coupon.value?.verify(value) : undefined
  ])
}

// 手机号没找到人，店员说这其实是券码：照券码验。
async function verifyAsCoupon() {
  const value = scanValue.value.trim()
  newPhone.value = ''
  scanKind.value = SCAN_INTENT_LABEL.code
  await coupon.value?.verify(value)
}

async function searchCustomers(query: string) {
  if (!canCustomer.value) return null
  pickedCustomer.value = null
  customerMatches.value = []
  const data = await scanAction.post(
    () => api.POST('/api/ops/search_customers', { body: { query, include_unidentified: false, limit: 20 } }),
    (res) => {
      if (checkoutSaving.value) return
      customerMatches.value = res.items
      if (res.items.length && selectedOrderID.value) paused.value = true
    },
    { mode: 'hold', key: 'search' }
  )
  return data && !checkoutSaving.value ? data.items : null
}

function pickCustomer(customer: Customer) {
  if (checkoutSaving.value) return
  pickedCustomer.value = customer
  customerMatches.value = []
  scanValue.value = ''
  focusScanIfFinePointer()
  // 收银页可能已经开了很久。同事刚开的单也要列出；只在认出人时刷新，不随每次输入刷新。
  if (businessDate.value) void loadOrders()
}

const pickedOpenOrders = computed(() => pickedCustomer.value
  ? openOrders.value.filter(o => o.customer_id === pickedCustomer.value?.id)
  : [])

// 找人时收起手上的小票（不卸载，已填的分开付还在），只让前台操作明确选中的那一张。
// 改字可以换人，但不能因此重新露出未经确认的原单。
const paused = ref(false)
const picking = computed(() => canCustomer.value && (!!pickedCustomer.value || !!customerMatches.value.length || (paused.value && !!selectedOrderID.value)))

// —— 手机：先看列表，点一张单占满整屏 ——
// 打开的那一屏记在网址里（?view=order），手机自带的返回也回到列表；填了一半的分开付还在，再点开接着收。
const phone = usePhone()
const phoneDetail = usePhoneDetail()
const orderShown = computed(() => phone.value && !picking.value && !!selectedOrderID.value && route.query.view === 'order')
const canBegin = computed(() => can('order.create') && !!businessDate.value && !orderShown.value && !picking.value)
let listTop = 0
let pushedView = false
const scrollBox = () => panelBox.value?.closest('[data-testid="page-scroll"]')

async function showOrder() {
  if (route.query.view === 'order') return
  listTop = scrollBox()?.scrollTop ?? 0
  pushedView = true
  await router.push({ query: { ...route.query, view: 'order' } })
}

function leaveOrder() {
  if (route.query.view !== 'order') return
  // 直接打开这个网址的没有上一屏可退，改写网址。
  if (pushedView) router.back()
  else void router.replace({ query: { ...route.query, view: undefined } })
  pushedView = false
}

watch(orderShown, async (shown) => {
  phoneDetail.value = shown
    ? { label: '进行中的单', back: () => {
        if (!checkoutSaving.value) leaveOrder()
      } }
    : null
  await nextTick()
  scrollBox()?.scrollTo({ top: shown ? 0 : listTop })
})
// 单子结了、挂起了、被别人撤了：右栏空了就回列表。
watch(selectedOrderID, (id) => {
  if (!id) leaveOrder()
})
onBeforeUnmount(() => {
  phoneDetail.value = null
})

const pickedBox = useTemplateRef<HTMLElement>('pickedBox')
const ordersReady = computed(() => !!businessDate.value && !ordersLoading.value && !ordersError.value && !initError.value)
const phoneTail = (id: string) => canCustomer.value ? roster.entries.value[id]?.phoneTail : ''

const returnLabel = computed(() => {
  if (!selectedOrderID.value) return '返回全部'
  const current = openOrders.value.find(o => o.id === selectedOrderID.value)
  const tail = current && phoneTail(current.customer_id)
  return tail ? `返回原单，尾号 ${tail}` : '返回原单'
})

async function returnToCounter() {
  if (checkoutSaving.value || checkingOriginal.value) return
  const id = selectedOrderID.value
  if (id) {
    const ok = await scanAction.run(async (current) => {
      const ready = await panel.value?.refreshIfChanged()
      if (!current() || (selectedOrderID.value && selectedOrderID.value !== id)) return false
      if (!ready && selectedOrderID.value) {
        toast.add({ title: '没能确认原单，请重试', color: 'error' })
        focusScanIfFinePointer()
        return false
      }
      return true
    }, { mode: 'hold', key: 'return' })
    if (!ok) return
  }
  paused.value = false
  pickedCustomer.value = null
  customerMatches.value = []
  scanValue.value = ''
  await nextTick()
  focusPickedOrder()
}

// 同名不同人才加尾号。连项目、时间、做的人和应收都一样时，用小票上的短单号区分。
const orderHints = computed(() => {
  const names = new Map<string, string>()
  const namesakes = new Set<string>()
  const rows = new Map<string, string>()
  const showID = new Set<string>()
  for (const order of openOrders.value) {
    const name = customerName(order.customer_id)
    if (names.has(name) && names.get(name) !== order.customer_id) namesakes.add(name)
    names.set(name, order.customer_id)
    const key = JSON.stringify([name, phoneTail(order.customer_id), orderItemNames(order), clockTime(order.opened_at), orderStaffNames(order), order.receivable])
    const other = rows.get(key)
    if (other) {
      showID.add(order.id)
      showID.add(other)
    }
    rows.set(key, order.id)
  }
  return { namesakes, showID }
})

const couponOrders = computed(() => openOrders.value.map((order) => {
  const name = customerName(order.customer_id)
  const tail = orderHints.value.namesakes.has(name) && phoneTail(order.customer_id)
  return openOrderOption(order, tail ? `${name}，尾号 ${tail}` : name, orderStaffNames(order), orderHints.value.showID.has(order.id))
}))

function resumeOrder(order: Order) {
  if (checkoutSaving.value || checkingOriginal.value || !ordersReady.value || order.customer_id !== pickedCustomer.value?.id) return
  if (order.id === selectedOrderID.value) void returnToCounter()
  else void selectOrder(order, true)
}

// —— 各块之间的联动 ——
function openOrderBegin(customer: Customer | null, deal: Deal | null = null, redemption: Redemption | null = null) {
  openOrderModal.value?.begin(customer, deal, redemption)
}

// 开好单关框时弹窗不还光标（见 CashierOpenOrderModal），由这里放回扫码框；中途读单出错也要放回去。
async function onOpened(order: Order, viaCoupon: boolean) {
  if (viaCoupon) coupon.value?.clear()
  pickedCustomer.value = null
  scanValue.value = ''
  try {
    await loadOrders()
    await selectOrder(order)
    await loadUnlinked()
  } finally {
    focusScanIfFinePointer()
  }
}

function onCouponCleared() {
  scanValue.value = ''
  focusScanIfFinePointer()
}

async function onCouponChanged() {
  await loadUnlinked()
  focusScanIfFinePointer()
}

async function onCouponLinked(orderID: string) {
  await loadOrders()
  const order = openOrders.value.find(o => o.id === orderID)
  if (order) await selectOrder(order)
  await loadUnlinked()
  focusScanIfFinePointer()
}

function onDeferredLinked(redemptionID: string) {
  coupon.value?.forget(redemptionID)
  void loadOrders()
}

async function onCouponUnlinked() {
  await panel.value?.refresh()
  await loadOrders()
  await loadUnlinked()
  focusScanIfFinePointer()
}

async function onCheckedOut(checkoutID: string | null | undefined) {
  emit('moved')
  reloadWanted = false // 下面这次就是补的那次
  await loadOrders()
  await loadUnlinked()
  if (checkoutID) await showReceipt(checkoutID)
  focusScanIfFinePointer()
}

// 撤单退回了卡余额、次数和红包：撤掉的是最近一次结账就不再能补打小票；同一顾客的当前单重新读卡并试算。
async function onVoided(order: Order) {
  if (lastReceipt.value?.checkout_id === order.checkout_id) lastReceipt.value = null
  emit('moved')
  await panel.value?.voided(order)
}

// —— 小票 ——
const { receipt, last: lastReceipt, show: showReceipt, close: closeReceipt } = useReceipt()

// 收银工作台快捷键：Alt + N 快速开单。输入中或有弹窗打开时不触发；桌面端自动聚焦的空扫码框除外。
function onCashierKeydown(event: KeyboardEvent) {
  if (event.isComposing || !event.altKey || event.ctrlKey || event.metaKey || event.shiftKey) return
  if (event.code !== 'KeyN' && event.key.toLowerCase() !== 'n') return
  if (!props.active || checkoutSaving.value || openOrderModal.value?.open) return
  const target = event.target as HTMLElement | null
  if (target?.closest('textarea, select, [contenteditable=""], [contenteditable="true"]')) return
  const input = target?.closest('input')
  const isEmptyScan = input && (input.getAttribute('data-testid') === 'scan-input' || input.getAttribute('aria-label') === '扫码或输入手机号、券码') && !scanValue.value && !input.value
  if (input && !isEmptyScan) return
  if (document.querySelector('[role="dialog"], [role="alertdialog"]')) return
  event.preventDefault()
  openOrderBegin(null)
}

onMounted(() => {
  void init()
  window.addEventListener('keydown', onCashierKeydown)
})
onBeforeUnmount(() => window.removeEventListener('keydown', onCashierKeydown))

// AI 开了单、改了单或结了账（含对话里确认的草稿），挂单列表跟着重读（#616）；
// 选中的单还挂着才重读它（结掉、撤掉、合并走了的，loadOrders 已经把右栏清空）。
// 正在提交结账时不重读：列表先回来会把正在结的单当成没了、清掉右栏，结账的结果就丢了。记下来（reloadWanted），结完再补一次。
async function reloadAfterAIChange() {
  if (checkoutSaving.value) {
    reloadWanted = true
    return
  }
  reloadWanted = false
  await loadOrders()
  // 列表或选中的单还在路上时员工点了结账：面板那次重读会被结账挡掉，同样记下来结完再补。
  if (checkoutSaving.value) {
    reloadWanted = true
    return
  }
  if (selectedOrderID.value) await panel.value?.refreshIfChanged()
  if (checkoutSaving.value) reloadWanted = true
}

watch(checkoutSaving, (saving) => {
  if (!saving && reloadWanted) void reloadAfterAIChange()
})

onDataChanged(['orders'], () => void reloadAfterAIChange())
// 单子多的时候先列这些；正在收的那张总在里面。
const SHORT = 8
const allOpen = ref(false)
// 超时的排最前，其余照开单先后。
const sortedOrders = computed(() => openOrders.value.toSorted((a, b) => Number(overOrders.value.has(b.id)) - Number(overOrders.value.has(a.id))))
const shownOrders = computed(() => sortedOrders.value.filter((o, i) => allOpen.value || i < SHORT || o.id === selectedOrderID.value))

// 正在收一张单：左边收成一窄列单子，右边整块给它。
const working = computed(() => !!selectedOrderID.value && !picking.value)

defineExpose({
  canBegin,
  ready: computed(() => !!businessDate.value),
  busy: checkoutSaving,
  working,
  begin: () => openOrderBegin(null),
  leave: () => panel.value?.clear(),
  // 告诉 AI 员工选中了哪张单（见 usePageContext.ts）。
  orderID: computed(() => working.value && (!phone.value || orderShown.value) ? selectedOrderID.value : '')
})
</script>

<template>
  <div class="desk" :class="working && 'working'">
    <section v-if="canCustomer || canGroupbuy" v-show="!orderShown && !(initError && !pickedCustomer)" class="find min-w-0 space-y-4">
      <form class="flex flex-wrap items-center gap-2" @submit.prevent="submitScan">
        <div class="flex max-w-160 min-w-0 flex-1 flex-wrap items-center gap-2" data-testid="scan-group">
          <UInput
            v-model="scanValue"
            :disabled="checkoutSaving"
            autocomplete="off"
            icon="i-lucide-scan-line"
            :placeholder="canGroupbuy ? '扫团购券，或搜姓名、手机号' : '搜姓名、手机号或尾号'"
            aria-label="扫码或输入手机号、券码"
            data-testid="scan-input"
            class="min-w-0 flex-1 basis-40"
            :class="canGroupbuy && 'max-sm:basis-full'"
            :ui="{ base: 'rounded-full' }"
          />
          <USelect v-if="canGroupbuy" v-model="platform" :items="couponPlatformItems" class="w-32 rounded-full max-sm:flex-1" aria-label="券码平台" :disabled="coupon?.locked" />
          <UButton type="submit" color="neutral" variant="ghost">确认</UButton>
        </div>
        <span v-if="scanLoading" class="text-meta text-muted">搜索中…</span>
        <span v-if="scanKind" data-testid="scan-kind" class="tag bg-tag-gray">识别为{{ scanKind }}</span>
      </form>

      <!-- 找到的顾客一组、券一组（券的面板在下面）：只找到一位时回车已经直接选上了，这里是同名、同尾号要点的。 -->
      <div v-if="customerMatches.length && canCustomer" class="space-y-2">
        <div class="flex flex-wrap items-center justify-between gap-2">
          <p class="text-meta text-muted">顾客，找到 {{ customerMatches.length }} 位，选择一位：</p>
          <UButton size="sm" color="neutral" variant="ghost" :loading="checkingOriginal" @click="returnToCounter">{{ returnLabel }}</UButton>
        </div>
        <div class="flex flex-wrap gap-2" data-testid="customer-matches">
          <UButton v-for="customer in customerMatches" :key="customer.id" color="neutral" variant="ghost" @click="pickCustomer(customer)">
            {{ customerLabel(customer) }}，{{ customer.phone || '无手机号' }}
          </UButton>
        </div>
      </div>
      <div v-else-if="newPhone" class="flex flex-wrap items-center gap-2" data-testid="customer-new-phone">
        <span class="text-meta text-muted">顾客，该手机号无档案</span>
        <UButton v-if="can('customer.edit')" color="neutral" variant="ghost" @click="createOpen = true">用该号码新建顾客</UButton>
        <UButton v-if="canGroupbuy" color="neutral" variant="ghost" @click="verifyAsCoupon">当券码验</UButton>
      </div>
      <!-- empty-state-exempt: 扫码框没认出顾客的一句状态，不是列表空了 -->
      <p v-else-if="customerMissed" class="text-sm text-muted" data-testid="customer-missed">未找到顾客「{{ customerMissed }}」</p>

      <section v-if="pickedCustomer && canCustomer" ref="pickedBox" class="space-y-2" data-testid="picked-customer" aria-label="选择挂单或开单">
        <div class="flex flex-wrap items-center justify-between gap-2">
          <div class="flex min-w-0 flex-wrap items-center gap-2">
            <h2 class="break-all text-lead font-semibold">{{ customerLabel(pickedCustomer) }}</h2>
            <span v-if="visiblePhoneTail(pickedCustomer)" class="text-meta text-muted tabular-nums">尾号 {{ visiblePhoneTail(pickedCustomer) }}</span>
            <span v-if="ordersReady && pickedOpenOrders.length" class="text-meta text-muted">{{ pickedOpenOrders.length }} 张挂单</span>
          </div>
          <UButton color="neutral" variant="ghost" size="sm" :loading="checkingOriginal" @click="returnToCounter">{{ returnLabel }}</UButton>
        </div>
        <LoadError v-if="ordersError && !ordersLoading" title="挂单加载失败" :hint="ordersError" @retry="loadOrders()" />
        <ListSkeleton v-else-if="!ordersReady && !initError" :rows="2" />
        <div v-else-if="ordersReady && pickedOpenOrders.length" class="divide-y divide-default">
          <button
            v-for="order in pickedOpenOrders"
            :key="order.id"
            type="button"
            class="-mx-2 flex min-h-14 w-[calc(100%+16px)] items-center gap-2 rounded-md px-2 py-2 text-left hover:bg-(--color-row-hover)"
            :data-resume-order="order.id"
            data-pick-action
            :disabled="checkoutSaving || checkingOriginal"
            @click="resumeOrder(order)"
          >
            <span class="grid min-w-0 flex-1 sm:grid-cols-[2fr_3fr] sm:items-baseline sm:gap-4">
              <span class="break-all text-base font-medium">{{ orderItemNames(order) }}</span>
              <span class="text-meta text-muted tabular-nums">
                <span v-if="order.backfill" class="tag bg-tag-yellow">补录 {{ order.business_date }}</span>
                <span class="inline-block">{{ formatStamp(order.opened_at) }} 开单</span>
                <template v-if="servingLines.get(order.id)">，<span :class="overOrders.has(order.id) && 'text-error'">{{ servingLines.get(order.id) }}</span></template>
                <span v-if="orderHints.showID.has(order.id)" class="inline-block">，单号 {{ order.id.slice(0, 8) }}</span>
              </span>
            </span>
            <span class="shrink-0 text-right text-sm sm:flex sm:items-center sm:gap-4">
              <span class="block font-medium tabular-nums">{{ yuanFixed(order.receivable) }}</span>
              <span class="block text-meta">{{ order.id === selectedOrderID ? '当前单' : '继续此单' }}</span>
            </span>
            <UIcon name="i-lucide-chevron-right" class="size-4 shrink-0 text-muted" aria-hidden="true" />
          </button>
        </div>
        <UButton v-if="ordersReady" data-pick-action color="neutral" variant="ghost" :disabled="checkoutSaving || checkingOriginal" @click="openOrderBegin(pickedCustomer)">
          {{ pickedOpenOrders.length ? '新开订单' : '为该顾客开单' }}
        </UButton>
      </section>

      <UButton v-if="picking && !pickedCustomer && !customerMatches.length" color="neutral" variant="ghost" :loading="checkingOriginal" @click="returnToCounter">{{ returnLabel }}</UButton>

      <CashierCoupon
        ref="coupon"
        :platform="platform"
        :order-options="couponOrders"
        @open-order="(deal, redemption) => openOrderBegin(pickedCustomer, deal, redemption)"
        @linked="onCouponLinked"
        @unlinked="onCouponUnlinked"
        @changed="onCouponChanged"
        @cleared="onCouponCleared"
      />
    </section>

    <!-- 源码顺序就是窄屏一栏时的顺序（也是键盘顺序）：找顾客 → 进行中 → 当前单 → 已结账 → 右边那一栏。 -->
    <LoadError v-if="initError" whole title="收银台加载失败" :hint="initError" @retry="init()" />
    <section v-show="!orderShown && !picking && (!initError || openOrders.length)" class="open min-w-0" :class="!working && 'ruled'">
      <h2 class="mb-1 text-lead font-semibold">进行中<span v-if="ordersReady || openOrders.length" class="ms-2 text-sm font-normal text-dimmed tabular-nums">{{ openOrders.length }}</span></h2>
      <div class="row-list [--row-inset:12px]" data-testid="open-orders">
        <!-- 营业日还没读到时也算加载中，不能先说「没有进行中的订单」。 -->
        <ListSkeleton v-if="!openOrders.length && !ordersReady && !listed && !ordersError && !initError" :rows="3" />
        <LoadError v-else-if="ordersError && !openOrders.length" whole title="进行中的订单加载失败" :hint="ordersError" @retry="loadOrders()" />
        <EmptyState v-else-if="!openOrders.length && !initError" title="暂无进行中的订单" />
        <!-- 一行一位，整行点了选这张单；顾客小窗在单据标题的姓名上打开。铺满时各项排成列，让出右边后折成两行。 -->
        <div
          v-for="order in shownOrders"
          :key="order.id"
          class="-mx-3 rounded-md px-3"
          :class="order.id === selectedOrderID ? 'bg-fill' : 'hover:bg-(--color-row-hover)'"
        >
          <button
            type="button"
            class="order-row min-h-14 w-full py-2.5 text-left text-meta text-muted"
            :class="!working && 'order-row-wide'"
            :aria-current="order.id === selectedOrderID ? 'true' : undefined"
            :data-order-id="order.id"
            data-testid="open-order"
            :disabled="checkoutSaving || !businessDate"
            @click="selectOrder(order)"
          >
            <span class="who flex min-w-0 items-baseline gap-2">
              <span class="truncate text-base font-medium text-default" :title="customerName(order.customer_id)">{{ customerName(order.customer_id) }}</span>
              <span v-if="orderHints.namesakes.has(customerName(order.customer_id)) && phoneTail(order.customer_id)" class="shrink-0 tabular-nums">尾号 {{ phoneTail(order.customer_id) }}</span>
            </span>
            <span class="what flex min-w-0 items-center gap-2">
              <span v-if="order.backfill" data-testid="backfill-badge" class="tag shrink-0 bg-tag-yellow">补录 {{ order.business_date }}</span>
              <span class="truncate" :title="orderItemNames(order)">{{ orderItemNames(order) }}</span>
            </span>
            <span v-if="servingLines.get(order.id) || clashText(order) || orderHints.showID.has(order.id)" class="doing min-w-0">
              <span v-if="servingLines.get(order.id)" class="block truncate" :class="overOrders.has(order.id) && 'text-error'" :title="servingLines.get(order.id)" data-testid="open-order-serving">{{ servingLines.get(order.id) }}</span>
              <span v-if="orderHints.showID.has(order.id)" class="block truncate tabular-nums">单号 {{ order.id.slice(0, 8) }}</span>
              <span v-if="clashText(order)" data-testid="clash" class="block truncate text-default" :title="clashText(order)">{{ clashText(order) }}</span>
            </span>
            <span class="when text-right tabular-nums">{{ clockTime(order.opened_at) }} 开单</span>
            <span class="sum text-right text-base font-medium text-default tabular-nums">{{ yuanFixed(order.receivable) }}</span>
          </button>
        </div>
      </div>
      <button v-if="openOrders.length > SHORT" type="button" class="mt-1 flex h-10 items-center gap-1.5 text-sm text-muted hover:text-default" :aria-expanded="allOpen" data-testid="open-orders-toggle" @click="allOpen = !allOpen">{{ allOpen ? '收起' : `展开全部 ${openOrders.length} 单` }}<UIcon name="i-lucide-chevron-down" class="size-4 transition-transform motion-reduce:transition-none" :class="allOpen && 'rotate-180'" aria-hidden="true" /></button>
      <div v-if="canCollect && lastReceipt" class="mt-2 flex items-center gap-2 text-meta text-muted" data-testid="last-receipt">
        <span>最近一次结账 {{ yuanFixed(lastReceipt.total) }}</span>
        <UButton size="xs" color="neutral" variant="ghost" class="ms-auto" @click="receipt = lastReceipt">补打小票</UButton>
      </div>
    </section>

    <div v-show="phone ? orderShown : working" ref="panelBox" class="panel min-w-0 scroll-mt-4">
      <CashierOrderPanel
        ref="panel"
        v-model:order-id="selectedOrderID"
        v-model:busy="checkoutSaving"
        :open-orders="openOrders"
        :items="activeItems"
        :staff-items="staffItems"
        :business-date="businessDate"
        :identified-customers="identifiedCustomers"
        :customer-name="customerName"
        :staff-name="staffName"
        :resolve-names="resolveNames"
        :pay-bar="orderShown ? '#phone-action' : undefined"
        @changed="loadOrders"
        @order-read="syncOpenOrder"
        @coupons-changed="loadUnlinked"
        @checked-out="onCheckedOut"
      />
    </div>

    <CashierOrders v-show="!working && !picking" class="settled" :day="today" :today="today" :refresh-key="refreshKey" :window-days="windowDays" @voided="onVoided" @changed="emit('moved')" @aftersale="order => emit('aftersale', order)" />

    <div v-show="!working" class="side min-w-0 space-y-12">
      <slot name="side" />
      <CashierUnlinkedCoupons
        ref="unlinkedList"
        :business-date="businessDate"
        :order-options="couponOrders"
        @linked="onDeferredLinked"
        @revoked="row => coupon?.forget(row.id)"
      />
    </div>
    <NewCustomerModal v-model:open="createOpen" :phone="newPhone" />
    <CashierOpenOrderModal ref="openOrderModal" :items="activeItems" :staff-items="staffItems" :active-staff-ids="activeStaffIds" :business-date="businessDate" :backfill-max-days="backfillMaxDays" @opened="onOpened" />

    <Receipt v-if="receipt" :receipt="receipt" @close="closeReceipt" />
  </div>
</template>

<style scoped>
/* 平时两栏：左边找顾客、进行中、已结账，右边今日收款和待办；收一张单时左边只留一窄列单子。 */
.desk { display: grid; grid-template-columns: minmax(0, 1fr); gap: 40px; align-items: start; }
@media (width >= 64rem) {
  .desk { grid-template-columns: minmax(0, 1.15fr) minmax(0, 1fr); grid-template-rows: auto auto 1fr; column-gap: 72px; }
  .desk > * { grid-column: 1; }
  .desk > .side { grid-column: 2; grid-row: 1 / span 4; }
  .working { grid-template-columns: 18rem minmax(0, 1fr); column-gap: 48px; row-gap: 28px; }
  .working > .find { grid-column: 1 / -1; }
  .working > .panel { grid-column: 2; grid-row: 2 / span 3; }
}
.order-row { display: grid; grid-template: "who sum" auto "what when" auto "doing doing" auto / minmax(0, 1fr) auto; gap: 2px 12px; align-items: center; }
.who { grid-area: who; }
.what { grid-area: what; }
.doing { grid-area: doing; }
.when { grid-area: when; }
.sum { grid-area: sum; }
@media (width >= 64rem) {
  .order-row-wide { grid-template: "who what sum" auto "when doing sum" auto / minmax(0, 1fr) minmax(0, 1.6fr) 5.5rem; column-gap: 20px; }
  .order-row-wide .what { font-size: var(--text-base); color: var(--ui-text); }
  .order-row-wide .when { text-align: left; }
}
</style>
