<script setup lang="ts">
import type { components } from '~/utils/api'
import type { CustomerGlance } from '~/composables/useCustomerGlance'
import * as checkoutUi from '~/utils/checkout'

// 收银「当前单」：顾客头、项目和做的人、加项目、改价、去掉、合并同日挂单、解除团购券，下面试算和结账。
// 选哪张单由页面调 select()；这里改了挂单（金额、项目）就发 changed，页面重读挂单列表。
type Order = components['schemas']['Order']
type OrderItem = components['schemas']['OrderItem']
type Item = components['schemas']['Item']
type CustomerCard = components['schemas']['Card']

interface PaymentRow { method: string, amount: string }
type CountPayment = checkoutUi.CountPayment

const NONE = '__none__'
const props = defineProps<{
  openOrders: Order[]
  items: Item[]
  staffItems: { label: string, value: string }[]
  businessDate: string
  identifiedCustomers: Record<string, boolean>
  customerName: (id: string) => string
  staffName: (id: string | null | undefined) => string
  resolveNames: (orders: Order[]) => Promise<void>
  // 旁边已经用大字写了名字和卡里多少（CustomerStage），这里就只写手机、指定这些。
  named?: boolean
  // 手机上「待收」和「结账」搬到这个节点里，一直贴在屏幕底下；不传就留在付款区。
  payBar?: string
}>()
// orderId：选中的挂单，页面拿来高亮列表；busy：结账进行中，页面这时不让换单。
const orderId = defineModel<string>('orderId', { default: '' })
const busy = defineModel<boolean>('busy', { default: false })
const emit = defineEmits<{
  'changed': []
  'order-read': [order: Order]
  'coupons-changed': []
  'checked-out': [checkoutId: string | null | undefined]
}>()
const api = useApi()
const toast = useToast()
const { can } = useMe()
const canCollect = computed(() => can('payment.collect'))
const canGroupbuy = computed(() => can('groupbuy.redeem'))

const order = ref<Order | null>(null)
const orderAction = useGuardedAction()
const { busy: orderLoading } = orderAction
const action = useGuardedAction()
const { busy: actionSaving } = action
const actions = computed(() => order.value?.actions)
const canAddItem = computed(() => !!actions.value?.add_item)
const canOrderEdit = computed(() => !!actions.value?.edit)
const canReprice = computed(() => !!actions.value?.reprice)
const itemOptions = computed(() => props.items.map(i => ({ label: `${i.name}（${i.price}）`, value: i.id })))

// 顾客头：名字，下一行性别、手机、储值卡余；选单时顺手取一眼顾客（没有 customer.view 就只有性别）。
const { load: loadGlance } = useCustomerGlance()
const glance = ref<CustomerGlance | null>(null)
// 顾客资料没读到：写出来，不然看着像没有过敏记录。
const glanceFailed = ref(false)
const glanceGuard = useRequestGuard()
// 称呼和左栏一样从名册来（未识别顾客、未留姓名的顾客）；还没查清的先算认出了。
const identified = computed(() => !!order.value && props.identifiedCustomers[order.value.customer_id] !== false)
const canPeek = computed(() => can('customer.view') && !!order.value && props.identifiedCustomers[order.value.customer_id] === true)
const headName = computed(() => order.value ? props.customerName(order.value.customer_id) : '')
// 只用这张单顾客的那份：换单后新顾客的还没取回来时，不拿上一位的配方和余额顶着。
const orderGlance = computed(() => order.value && glance.value?.customer.id === order.value.customer_id ? glance.value : null)
const { kinds } = useItemKinds()
const chemical = computed(() => isChemical(kinds.value, (order.value?.items ?? []).filter(item => !item.removed_at).map(item => item.item_id)))
const facts = computed(() => {
  const g = props.named ? null : orderGlance.value
  if (!g) return []
  const { last, formula, customer } = g
  return [
    { label: '上次到店', value: last?.items, note: last ? [dayLabel(last.date), last.staff].filter(Boolean).join('，') : '', to: '' },
    { label: '上次配方', value: formula?.formula, note: formula ? `${dayLabel(formula.date)}，${formula.item}` : '', to: formula ? `/customers/${customer.id}?record=${formula.orderItemID}` : '' },
    { label: '偏好', value: customer.preferences, note: '', to: '' }
  ].filter(fact => fact.value)
})
// 散客留了号就能认出来：名册确认是没认出的顾客、又有改资料的权限时，名字旁边给「补手机号」。
const identify = useTemplateRef<{ begin: (customerID: string) => void }>('identify')
const canIdentify = computed(() => !identified.value && can('customer.edit') && can('customer.view'))

// 单子可能已经归到老顾客名下：他的卡要读进来重新计价，填过的收款作废。
async function onIdentified(_customer: components['schemas']['Customer'], unidentifiedID: string) {
  const target = order.value
  if (target?.customer_id === unidentifiedID) {
    resetCheckout()
    await loadOrder(target.id, true)
  }
  emit('changed')
}

const headMeta = computed(() => {
  if (!order.value) return ''
  const g = orderGlance.value
  return [
    order.value.gender === 'male' ? '男客' : '女客',
    g?.customer.phone,
    g?.balance && !props.named && !canCollect.value ? `储值卡余 ${yuan(money(g.balance))}` : '',
    !props.named && g?.missing.includes('卡余额') ? '卡余额加载失败' : ''
  ].filter(Boolean).join('，')
})

async function loadHead() {
  const target = order.value
  const current = glanceGuard.next()
  glanceFailed.value = false
  if (!target || props.identifiedCustomers[target.customer_id] === false) {
    glance.value = null
    return
  }
  if (glance.value?.customer.id === target.customer_id && !glance.value.missing.length) return
  // 顾客头只是顺带看一眼，取不到（断网）不打断收银，姓名下面写明没读到、可以重试。
  const data = await loadGlance(target.customer_id).catch(() => null)
  if (!current() || order.value?.customer_id !== target.customer_id) return
  glance.value = data
  glanceFailed.value = !data && can('customer.view')
}

// 名字（是否认出是谁）是页面异步查的，查清后再取一次。
// 名册每次刷新都换一份新对象，所以看原始值：顾客没换、是否认出没变就不重取。
watch(() => order.value ? `${order.value.customer_id}:${props.identifiedCustomers[order.value.customer_id]}` : '', () => void loadHead())

// 卡折扣：应收减去试算后的实收（团购、次卡另列）。
const discountTotal = computed(() => order.value && preview.value ? Math.max(0, cents(order.value.receivable) - cents(preview.value.net)) : 0)

// 挂起：这张单先放着不结，回到扫码。
function hold() {
  clear()
  focusScan()
}

const positionNames = ref(new Map<string, string>())
onMounted(async () => {
  const { data } = await api.POST('/api/ops/list_positions', { body: {} })
  if (data) positionNames.value = new Map(data.items.map(p => [p.id, p.name]))
})

function positionsOf(itemID: string) {
  const item = props.items.find(i => i.id === itemID)
  return [...(item?.positions ?? [])].sort((a, b) => a.slot - b.slot)
}

function positionLabel(position: { position_id: string, slot: number }) {
  return positionNames.value.get(position.position_id) ?? `岗位 ${position.slot}`
}

function clear() {
  orderAction.invalidate()
  orderId.value = ''
  order.value = null
  resetCheckout()
}

// 列表还没刷新时另一位同事可能已经结账。只接受仍在进行中的详情，不把旧列表当成未结账的证明。
function discardClosedOrder(data: Order) {
  if (data.status === 'open') return false
  clear()
  const status = { paid: '已结账', voided: '已撤单', merged: '已合并' }[data.status]
  toast.add({ title: `本单${status}`, color: 'warning' })
  // 已结或已撤同时刷新今日已结；不传小票号，不补打他人结账的小票。
  if (data.status === 'merged') emit('changed')
  else emit('checked-out', null)
  return true
}

function acceptOpenOrder(data: Order) {
  order.value = data
  emit('order-read', data)
  return props.resolveNames([data])
}

async function loadOrder(id: string, isSelect: boolean) {
  await orderAction.run(async (current) => {
    const { data, error } = await api.POST('/api/ops/get_order', { body: { id, include_actions: true } })
    if (!current() || orderId.value !== id) return
    if (!data) {
      // 没读出来就不算选着这张单：右栏回到空白小票，顶栏不再另出一个「开单」，左栏那行也不再高亮。
      if (isSelect) orderId.value = ''
      toast.add({ title: errorText(error), color: 'error' })
      return
    }
    if (discardClosedOrder(data)) return
    await acceptOpenOrder(data)
    if (!current() || orderId.value !== id) return
    if (isSelect) {
      await loadCards()
      if (!current()) return
      pickOnlyCard()
    }
    await previewCheckout()
  })
}

async function select(target: Order) {
  if (busy.value) return
  orderId.value = target.id
  order.value = null
  resetCheckout()
  await loadOrder(target.id, true)
}

async function refresh() {
  if (!orderId.value) return
  await loadOrder(orderId.value, false)
}

// AI 改了单（#616）或查人后返回原单：重读选中的这张，和手上的一样就到此为止，
// 员工已经填的收款不动；确实变了才重新试算，收款要重填，提示一句。
// 不作废员工自己发起的读取（对 orderGuard 用 hold 不用 next）；几次重读中只认最后一次。
// 只有确认还是这张挂单才返回 true，让前台恢复原单；读不到要保留草稿，但不能露出旧的结账按钮。
const refreshGuard = useRequestGuard()

async function refreshIfChanged() {
  const id = orderId.value
  if (busy.value || orderLoading.value || !id || !order.value) return false
  const mine = refreshGuard.next()
  const held = orderAction.hold()
  const current = () => mine() && held()
  const { data } = await api.POST('/api/ops/get_order', { body: { id, include_actions: true } })
  if (!current() || orderId.value !== id || !data || busy.value) return false
  if (discardClosedOrder(data)) return false
  if (JSON.stringify(data) === JSON.stringify(order.value)) return true
  // 员工动过收款：分开付、填了次卡抵扣，或者把默认的付款方式换成了别的（只点一下方式不算 touched）。
  const filled = paymentsTouched.value || countPayments.value.length > 0 || payments.value.some(p => p.method !== initialMethod.value)
  // 单变了：旧的试算和收款马上作废，免得新单配着旧试算被点了结账；收款这时就清了，这时就提示。
  invalidatePreview()
  if (filled) toast.add({ title: '订单已变更并重新计价，请重新填写收款', color: 'warning' })
  await acceptOpenOrder(data)
  if (!current() || orderId.value !== id) return false
  await previewCheckout()
  return current() && orderId.value === id
}

// 撤单退回了卡余额、次数和红包：同一顾客的当前单重新读卡并试算。
async function voided(target: Order) {
  if (order.value?.customer_id !== target.customer_id) return
  invalidatePreview()
  await loadCards()
  await refresh()
}

// —— 编辑项目 ——
// 写操作回来时可能已经换了单：只让列表刷新，不清新单的试算和已填的收款（CODING_STANDARDS「返回后确认还是当前对象」）。
async function afterEdit(targetID: string) {
  if (orderId.value !== targetID) {
    emit('changed')
    return
  }
  invalidatePreview()
  await refresh()
  emit('changed')
  focusScan()
}

const addItemForm = useModalForm()
const { open: addItemOpen, saving: addItemSaving } = addItemForm
const addItemID = ref('')
const addItemStaff = ref<Record<number, string>>({})

function addItemBegin() {
  addItemForm.begin(() => {
    addItemID.value = ''
    addItemStaff.value = {}
  })
}

async function saveAddItem() {
  if (!order.value || !addItemID.value || !canAddItem.value) return
  const target = order.value
  await addItemForm.post(
    () => api.POST('/api/ops/add_order_item', {
      body: {
        order_id: target.id,
        item: {
          item_id: addItemID.value,
          staff: positionsOf(addItemID.value).filter(p => addItemStaff.value[p.slot]).map(p => ({ slot: p.slot, staff_id: addItemStaff.value[p.slot]! }))
        }
      }
    }),
    async () => {
      addItemOpen.value = false
      await afterEdit(target.id)
    }
  )
}

// 去掉点错了不用重新找项目、重新填人：提示里给「撤销」，原样恢复原来的项目行（价格和做的人都不变）。
async function removeItem(item: OrderItem) {
  const target = order.value
  if (!target || !canOrderEdit.value) return
  await action.post(
    () => api.POST('/api/ops/remove_order_item', { body: { order_id: target.id, order_item_id: item.id } }),
    async () => {
      toast.add({
        title: `已移除${item.item_name}`,
        color: 'neutral',
        // 带「撤销」的多留一会儿，默认 4 秒来不及点。
        duration: 8000,
        orientation: 'horizontal',
        actions: [{ label: '撤销', color: 'neutral', variant: 'link', onClick: () => void undoRemove(target.id, item) }]
      })
      await afterEdit(target.id)
    }
  )
}

async function undoRemove(orderID: string, item: OrderItem) {
  if (actionSaving.value) return
  await action.run(async () => {
    const { data, error } = await api.POST('/api/ops/restore_order_item', { body: { order_id: orderID, order_item_id: item.id } })
    if (!data) {
      toast.add({ title: errorText(error), color: 'error' })
      return
    }
    await afterEdit(orderID)
  })
}

// 同一顾客、同一营业日、同为补录或同为普通单，且每张都能改的其他挂单可以并进当前单（merge_orders 的条件）。
const mergeableOrders = computed(() => {
  const target = order.value
  if (!target) return []
  return props.openOrders.filter(o => o.id !== target.id && o.customer_id === target.customer_id && o.business_date === target.business_date && o.backfill === target.backfill && !!o.actions?.edit)
})

async function mergeOrders() {
  const target = order.value
  const merged = mergeableOrders.value.map(o => o.id)
  if (!target || !canOrderEdit.value || !merged.length) return
  await action.post(
    () => api.POST('/api/ops/merge_orders', { body: { order_id: target.id, merged_order_ids: merged } }),
    async () => {
      toast.add({ title: `已合并 ${merged.length} 张挂单`, color: 'success' })
      await afterEdit(target.id)
    }
  )
}

async function changeStaff(item: OrderItem, slot: number, staffID: string) {
  const target = order.value
  if (!target || !canOrderEdit.value) return
  const staff = item.positions
    .map(p => ({ slot: p.slot, staff_id: p.slot === slot ? staffID : (p.staff_id ?? '') }))
    .filter(p => p.staff_id)
  await action.post(
    () => api.POST('/api/ops/set_order_item_staff', { body: { order_id: target.id, order_item_id: item.id, staff } }),
    async () => {
      // 已换单就不动新单；挂单列表不显示做的人，也不用通知刷新。
      if (orderId.value !== target.id) return
      invalidatePreview()
      await refresh()
      focusScan()
    }
  )
}

const repriceForm = useModalForm()
const { open: repriceOpen, saving: repriceSaving } = repriceForm
const repriceItem = ref<OrderItem | null>(null)
const repricePrice = ref('0.00')
const repriceReason = ref('')

function repriceBegin(item: OrderItem) {
  repriceForm.begin(() => {
    repriceItem.value = item
    repricePrice.value = item.price
    repriceReason.value = ''
  })
}

// 改价快捷：照现在的价打 9 折、8 折，抹掉个位的零头；四舍五入到元，和现价一样的不出。
const repricePresets = computed(() => {
  const base = repriceItem.value ? cents(repriceItem.value.price) : 0
  if (!base) return []
  const whole = (tenths: number) => Math.round(base * tenths / 1000) * 100
  return [
    { label: '9 折', value: whole(9) },
    { label: '8 折', value: whole(8) },
    { label: '抹零', value: Math.floor(base / 1000) * 1000 }
  ]
    .filter(p => p.value > 0 && p.value !== base)
    .map(p => ({ label: `${p.label} ${yuan(money(p.value))}`, value: money(p.value) }))
})

async function saveReprice() {
  const target = order.value
  const item = repriceItem.value
  if (!target || !item || !canReprice.value) return
  await repriceForm.post(
    () => api.POST('/api/ops/reprice_order_item', {
      body: { order_id: target.id, order_item_id: item.id, price: repricePrice.value, reason: repriceReason.value.trim() }
    }),
    async () => {
      repriceOpen.value = false
      await afterEdit(target.id)
    }
  )
}

async function unlinkCoupon(redemptionID: string) {
  const target = order.value
  if (!target || !canGroupbuy.value) return
  await action.post(
    () => api.POST('/api/ops/unlink_coupon_order', { body: { redemption_id: redemptionID } }),
    async () => {
      toast.add({ title: '已解除关联', color: 'success' })
      emit('coupons-changed')
      await afterEdit(target.id)
    }
  )
}

// —— 结账 ——
const preview = ref<components['schemas']['PreviewCheckout'] | null>(null)
// 第一次试算就没成：待收那里原位写原因和「重试」，不写金额。已有试算时再算失败只提示，按钮会变成「重新计价」。
const previewError = ref('')
const previewAction = useGuardedAction()
const { busy: previewLoading } = previewAction
const payments = ref<PaymentRow[]>([])
const paymentsTouched = ref(false)
const paymentResetKey = ref(0)
const countPayments = ref<CountPayment[]>([])
const selectedCardID = ref(NONE)
// 按计价卡试算时次卡、团购已经抵完（待收 0）：卡余额没有可付的，后端也就不按卡价算。
// 记下来后收款方式里不出卡余额，免得按原价补差时默认点上卡余额、又切回卡价，来回试算。
const cardCoversAll = ref(false)
const cards = ref<CustomerCard[]>([])
const cardsGuard = useRequestGuard()
// 储值卡没读到不等于没有卡：先挡住收款，重试读到，或者由前台明确按原价收。
const cardsFailed = ref('')
const withoutCards = ref(false)
const cardsUnread = computed(() => !!cardsFailed.value && !cards.value.length && identified.value)
const cardsBlocked = computed(() => cardsUnread.value && !withoutCards.value)
const cardItems = computed(() => cards.value.filter(c => cents(c.principal) + cents(c.bonus) > 0).map(c => ({
  label: [c.card_type_name, `本金 ${yuan(c.principal)}`, cents(c.bonus) ? `赠送 ${yuan(c.bonus)}` : ''].filter(Boolean).join('，'),
  value: c.id
})))
// #709：收款方式、默认方式、待收、次卡抵扣/可用性都不再在组件里重算。组件只接后端 preview_checkout 的结论与 checkout module。
const paymentMethods = computed(() => checkoutUi.checkoutMethods({
  canViewCards: can('customer.view'), cardBalanceCount: cardItems.value.length, cardCoversAll: cardCoversAll.value,
  canDebt: !!order.value && !!props.identifiedCustomers[order.value.customer_id]
}))
const groupbuyTotal = computed(() => checkoutUi.groupbuyTotal(preview.value))
const countTotal = computed(() => checkoutUi.countPaymentTotal(countPayments.value))
// 待收只取后端结论：提交次卡抵扣后由 preview_checkout 返回 expected_cash（次卡抵扣在 runPreview 里随 count_payments 发给后端）。
const expectedCash = computed(() => checkoutUi.expectedCash(preview.value))
const due = computed(() => moneyParts(expectedCash.value))
// 收款默认方式：选着的计价卡余额够付要收的钱，默认卡余额，否则为空、等前台自己点。之后换卡不改已点的方式。
const initialMethod = computed(() => checkoutUi.defaultMethod({ selectedCard: cards.value.find(c => c.id === selectedCardID.value), due: expectedCash.value, methods: paymentMethods.value }))

function resetCheckout() {
  invalidatePreview()
  cardsGuard.invalidate()
  selectedCardID.value = NONE
  cards.value = []
  cardsFailed.value = ''
  withoutCards.value = false
}

function invalidatePreview() {
  previewAction.invalidate()
  cardCoversAll.value = false
  previewError.value = ''
  preview.value = null
  payments.value = []
  paymentsTouched.value = false
  paymentResetKey.value++
  countPayments.value = []
}

// 结账时原地办卡、充值（设计审查 P1-14）：选着储值卡就给它充值，没选卡或选的是次卡就办卡；
// 存好后重读卡、选上这张储值卡，按卡价重新试算，回到这张单接着收；已经点过的收款方式不留，次卡抵扣留着。
const sell = useTemplateRef<{ begin: (customer: string, card: CustomerCard | null) => Promise<void> }>('sell')
// 只给认出来的顾客办卡、充值：散客单上挂的是没留电话的占位顾客，卡办上去以后找不到人（和挂账、记配方同一个口径）。
const canSell = computed(() => can('card.sell') && can('customer.view') && !!order.value && props.identifiedCustomers[order.value.customer_id] === true)
const selectedCard = computed(() => cards.value.find(c => c.id === selectedCardID.value) ?? null)
// 选着储值卡就给它充值；没选卡、或选的是次卡就办新卡。按钮上的字和打开的弹窗都按这一个算。
const rechargeCard = computed(() => selectedCard.value?.kind === 'count' ? null : selectedCard.value)
// 选着的卡付不完要收的钱：按钮旁写「余额不够」，免得收到一半才发现。
const balanceShort = computed(() => !!preview.value && !!selectedCard.value
  && cents(selectedCard.value.principal) + cents(selectedCard.value.bonus) < cents(expectedCash.value))

function sellBegin() {
  const customer = order.value?.customer_id
  if (!customer) return
  void sell.value?.begin(customer, rechargeCard.value)
}

// stillOpen：弹窗中途关了就只重读卡，不替前台换计价卡、不重建收款区，关窗后她自己点的不动。
async function sellSaved(card: CustomerCard, stillOpen: boolean) {
  if (order.value?.customer_id !== card.customer_id) return
  await loadCards()
  if (!stillOpen || order.value?.customer_id !== card.customer_id) return
  if (cardItems.value.some(item => item.value === card.id)) selectedCardID.value = card.id
  // 收款区重建一次，默认方式重新按卡余额够不够来定（充之前是现金，充完该是卡余额）；
  // 已经点好的次卡抵扣留着，试算后按新价重算。
  const kept = countPayments.value
  invalidatePreview()
  countPayments.value = kept
  await previewCheckout()
}

async function loadCards() {
  const id = order.value?.customer_id
  if (!id || !can('customer.view')) return
  const current = cardsGuard.next()
  const { data, error } = await api.POST('/api/ops/list_customer_cards', { body: { customer_id: id } })
  if (!current() || order.value?.customer_id !== id) return
  // 读过一次就留着旧的。
  cardsFailed.value = data ? '' : errorText(error)
  if (data) cards.value = data.items.filter(c => c.status === 'active')
}

// 只有一张有余额的储值卡：默认按它计价（工单 #539），免得忘了选卡把该扣卡的单收成现金。几张卡时不替人选，旁边提示选一张。
function pickOnlyCard() {
  const only = cardItems.value.length === 1 ? cardItems.value[0] : undefined
  if (only) selectedCardID.value = only.value
}

// 重试读到了，就和刚选单时一样选卡、按卡价重新试算；已经选着卡、填了收款的不动。
async function retryCards() {
  const id = orderId.value
  const first = !cards.value.length
  await loadCards()
  if (cardsFailed.value || orderId.value !== id) return
  // 姓名下面的卡余额也跟着重读，不留着「加载失败」。
  void loadHead()
  if (!first) return
  withoutCards.value = false
  pickOnlyCard()
  if (selectedCardID.value !== NONE) await previewCheckout()
}

// 次卡可用卡与可抵扣金额、剩余次数都来自后端 count_options（Card 本身不再决定哪张卡能用）。
function countCardsFor(itemID: string) {
  const line = preview.value?.items.find(item => item.id === itemID)
  return line ? checkoutUi.countOptionsForLine(preview.value, itemID) : []
}

function countPaymentFor(orderItemID: string) {
  return countPayments.value.find(payment => payment.order_item_id === orderItemID)
}

function previewLineNet(orderItemID: string) {
  return preview.value?.items.find(item => item.id === orderItemID)?.item_id ? checkoutUi.countOptionAmount(preview.value, orderItemID) : ''
}

const countOpen = ref(false)
const countTarget = ref<OrderItem | null>(null)
const countCardID = ref(NONE)
const countCardOptions = computed(() => {
  const item = countTarget.value
  if (!item) return []
  return checkoutUi.countCardOptionsForLine(preview.value, item.id)
})

function countBegin(item: OrderItem) {
  const matching = countCardsFor(item.id)
  if (!matching.length) return
  countTarget.value = item
  countCardID.value = matching[0]!.card_id
  countOpen.value = true
}

function addCountPayment() {
  const item = countTarget.value
  if (!item || !preview.value || !countCardID.value) return
  const payment = checkoutUi.countPaymentFromPreview(preview.value, { id: item.id, item_name: item.item_name }, countCardID.value)
  if (!payment) {
    toast.add({ title: '试算未完成', color: 'error' })
    return
  }
  countPayments.value = [
    ...countPayments.value.filter(p => p.order_item_id !== item.id),
    payment
  ]
  countOpen.value = false
  countTarget.value = null
  // 次卡抵扣改变了后端待收：重新试算（带 count_payments），保持已点收款方式。
  void refreshPreviewForCounts()
}

function removeCountPayment(orderItemID: string) {
  cardCoversAll.value = false
  countPayments.value = countPayments.value.filter(payment => payment.order_item_id !== orderItemID)
  void refreshPreviewForCounts()
}

// 次卡抵扣按试算返回的 count_options/新金额重算；行没了、卡不可用或折后为 0 的去掉（checkout module 纯函数）。
function repriceCountPayments(data: components['schemas']['PreviewCheckout']) {
  countPayments.value = checkoutUi.repriceCountPayments(countPayments.value, data)
}

async function runPreview(cardId: string | undefined, resetPayments: boolean) {
  const target = order.value
  if (!target || !canCollect.value) return
  if (resetPayments) cardCoversAll.value = false
  const countPaymentsBody = countPayments.value.map(p => ({ order_item_id: p.order_item_id, card_id: p.card_id }))
  previewError.value = ''
  await previewAction.run(async (current) => {
    const { data, error } = await api.POST('/api/ops/preview_checkout', { body: { order_id: target.id, card_id: cardId, count_payments: countPaymentsBody } })
    if (!current()) return
    if (!data) {
      if (preview.value) toast.add({ title: errorText(error), color: 'error' })
      else previewError.value = errorText(error)
      return
    }
    preview.value = data
    if (resetPayments) {
      paymentsTouched.value = false
      payments.value = []
      paymentResetKey.value++
    }
    repriceCountPayments(data)
  })
}

const previewCheckout = () => runPreview(selectedCardID.value === NONE ? undefined : selectedCardID.value, true)

// 后端只在有卡余额付款时按计价卡打折（第一笔卡余额付款定计价卡）：选了计价卡却改用微信、现金付，
// 或次卡、团购按卡价已经抵完、没有卡余额付款，都该按原价算。试算按哪张卡算的和眼下的收款对不上时，按收款重新试算一次。
// 只换价钱，不动已经点好的付款方式：没分开付的按新待收收全额，分开付填过金额的留着，收款区会写还差多少。
// 还没点收款方式时也按原价算（见 pricingCardMismatch）。
const usesCardBalance = computed(() => payments.value.some(p => p.method === 'card'))
const pricingMismatch = computed(() => checkoutUi.pricingCardMismatch({
  preview: preview.value, selectedCardID: selectedCardID.value === NONE ? null : selectedCardID.value, cardCoversAll: cardCoversAll.value,
  payments: payments.value, defaultMethod: initialMethod.value, due: expectedCash.value, none: NONE
}))

watch([preview, countTotal], () => {
  if (checkoutUi.cardCoversAllAfterPreview({ preview: preview.value, due: expectedCash.value })) cardCoversAll.value = true
})

// 按收款方式重新试算：只换价钱，不改已选收款方式；把当前次卡抵扣一起送后端算待收。
// 下一次试算带哪张卡：与 pricingMismatch 的「期望卡」共用 module 的 requestedPricingCardID（用卡余额付款且未被抵完→选中的卡，否则不带卡按原价）。
const pricingCardID = computed(() => checkoutUi.requestedPricingCardID({
  selectedCardID: selectedCardID.value, cardCoversAll: cardCoversAll.value, payments: payments.value, none: NONE
}) ?? undefined)
const repriceForPayments = () => pricingMismatch.value ? runPreview(pricingCardID.value, false) : Promise.resolve()
// 次卡抵扣变化会改变后端 expected_cash：不论计价卡是否不一致，都把当前次卡抵扣带给后端重算一次（不改收款方式）。
const refreshPreviewForCounts = () => runPreview(pricingCardID.value, false)

watch(pricingMismatch, (mismatch) => {
  if (mismatch) void repriceForPayments()
})

// 提交校验和付款区的提示用同一个结果。计价未更新时按钮改成「重新计价」，点了再试算一次。
const paymentIssue = computed(() => checkoutUi.paymentIssueFor({
  mismatch: pricingMismatch.value, usesCardBalance: usesCardBalance.value,
  selectedCardID: selectedCardID.value === NONE ? null : selectedCardID.value, none: NONE,
  payments: payments.value, due: expectedCash.value
}))

const checkoutText = computed(() => checkoutUi.checkoutLabel({
  payments: payments.value, due: expectedCash.value, stale: pricingMismatch.value && !previewLoading.value, compact: !!props.payBar
}))

// 有必填岗位没选员工就结不了账：写在按钮上面，不等点了才报。
const unstaffed = computed(() => order.value?.items.filter(item => !item.removed_at && item.positions.some(p => p.required && !p.staff_id)).map(item => item.item_name) ?? [])

// 结账没成的原因写在结账按钮上面；改了收款、换了单或重新试算就收走。
const checkoutError = ref('')
watch([payments, preview, orderId], () => {
  checkoutError.value = ''
})

async function checkout() {
  if (busy.value || !canCollect.value) return
  const target = order.value
  if (!target || !preview.value || cardsBlocked.value) return
  // 价钱和收款方式对不上：平时监听已经在重新试算、结账按钮也灰着；走到这里多半是上次重新试算失败了，再算一次，这次不结。
  if (pricingMismatch.value) {
    toast.add({ title: '收款方式变更，须重新计价后结账', color: 'warning' })
    if (!previewLoading.value) void repriceForPayments()
    return
  }
  if (paymentIssue.value || unstaffed.value.length) return
  const cashPayments: components['schemas']['PaymentInput'][] = payments.value.map(p => p.method === 'card'
    ? { method: 'card' as const, card_id: selectedCardID.value, amount: p.amount }
    : { method: p.method as components['schemas']['PaymentInput']['method'], amount: p.amount })
  const countInputs: components['schemas']['PaymentInput'][] = countPayments.value.map(payment => ({
    method: 'count', card_id: payment.card_id, order_item_id: payment.order_item_id, amount: payment.amount
  }))
  // 结好后的提示条要写的：谁、收了多少；认出的顾客带一步「记配方」去档案。
  const doneName = headName.value
  const doneTotal = preview.value.net
  const doneCustomer = identified.value && can('customer.view') ? target.customer_id : ''
  // 「记配方」直接打开这张单第一个服务项目的录入处；只买了卖品的单没有配方可记。
  const doneService = target.items.find(item => item.item_kind === 'service' && !item.removed_at)?.id
  const current = orderAction.hold()
  busy.value = true
  checkoutError.value = ''
  try {
    const { data, error } = await api.POST('/api/ops/checkout_orders', {
      body: { orders: [{ order_id: target.id, payments: [...countInputs, ...cashPayments] }] }
    })
    if (!current() || orderId.value !== target.id) return
    if (!data) {
      checkoutError.value = errorText(error)
      return
    }
    clear()
    toast.add({
      title: `${doneName}结账完成 ${yuanFixed(doneTotal)}`,
      color: 'success',
      duration: doneCustomer && doneService ? 8000 : undefined,
      orientation: 'horizontal',
      actions: doneCustomer && doneService ? [{ label: '记录配方', color: 'neutral', variant: 'link', onClick: () => void navigateTo(`/customers/${doneCustomer}?record=${doneService}`) }] : undefined
    })
    emit('checked-out', data.items[0]?.checkout_id)
  } finally {
    busy.value = false
  }
}

defineExpose({ select, clear, refresh, refreshIfChanged, voided })
</script>

<template>
  <!-- 当前单分两半：左边是做了什么（顾客、项目、券），右边是收多少（计价卡、抵扣、待收、付款方式、结账）。
       右半用浅灰底、跟着滚动停住，结账按钮总在同一处。站着点的付款区控件 44 高。 -->
  <section data-testid="selected-order" class="@container">
    <ListSkeleton v-if="orderLoading && !order" :rows="3" />
    <template v-else-if="order">
      <div class="grid grid-cols-1 items-start gap-x-8 gap-y-6" :class="canCollect && '@2xl:grid-rows-[auto_1fr] @2xl:grid-cols-[minmax(0,1fr)_21rem] @3xl:grid-cols-[minmax(0,1fr)_25rem]'" data-testid="order-receipt">
        <div class="min-w-0">
          <header class="flex items-center gap-4 pb-2">
            <div class="min-w-0 flex-1">
              <h2 v-if="!named || order.designated || order.backfill" tabindex="-1" class="flex scroll-mt-4 flex-wrap items-center gap-2 text-figure font-semibold">
                <CustomerPeek v-if="!named && canPeek" :customer-id="order.customer_id">
                  <button type="button" class="tap-area min-w-0 truncate text-start underline-offset-4 hover:underline focus-visible:underline" aria-haspopup="dialog">{{ headName }}</button>
                </CustomerPeek>
                <span v-else-if="!named" class="truncate">{{ headName }}</span>
                <span v-if="order.designated" class="tag">指定</span>
                <span v-if="order.backfill" data-testid="selected-backfill" class="tag tag-notice">补录 {{ dayLabel(order.business_date) }}</span>
              </h2>
              <p class="mt-0.5 truncate text-meta text-muted tabular-nums">{{ headMeta }}</p>
              <SafetyNote v-if="!named" :labels="identified ? orderGlance?.customer.active_safety_labels : []" :chemical="chemical" class="mt-2" />
              <LoadError v-if="glanceFailed && !named" title="顾客资料加载失败" hint="过敏等安全提醒未显示" data-testid="glance-error" @retry="loadHead" />
            </div>
            <UButton v-if="canIdentify" size="sm" color="neutral" variant="ghost" class="shrink-0" :disabled="busy" data-testid="order-identify" @click="identify?.begin(order.customer_id)">补手机号</UButton>
          </header>

          <div v-if="canOrderEdit && mergeableOrders.length" class="mt-4 flex items-center gap-2 rounded-card bg-fill px-4 py-2 text-sm" role="status" data-testid="merge-hint">
            <span>另有 {{ mergeableOrders.length }} 张同日挂单 {{ yuan(money(mergeableOrders.reduce((sum, o) => sum + cents(o.receivable), 0))) }}，可合并结账</span>
            <UButton size="sm" color="neutral" variant="ghost" class="ms-auto shrink-0" :loading="actionSaving" :disabled="busy" @click="mergeOrders">合并到本单</UButton>
          </div>

          <div class="py-2">
            <div
              v-for="item in order.items.filter(i => !i.removed_at)"
              :key="item.id"
              class="group/row border-b border-line py-2 text-sm"
              :data-order-item="item.item_name"
            >
              <!-- 第一行项目和价格，第二行各岗位是谁做的。 -->
              <div class="flex items-start gap-x-2">
                <div class="flex min-w-0 flex-1 flex-wrap items-center gap-x-2">
                  <span class="flex min-h-7 items-center font-medium">{{ item.item_name }}</span>
                  <span v-if="item.price_source === 'manual'" class="text-meta text-muted">改价</span>
                  <!-- 用次卡、改价、去掉跟在同一行，改价和移除平时收成「···」，移到这一行就原位换成两个按钮；不另起一行，免得每个项目下面空一截。 -->
                  <template v-if="canCollect">
                    <template v-if="countPaymentFor(item.id)">
                      <span class="tag">已用次卡 {{ countPaymentFor(item.id)?.card_name }}</span>
                      <UButton size="sm" color="neutral" variant="ghost" @click="removeCountPayment(item.id)">取消次卡扣次</UButton>
                    </template>
                    <UButton v-else-if="countCardsFor(item.id).length" size="sm" color="neutral" variant="ghost" :disabled="!preview || busy" @click="countBegin(item)">次卡扣次</UButton>
                  </template>
                </div>
                <span class="flex min-h-7 shrink-0 items-center gap-1">
                  <span v-if="canReprice || canOrderEdit" class="me-1.5 grid items-center justify-items-end">
                    <UIcon name="i-lucide-ellipsis" class="col-start-1 row-start-1 size-4.5 text-muted group-focus-within/row:opacity-0 group-hover/row:opacity-0 any-pointer-coarse:opacity-0" aria-hidden="true" />
                    <span class="col-start-1 row-start-1 flex gap-1 opacity-0 group-hover/row:opacity-100 group-focus-within/row:opacity-100 any-pointer-coarse:opacity-100">
                      <UButton v-if="canReprice" size="sm" color="neutral" variant="ghost" @click="repriceBegin(item)">改价</UButton>
                      <UButton v-if="canOrderEdit" size="sm" color="error" variant="ghost" :loading="actionSaving" @click="removeItem(item)">移除</UButton>
                    </span>
                  </span>
                  <span class="min-w-14 text-right font-medium tabular-nums">{{ yuanFixed(item.price) }}</span>
                </span>
              </div>
              <div v-if="item.positions.length" class="flex flex-wrap items-center gap-x-4">
                <span v-for="position in [...item.positions].sort((a, b) => a.slot - b.slot)" :key="position.slot" class="flex min-h-7 items-center">
                  <span class="text-xs text-dimmed" data-testid="position-name">{{ positionLabel(position) }}</span>
                  <USelect
                    v-if="canOrderEdit"
                    :model-value="position.staff_id ?? NONE"
                    :items="[{ label: '未填', value: NONE }, ...staffItems]"
                    variant="ghost"
                    size="sm"
                    class="text-muted"
                    :aria-label="`${item.item_name} 岗位${position.slot}员工`"
                    @update:model-value="value => changeStaff(item, position.slot, String(value === NONE ? '' : value))"
                  />
                  <span v-else class="ms-1.5 text-muted">{{ staffName(position.staff_id) }}</span>
                  <!-- 必填只在还没填人时提醒，填上了就不占位置。 -->
                  <span v-if="position.required && !position.staff_id" class="tag tag-notice">必填</span>
                </span>
              </div>
            </div>
            <UButton v-if="canAddItem" size="sm" color="neutral" variant="ghost" class="mt-2 text-muted hover:text-default" @click="addItemBegin">加项目</UButton>
          </div>

          <div v-if="canGroupbuy && order.groupbuy.length" class="border-b border-line py-3" data-testid="order-groupbuy">
            <p class="mb-1 text-meta text-muted">关联团购券</p>
            <div v-for="coupon in order.groupbuy" :key="coupon.redemption_id" class="flex flex-wrap items-center gap-x-3 gap-y-1 py-1 text-sm">
              <span>{{ coupon.deal_name }}</span>
              <span class="tag">{{ platformLabel(coupon.platform) }}</span>
              <span class="text-meta text-muted tabular-nums">购买价 {{ coupon.purchase_price }}，门店标价 {{ coupon.store_price }}</span>
              <UButton size="sm" color="error" variant="ghost" class="ms-auto" :loading="actionSaving" @click="unlinkCoupon(coupon.redemption_id)">解除关联</UButton>
            </div>
          </div>

          <p v-if="!canCollect" class="pt-3 text-meta text-muted tabular-nums">应收 {{ yuanFixed(order.receivable) }}，未结账</p>
        </div>

        <div v-if="canCollect" class="min-w-0 @2xl:row-span-2 @2xl:sticky @2xl:top-2 @2xl:border-s @2xl:border-line @2xl:ps-8" data-testid="order-pay">
          <div class="space-y-3">
            <div v-if="cardsFailed && identified" data-testid="cards-error">
              <LoadError title="储值卡加载失败" :hint="cardsBlocked ? '重试后结账，或确认按原价收' : cardsFailed" class="justify-between" @retry="retryCards" />
              <UButton v-if="cardsBlocked" size="sm" color="neutral" variant="ghost" :disabled="!preview" data-testid="cards-skip" @click="withoutCards = true">不使用卡，按原价收</UButton>
            </div>
            <!-- 一行放得下卡名、余额和充值就放一行；放不下时充值留在「计价卡」这行右边，卡名换到下一行，余额不截断。 -->
            <div v-if="!cardsUnread" class="@container">
              <div class="flex flex-wrap items-center gap-2 text-sm">
                <span class="text-muted">计价卡</span>
                <USelect v-model="selectedCardID" :items="[{ label: '不使用卡', value: NONE }, ...cardItems]" variant="ghost" size="sm" class="order-1 -ms-2 min-w-0 max-w-full @min-[360px]:order-none @min-[360px]:ms-0" aria-label="计价卡" @update:model-value="() => previewCheckout()" />
                <span v-if="selectedCardID === NONE && cardItems.length > 1" class="order-1 @min-[360px]:order-none text-meta text-muted" data-testid="pick-card-hint">有 {{ cardItems.length }} 张卡，选一张计价</span>
                <span v-else-if="preview && selectedCardID !== NONE && !preview.pricing_card_id" class="order-1 @min-[360px]:order-none text-meta text-muted" data-testid="card-price-hint">{{ cardCoversAll ? '卡价已全额抵扣，按原价收取' : '不使用卡余额，按原价收取' }}</span>
                <span v-if="balanceShort" class="order-1 @min-[360px]:order-none text-meta text-ink-orange" data-testid="card-short">余额不足</span>
                <UButton v-if="canSell" size="sm" color="neutral" variant="ghost" class="ms-auto" :disabled="busy" data-testid="cashier-sell-card" @click="sellBegin">{{ rechargeCard ? '充值' : '办卡' }}</UButton>
                <span v-if="previewLoading" class="text-meta text-muted">试算中…</span>
              </div>
            </div>
            <template v-if="preview">
              <div v-if="discountTotal" class="flex justify-between text-sm text-muted tabular-nums"><span>卡折扣</span><span>−{{ yuanFixed(discountTotal / 100) }}</span></div>
              <div v-if="groupbuyTotal" class="flex justify-between text-sm text-muted tabular-nums"><span>团购抵扣</span><span>−{{ yuanFixed(groupbuyTotal / 100) }}</span></div>
              <div v-if="countTotal" class="flex justify-between text-sm text-muted tabular-nums"><span>次卡抵扣</span><span>−{{ yuanFixed(countTotal / 100) }}</span></div>
              <div v-if="countPayments.length" class="space-y-1" data-testid="count-payments">
                <div v-for="payment in countPayments" :key="payment.order_item_id" class="flex items-center justify-between gap-2 text-meta text-muted">
                  <span>次卡 {{ payment.card_name }}，{{ payment.item_name }}，{{ payment.amount }}</span>
                  <UButton size="xs" color="neutral" variant="ghost" @click="removeCountPayment(payment.order_item_id)">取消</UButton>
                </div>
              </div>
            </template>
            <Teleport defer :to="payBar ?? 'body'" :disabled="!payBar">
              <LoadError v-if="previewError" title="计价失败，暂不能结账" :hint="previewError" class="justify-between" :class="payBar && 'flex-1'" data-testid="preview-error" @retry="previewCheckout" />
              <div v-else-if="!cardsBlocked" class="flex flex-wrap items-baseline justify-between gap-x-2" :class="payBar ? 'flex-1' : 'pt-2'">
                <span class="text-sm font-medium">待收</span>
                <!-- 试算回来之前写单上的实收（灰），回来后才是要收的钱（cash-expected）。 -->
                <span v-if="preview" class="money font-display font-semibold tracking-tight tabular-nums" :class="payBar ? 'text-title' : 'text-amount'"><small>¥</small><span data-testid="cash-expected">{{ due.sign }}{{ due.digits }}<small>{{ due.cents }}</small></span></span>
                <span v-else class="font-display font-semibold tracking-tight text-dimmed tabular-nums" :class="payBar ? 'text-title' : 'text-amount'"><MoneyText :value="order.net" /></span>
              </div>
            </Teleport>
            <template v-if="preview && !cardsBlocked">
              <PaymentEditor v-model="payments" v-model:touched="paymentsTouched" counter :expected="expectedCash" :methods="paymentMethods" :initial-method="initialMethod" :reset-key="paymentResetKey" :issue="paymentIssue" :submitting="busy" />
              <Teleport defer :to="payBar ?? 'body'" :disabled="!payBar">
                <p v-if="unstaffed.length" class="text-sm text-pretty text-ink-orange" :class="payBar && 'basis-full'" data-testid="checkout-unstaffed">{{ unstaffed.join('、') }}未选员工，暂不能结账</p>
                <p v-if="checkoutError" role="alert" class="text-sm text-pretty text-error" :class="payBar && 'basis-full'" data-testid="checkout-error">结账失败，{{ checkoutError }}</p>
                <div class="flex gap-2" :class="payBar && 'ms-auto'">
                  <UButton size="lg" color="neutral" variant="ghost" :class="payBar ? 'min-h-12' : 'min-h-11'" :disabled="busy" @click="hold">挂起</UButton>
                  <UButton size="lg" block class="flex-1 tabular-nums" :class="payBar ? 'min-h-12' : 'min-h-11'" data-testid="checkout" :loading="busy" :disabled="previewLoading || actionSaving || orderLoading || busy || !!unstaffed.length || (!pricingMismatch && !!paymentIssue)" @click="checkout">{{ checkoutText }}</UButton>
                </div>
              </Teleport>
            </template>
          </div>
        </div>

        <!-- 这位顾客上次来做了什么、用的什么配方；左边已经写了的（named）不重复。窄的时候排在付款区后面，不把结账按钮挤下去。 -->
        <dl v-if="facts.length" class="min-w-0 text-base" data-testid="order-facts">
          <div v-for="fact in facts" :key="fact.label" class="grid grid-cols-[76px_minmax(0,1fr)_auto] items-baseline gap-x-4 border-b border-line py-3 last:border-0">
            <dt class="text-muted">{{ fact.label }}</dt>
            <dd class="text-pretty">{{ fact.value }}<small v-if="fact.note" class="block text-meta text-muted tabular-nums">{{ fact.note }}</small></dd>
            <dd v-if="fact.to"><UButton :to="fact.to" size="sm" color="neutral" variant="ghost">改配方</UButton></dd>
          </div>
        </dl>
      </div>
    </template>
  </section>

  <CardSellModal ref="sell" @saved="sellSaved" />

  <IdentifyCustomerModal ref="identify" @identified="onIdentified" />
  <FormModal v-model:open="addItemOpen" title="加项目" submit-label="添加" :loading="addItemSaving" @submit="saveAddItem">
    <UFormField label="项目">
      <!-- 项目多了下拉翻不到底：可以直接打字搜。 -->
      <USelectMenu
        v-model="addItemID"
        :items="itemOptions"
        value-key="value"
        class="w-full"
        aria-label="加项目"
        placeholder="选择项目"
        :search-input="{ placeholder: '项目名' }"
        @update:model-value="addItemStaff = {}"
      />
    </UFormField>
    <div v-if="positionsOf(addItemID).length" class="grid grid-cols-2 gap-4">
      <UFormField v-for="position in positionsOf(addItemID)" :key="position.slot" :label="positionLabel(position)" :required="position.required">
        <USelect v-model="addItemStaff[position.slot]" :items="staffItems" class="w-full" :aria-label="`加项目岗位${position.slot}员工`" placeholder="选择员工" />
      </UFormField>
    </div>
  </FormModal>

  <FormModal
    v-model:open="repriceOpen"
    title="改价"
    :description="repriceItem ? `${repriceItem.item_name}，${repriceItem.price_source === 'manual' ? '现价' : '原价'} ${yuan(repriceItem.price)}` : undefined"
    :submit-label="`改价为 ${yuan(repricePrice)}`"
    submit-class="tabular-nums"
    :loading="repriceSaving"
    @submit="saveReprice"
  >
    <UFormField label="新价格">
      <AmountField v-model="repricePrice" label="新价格" :presets="repricePresets" />
    </UFormField>
    <UFormField label="改价原因"><UInput v-model="repriceReason" aria-label="改价原因" placeholder="例如：上次染发掉色，补偿优惠" class="w-full" /></UFormField>
  </FormModal>

  <FormModal v-model:open="countOpen" title="次卡扣次" :description="`${countTarget?.item_name ?? ''}，次卡抵扣 ${countTarget ? previewLineNet(countTarget.id) : ''}`" submit-label="使用此卡" @submit="addCountPayment">
    <UFormField label="次卡">
      <USelect v-model="countCardID" :items="countCardOptions" class="w-full" aria-label="次卡" />
    </UFormField>
  </FormModal>
</template>
