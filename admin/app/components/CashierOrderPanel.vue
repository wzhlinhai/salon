<script setup lang="ts">
import type { components } from '~/utils/api'
import type { CustomerGlance } from '~/composables/useCustomerGlance'

// 收银「当前单」：顾客头、项目和做的人、加项目、改价、去掉、合并同日挂单、解除团购券，下面试算和结账。
// 选哪张单由页面调 select()；这里改了挂单（金额、项目）就发 changed，页面重读挂单列表。
type Order = components['schemas']['Order']
type OrderItem = components['schemas']['OrderItem']
type Item = components['schemas']['Item']
type CustomerCard = components['schemas']['Card']

interface PaymentRow { method: string, amount: string }
interface CountPayment { order_item_id: string, card_id: string, amount: string, item_name: string, card_name: string }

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
  mayChange: (permission: string, order: Order | null) => boolean
}>()
// orderId：选中的挂单，页面拿来高亮列表；busy：结账进行中，页面这时不让换单。
const orderId = defineModel<string>('orderId', { default: '' })
const busy = defineModel<boolean>('busy', { default: false })
const emit = defineEmits<{
  'changed': []
  'order-read': [order: Order]
  'coupons-changed': []
  'checked-out': [checkoutId: string | null | undefined]
  'open': []
}>()
const api = useApi()
const toast = useToast()
const { can } = useMe()
const canCollect = computed(() => can('payment.collect'))
const canGroupbuy = computed(() => can('groupbuy.redeem'))

const order = ref<Order | null>(null)
const orderLoading = ref(false)
const orderGuard = useRequestGuard()
const actionSaving = ref(false)
const actionGuard = useRequestGuard()
const canOrderEdit = computed(() => props.mayChange('order.edit', order.value))
const canReprice = computed(() => props.mayChange('order.reprice', order.value))
const itemOptions = computed(() => props.items.map(i => ({ label: `${i.name}（${i.price}）`, value: i.id })))

// 顾客头：头像字、名字，下一行性别、手机、储值卡余；选单时顺手取一眼顾客（没有 customer.view 就只有性别）。
const { load: loadGlance } = useCustomerGlance()
const glance = ref<CustomerGlance | null>(null)
const glanceGuard = useRequestGuard()
// 称呼和左栏一样从名册来（未识别顾客、未留姓名的顾客）；还没查清的先算认出了。
const identified = computed(() => !!order.value && props.identifiedCustomers[order.value.customer_id] !== false)
const headName = computed(() => order.value ? props.customerName(order.value.customer_id) : '')
// 只用这张单顾客的那份：换单后新顾客的还没取回来时，不拿上一位的配方和余额顶着。
const orderGlance = computed(() => order.value && glance.value?.customer.id === order.value.customer_id ? glance.value : null)
const headMeta = computed(() => {
  if (!order.value) return ''
  const g = orderGlance.value
  return [
    order.value.gender === 'male' ? '男客' : '女客',
    g?.customer.phone,
    g?.balance ? `储值卡余 ${yuan(money(g.balance))}` : ''
  ].filter(Boolean).join(' · ')
})

async function loadHead() {
  const target = order.value
  const current = glanceGuard.next()
  if (!target || props.identifiedCustomers[target.customer_id] === false) {
    glance.value = null
    return
  }
  if (glance.value?.customer.id === target.customer_id) return
  // 顾客头只是顺带看一眼，取不到（断网）就只写性别，不打断收银。
  const data = await loadGlance(target.customer_id).catch(() => null)
  if (current() && order.value?.customer_id === target.customer_id) glance.value = data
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

function positionLabel(position: components['schemas']['ItemPosition']) {
  return positionNames.value.get(position.position_id) ?? `岗位 ${position.slot}`
}

function clear() {
  orderGuard.invalidate()
  orderLoading.value = false
  orderId.value = ''
  order.value = null
  resetCheckout()
}

// 列表还没刷新时另一位同事可能已经结账。只接受仍在进行中的详情，不把旧列表当成未结账的证明。
function discardClosedOrder(data: Order) {
  if (data.status === 'open') return false
  clear()
  const status = { paid: '已结账', voided: '已撤单', merged: '已合并' }[data.status]
  toast.add({ title: `这张单${status}`, color: 'warning' })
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

async function select(target: Order) {
  if (busy.value) return
  const current = orderGuard.next()
  orderId.value = target.id
  order.value = null
  resetCheckout()
  orderLoading.value = true
  try {
    const { data, error } = await api.POST('/api/ops/get_order', { body: { id: target.id } })
    if (!current() || orderId.value !== target.id) return
    if (!data) {
      // 没读出来就不算选着这张单：右栏回到空白小票，顶栏不再另出一个「开单」，左栏那行也不再高亮。
      orderId.value = ''
      toast.add({ title: errorText(error), color: 'error' })
      return
    }
    if (discardClosedOrder(data)) return
    await acceptOpenOrder(data)
    if (!current() || orderId.value !== target.id) return
    await loadCards()
    if (!current()) return
    // 只有一张有余额的储值卡：默认按它计价（工单 #539），免得忘了选卡把该扣卡的单收成现金。几张卡时不替人选，旁边提示选一张。
    const only = cardItems.value.length === 1 ? cardItems.value[0] : undefined
    if (only) selectedCardID.value = only.value
    await previewCheckout()
  } finally {
    if (current()) orderLoading.value = false
  }
}

async function refresh() {
  const id = orderId.value
  if (!id) return
  const current = orderGuard.next()
  orderLoading.value = true
  try {
    const { data, error } = await api.POST('/api/ops/get_order', { body: { id } })
    if (!current() || orderId.value !== id) return
    if (!data) {
      toast.add({ title: errorText(error), color: 'error' })
      return
    }
    if (discardClosedOrder(data)) return
    await acceptOpenOrder(data)
    if (!current() || orderId.value !== id) return
    await previewCheckout()
  } finally {
    if (current()) orderLoading.value = false
  }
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
  const held = orderGuard.hold()
  const current = () => mine() && held()
  const { data } = await api.POST('/api/ops/get_order', { body: { id } })
  if (!current() || orderId.value !== id || !data || busy.value) return false
  if (discardClosedOrder(data)) return false
  if (JSON.stringify(data) === JSON.stringify(order.value)) return true
  // 员工动过收款：分开付、填了次卡抵扣，或者把默认的付款方式换成了别的（只点一下方式不算 touched）。
  const filled = paymentsTouched.value || countPayments.value.length > 0 || payments.value.some(p => p.method !== initialMethod.value)
  // 单变了：旧的试算和收款马上作废，免得新单配着旧试算被点了结账；收款这时就清了，这时就提示。
  invalidatePreview()
  if (filled) toast.add({ title: '这张单刚有改动，已重新计价，收款请重新填', color: 'warning' })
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
  if (!order.value || !addItemID.value) return
  const target = order.value
  await addItemForm.save(async (current) => {
    const { data, error } = await api.POST('/api/ops/add_order_item', {
      body: {
        order_id: target.id,
        item: {
          item_id: addItemID.value,
          staff: positionsOf(addItemID.value).filter(p => addItemStaff.value[p.slot]).map(p => ({ slot: p.slot, staff_id: addItemStaff.value[p.slot]! }))
        }
      }
    })
    if (!current()) return
    if (!data) {
      toast.add({ title: errorText(error), color: 'error' })
      return
    }
    addItemOpen.value = false
    await afterEdit(target.id)
  })
}

// 去掉点错了不用重新找项目、重新填人：提示里给「撤销」，按原来的项目和员工加回去，改过的价也照原价和原因改回。
async function removeItem(item: OrderItem) {
  const target = order.value
  if (!target || !canOrderEdit.value) return
  const current = actionGuard.next()
  actionSaving.value = true
  try {
    const { data, error } = await api.POST('/api/ops/remove_order_item', { body: { order_id: target.id, order_item_id: item.id } })
    if (!current()) return
    if (!data) {
      toast.add({ title: errorText(error), color: 'error' })
      return
    }
    toast.add({
      title: `已移除${item.item_name}`,
      color: 'neutral',
      // 带「撤销」的多留一会儿，默认 4 秒来不及点。
      duration: 8000,
      orientation: 'horizontal',
      actions: [{ label: '撤销', color: 'neutral', variant: 'link', onClick: () => void undoRemove(target.id, item) }]
    })
    await afterEdit(target.id)
  } finally {
    if (current()) actionSaving.value = false
  }
}

async function undoRemove(orderID: string, item: OrderItem) {
  if (actionSaving.value) return
  const current = actionGuard.next()
  actionSaving.value = true
  try {
    // 记下加回去之前已有的行，好认出新加的那一行去改价。
    const before = new Set(order.value?.id === orderID ? order.value.items.map(i => i.id) : [])
    const staff = item.positions.filter(p => p.staff_id).map(p => ({ slot: p.slot, staff_id: p.staff_id! }))
    const { data, error } = await api.POST('/api/ops/add_order_item', { body: { order_id: orderID, item: { item_id: item.item_id, staff } } })
    if (!data) {
      toast.add({ title: errorText(error), color: 'error' })
      return
    }
    if (item.price_source === 'manual') {
      const candidates = data.items.filter(i => !i.removed_at && i.item_id === item.item_id && !before.has(i.id))
      const added = candidates.length === 1 ? candidates[0] : undefined
      const repriced = added && item.reprice_reason && canReprice.value
        ? await api.POST('/api/ops/reprice_order_item', { body: { order_id: orderID, order_item_id: added.id, price: item.price, reason: item.reprice_reason } })
        : null
      if (!repriced?.data) {
        const why = repriced ? `：${errorText(repriced.error)}` : ''
        toast.add({ title: `${item.item_name}加回来了，按原价算，改过的价没改回${why}`, color: 'error' })
      }
    }
    await afterEdit(orderID)
  } finally {
    if (current()) actionSaving.value = false
  }
}

// 同一顾客、同一营业日、同为补录或同为普通单，且每张都能改的其他挂单可以并进当前单（merge_orders 的条件）。
const mergeableOrders = computed(() => {
  const target = order.value
  if (!target) return []
  return props.openOrders.filter(o => o.id !== target.id && o.customer_id === target.customer_id && o.business_date === target.business_date && o.backfill === target.backfill && props.mayChange('order.edit', o))
})

async function mergeOrders() {
  const target = order.value
  const merged = mergeableOrders.value.map(o => o.id)
  if (!target || !canOrderEdit.value || !merged.length) return
  const current = actionGuard.next()
  actionSaving.value = true
  try {
    const { data, error } = await api.POST('/api/ops/merge_orders', { body: { order_id: target.id, merged_order_ids: merged } })
    if (!current()) return
    if (!data) {
      toast.add({ title: errorText(error), color: 'error' })
      return
    }
    toast.add({ title: `已合并 ${merged.length} 张挂单`, color: 'success' })
    await afterEdit(target.id)
  } finally {
    if (current()) actionSaving.value = false
  }
}

async function changeStaff(item: OrderItem, slot: number, staffID: string) {
  const target = order.value
  if (!target || !canOrderEdit.value) return
  const current = actionGuard.next()
  actionSaving.value = true
  try {
    const staff = item.positions
      .map(p => ({ slot: p.slot, staff_id: p.slot === slot ? staffID : (p.staff_id ?? '') }))
      .filter(p => p.staff_id)
    const { data, error } = await api.POST('/api/ops/set_order_item_staff', {
      body: { order_id: target.id, order_item_id: item.id, staff }
    })
    if (!current()) return
    if (!data) {
      toast.add({ title: errorText(error), color: 'error' })
      return
    }
    // 已换单就不动新单；挂单列表不显示做的人，也不用通知刷新。
    if (orderId.value !== target.id) return
    invalidatePreview()
    await refresh()
    focusScan()
  } finally {
    if (current()) actionSaving.value = false
  }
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

// 改价快捷（样稿 20）：照现在的价打 9 折、8 折，抹掉个位的零头；四舍五入到元，和现价一样的不出。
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
  await repriceForm.save(async (current) => {
    const { data, error } = await api.POST('/api/ops/reprice_order_item', {
      body: { order_id: target.id, order_item_id: item.id, price: repricePrice.value, reason: repriceReason.value.trim() }
    })
    if (!current()) return
    if (!data) {
      toast.add({ title: errorText(error), color: 'error' })
      return
    }
    repriceOpen.value = false
    await afterEdit(target.id)
  })
}

async function unlinkCoupon(redemptionID: string) {
  const target = order.value
  if (!target || !canGroupbuy.value) return
  const current = actionGuard.next()
  actionSaving.value = true
  try {
    const { data, error } = await api.POST('/api/ops/unlink_coupon_order', { body: { redemption_id: redemptionID } })
    if (!current()) return
    if (!data) {
      toast.add({ title: errorText(error), color: 'error' })
      return
    }
    toast.add({ title: '已解除关联', color: 'success' })
    emit('coupons-changed')
    await afterEdit(target.id)
  } finally {
    if (current()) actionSaving.value = false
  }
}

// —— 结账 ——
const preview = ref<components['schemas']['PreviewCheckout'] | null>(null)
const previewLoading = ref(false)
const previewGuard = useRequestGuard()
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
const cardItems = computed(() => cards.value.filter(c => cents(c.principal) + cents(c.bonus) > 0).map(c => ({
  label: `${c.card_type_name}（余额 ${c.principal} + ${c.bonus}）`,
  value: c.id
})))
const paymentMethods = computed(() => [
  { label: '现金', value: 'cash' },
  { label: '银联', value: 'unionpay' },
  { label: '微信', value: 'wechat' },
  { label: '支付宝', value: 'alipay' },
  ...(can('customer.view') && cardItems.value.length && !cardCoversAll.value ? [{ label: '卡余额', value: 'card' }] : []),
  ...(order.value && props.identifiedCustomers[order.value.customer_id] ? [{ label: '挂账', value: 'debt' }] : [])
])
const groupbuyTotal = computed(() => (preview.value?.payments ?? []).filter(p => p.method === 'groupbuy').reduce((sum, p) => sum + cents(p.amount), 0))
const countTotal = computed(() => countPayments.value.reduce((sum, p) => sum + cents(p.amount), 0))
const expectedCash = computed(() => {
  if (!preview.value) return '0.00'
  return money(Math.max(0, cents(preview.value.net) - groupbuyTotal.value - countTotal.value))
})
// 收款默认方式：选着的计价卡余额够付要收的钱，默认卡余额，否则现金。只在收款区建起来时读一次，之后换卡不改已点的方式。
const initialMethod = computed(() => {
  const card = cards.value.find(c => c.id === selectedCardID.value)
  const due = cents(expectedCash.value)
  const usable = paymentMethods.value.some(m => m.value === 'card')
  return card && usable && due > 0 && cents(card.principal) + cents(card.bonus) >= due ? 'card' : 'cash'
})

function resetCheckout() {
  previewGuard.invalidate()
  cardCoversAll.value = false
  cardsGuard.invalidate()
  preview.value = null
  payments.value = []
  paymentsTouched.value = false
  paymentResetKey.value++
  countPayments.value = []
  selectedCardID.value = NONE
  cards.value = []
}

function invalidatePreview() {
  previewGuard.invalidate()
  cardCoversAll.value = false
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
  const { data } = await api.POST('/api/ops/list_customer_cards', { body: { customer_id: id } })
  if (!current() || order.value?.customer_id !== id) return
  cards.value = (data?.items ?? []).filter(c => c.status === 'active')
}

function countCardsFor(itemID: string) {
  const day = order.value?.business_date || props.businessDate
  return cards.value.filter(card => card.status === 'active'
    && (!card.expires_on || card.expires_on >= day)
    && card.items.some(item => item.item_id === itemID && item.paid_remaining + item.gift_remaining > 0))
}

function countPaymentFor(orderItemID: string) {
  return countPayments.value.find(payment => payment.order_item_id === orderItemID)
}

function previewLineNet(orderItemID: string) {
  const line = preview.value?.items.find(item => item.id === orderItemID && !item.removed_at)
  if (!line) return ''
  return money(Math.max(0, cents(line.price) - cents(line.discount)))
}

const countOpen = ref(false)
const countTarget = ref<OrderItem | null>(null)
const countCardID = ref(NONE)
const countCardOptions = computed(() => {
  const item = countTarget.value
  if (!item) return []
  return countCardsFor(item.item_id).map((card) => {
    const remaining = card.items.find(count => count.item_id === item.item_id)
    return { label: `${card.card_type_name}（剩 ${(remaining?.paid_remaining ?? 0) + (remaining?.gift_remaining ?? 0)} 次）`, value: card.id }
  })
})

function countBegin(item: OrderItem) {
  const matching = countCardsFor(item.item_id)
  if (!matching.length) return
  countTarget.value = item
  countCardID.value = matching[0]!.id
  countOpen.value = true
}

function addCountPayment() {
  const item = countTarget.value
  const card = cards.value.find(c => c.id === countCardID.value)
  if (!item || !card) return
  const amount = previewLineNet(item.id)
  if (!amount || cents(amount) <= 0) {
    toast.add({ title: '试算还没完成', color: 'error' })
    return
  }
  countPayments.value = [
    ...countPayments.value.filter(payment => payment.order_item_id !== item.id),
    { order_item_id: item.id, card_id: card.id, amount, item_name: item.item_name, card_name: card.card_type_name }
  ]
  countOpen.value = false
  countTarget.value = null
}

function removeCountPayment(orderItemID: string) {
  cardCoversAll.value = false
  countPayments.value = countPayments.value.filter(payment => payment.order_item_id !== orderItemID)
}

// 次卡抵扣按试算回来的每行折后价重算；行没了或折后为 0 的去掉。
function repriceCountPayments(data: components['schemas']['PreviewCheckout']) {
  countPayments.value = countPayments.value.flatMap((payment) => {
    const line = data.items.find(item => item.id === payment.order_item_id && !item.removed_at)
    if (!line) return []
    const amount = money(Math.max(0, cents(line.price) - cents(line.discount)))
    if (cents(amount) === 0) return []
    return [{ ...payment, amount }]
  })
}

async function previewCheckout() {
  const target = order.value
  if (!target || !canCollect.value) return
  const current = previewGuard.next()
  previewLoading.value = true
  cardCoversAll.value = false
  try {
    const { data, error } = await api.POST('/api/ops/preview_checkout', {
      body: { order_id: target.id, card_id: selectedCardID.value === NONE ? undefined : selectedCardID.value }
    })
    if (!current()) return
    if (!data) {
      toast.add({ title: errorText(error), color: 'error' })
      return
    }
    preview.value = data
    paymentsTouched.value = false
    payments.value = []
    paymentResetKey.value++
    repriceCountPayments(data)
  } finally {
    if (current()) previewLoading.value = false
  }
}

// 后端只在有卡余额付款时按计价卡打折（第一笔卡余额付款定计价卡）：选了计价卡却改用微信、现金付，
// 或次卡、团购按卡价已经抵完、没有卡余额付款，都该按原价算。试算按哪张卡算的和眼下的收款对不上时，按收款重新试算一次。
// 只换价钱，不动已经点好的付款方式：没分开付的按新待收收全额，分开付填过金额的留着，收款区会写还差多少。
// 待收大于 0 却还没有收款行，是刚试算完、收款区还没填上默认方式的一瞬间，不算对不上。
const usesCardBalance = computed(() => payments.value.some(p => p.method === 'card'))
const pricingCardID = computed(() => usesCardBalance.value && !cardCoversAll.value ? selectedCardID.value : null)
const pricingMismatch = computed(() => !!preview.value && selectedCardID.value !== NONE
  && (payments.value.length > 0 || cents(expectedCash.value) === 0)
  && (preview.value.pricing_card_id ?? null) !== pricingCardID.value)

watch([preview, countTotal], () => {
  if (preview.value?.pricing_card_id && cents(expectedCash.value) === 0) cardCoversAll.value = true
})

async function repriceForPayments() {
  const target = order.value
  if (!target || !canCollect.value || !pricingMismatch.value) return
  const current = previewGuard.next()
  previewLoading.value = true
  try {
    const { data, error } = await api.POST('/api/ops/preview_checkout', {
      body: { order_id: target.id, card_id: pricingCardID.value ?? undefined }
    })
    if (!current()) return
    if (!data) {
      toast.add({ title: errorText(error), color: 'error' })
      return
    }
    preview.value = data
    repriceCountPayments(data)
  } finally {
    if (current()) previewLoading.value = false
  }
}

watch(pricingMismatch, (mismatch) => {
  if (mismatch) void repriceForPayments()
})

// 提交校验和付款区的提示用同一个结果。计价未更新时保留点击结账重新试算的入口。
const paymentIssue = computed(() => {
  if (pricingMismatch.value) return '计价未更新，点结账重新试算'
  if (usesCardBalance.value && !selectedCard.value) return '卡余额支付请先选择计价卡'
  return paymentAmountIssue(payments.value, expectedCash.value)
})

async function checkout() {
  if (busy.value || !canCollect.value) return
  const target = order.value
  if (!target || !preview.value) return
  // 价钱和收款方式对不上：平时监听已经在重新试算、结账按钮也灰着；走到这里多半是上次重新试算失败了，再算一次，这次不结。
  if (pricingMismatch.value) {
    toast.add({ title: '按收款方式重新计价，算好后再结账', color: 'warning' })
    if (!previewLoading.value) void repriceForPayments()
    return
  }
  if (paymentIssue.value) return
  const cashPayments: components['schemas']['PaymentInput'][] = payments.value.map(p => p.method === 'card'
    ? { method: 'card' as const, card_id: selectedCardID.value, amount: p.amount }
    : { method: p.method as components['schemas']['PaymentInput']['method'], amount: p.amount })
  const countInputs: components['schemas']['PaymentInput'][] = countPayments.value.map(payment => ({
    method: 'count', card_id: payment.card_id, order_item_id: payment.order_item_id, amount: payment.amount
  }))
  // 结好后的提示条要写的：谁、收了多少；认出的顾客带一步「记配方」去档案（样稿 19）。
  const doneName = headName.value
  const doneTotal = preview.value.net
  const doneCustomer = identified.value && can('customer.view') ? target.customer_id : ''
  // 「记配方」直接打开这张单第一个服务项目的录入处；只买了卖品的单没有配方可记。
  const doneService = target.items.find(item => item.item_kind === 'service' && !item.removed_at)?.id
  const current = orderGuard.hold()
  busy.value = true
  try {
    const { data, error } = await api.POST('/api/ops/checkout_orders', {
      body: { orders: [{ order_id: target.id, payments: [...countInputs, ...cashPayments] }] }
    })
    if (!current() || orderId.value !== target.id) return
    if (!data) {
      toast.add({ title: errorText(error), color: 'error' })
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
  <!-- 当前单照样稿 02 排成一张账：顾客头、项目一行一个、虚线分开，应收用宋体大字，付款方式一排按钮，结账整条。站着点的付款区控件 44 高。 -->
  <section data-testid="selected-order" class="max-w-120">
    <ListSkeleton v-if="orderLoading && !order" :rows="3" />
    <!-- 没选单时右栏是一张空白小票，正中一个大「开单」：收银台空着时主角就是开下一张单。顶栏这时不放「开单」，一页只一个。 -->
    <div v-else-if="!order" class="rounded-card bg-side/60 p-4" data-testid="blank-receipt">
      <div class="receipt-drop">
        <div class="receipt flex min-h-80 flex-col items-center justify-center gap-4 text-center">
          <UButton size="lg" @click="emit('open')">开单</UButton>
          <p v-if="openOrders.length || canGroupbuy" class="text-meta text-muted">{{ openOrders.length ? '或选择一张进行中的订单' : '带团购券的，先在上面扫券' }}</p>
        </div>
      </div>
    </div>
    <template v-else>
      <!-- 当前单是一张拿在手里的小票（样稿系统页「小票」）：白纸、上边圆角、底边一排齿孔；齿孔用遮罩挖，阴影就放在外层用 drop-shadow 跟着齿形走。 -->
      <div class="receipt-drop">
        <div class="receipt" data-testid="order-receipt">
          <header class="flex items-center gap-4 border-b border-dashed border-accented pb-5">
            <PersonAvatar :name="identified ? headName : '未'" size="lg" />
            <div class="min-w-0 flex-1">
              <h2 tabindex="-1" class="flex scroll-mt-4 flex-wrap items-center gap-2 text-figure font-semibold">
                <span class="truncate">{{ headName }}</span>
                <span v-if="order.designated" class="tag bg-tag-gray text-xs font-normal">指定</span>
                <span v-if="order.backfill" data-testid="selected-backfill" class="tag bg-tag-yellow text-xs font-normal">补录 {{ order.business_date }}</span>
              </h2>
              <p class="mt-0.5 truncate text-meta text-muted tabular-nums">{{ headMeta }}</p>
            </div>
          </header>

          <div v-if="canOrderEdit && mergeableOrders.length" class="mt-4 flex items-center gap-2 rounded-md bg-notice px-3 py-2 text-sm" role="status" data-testid="merge-hint">
            <span>还有 {{ mergeableOrders.length }} 张同日挂单 {{ yuan(money(mergeableOrders.reduce((sum, o) => sum + cents(o.receivable), 0))) }}，可以并成一张</span>
            <UButton size="sm" color="neutral" variant="outline" class="ms-auto shrink-0" :loading="actionSaving" :disabled="busy" @click="mergeOrders">合并到这张</UButton>
          </div>

          <div class="border-b border-dashed border-accented py-3">
            <div
              v-for="item in order.items.filter(i => !i.removed_at)"
              :key="item.id"
              class="group/row py-1 text-sm"
              :data-order-item="item.item_name"
            >
              <div class="flex flex-wrap items-center gap-x-2 gap-y-1">
                <span>{{ item.item_name }}</span>
                <span v-if="item.price_source === 'manual'" class="text-meta text-ink-orange">改价</span>
                <template v-for="position in [...item.positions].sort((a, b) => a.slot - b.slot)" :key="position.slot">
                  <USelect
                    v-if="canOrderEdit"
                    :model-value="position.staff_id ?? NONE"
                    :items="[{ label: '未填', value: NONE }, ...staffItems]"
                    size="sm"
                    class="text-muted"
                    :aria-label="`${item.item_name} 岗位${position.slot}员工`"
                    @update:model-value="value => changeStaff(item, position.slot, String(value === NONE ? '' : value))"
                  />
                  <span v-else class="text-muted">{{ staffName(position.staff_id) }}</span>
                  <!-- 必填只在还没填人时提醒，填上了就不占位置。 -->
                  <span v-if="position.required && !position.staff_id" class="tag bg-tag-yellow">必填</span>
                </template>
                <!-- 用次卡、改价、去掉跟在同一行，改价和去掉悬停才出来；不另起一行，免得每个项目下面空一截。 -->
                <template v-if="canCollect">
                  <template v-if="countPaymentFor(item.id)">
                    <span class="tag bg-tag-gray">已用次卡 {{ countPaymentFor(item.id)?.card_name }}</span>
                    <UButton size="sm" color="neutral" variant="ghost" @click="removeCountPayment(item.id)">取消用次卡</UButton>
                  </template>
                  <UButton v-else-if="countCardsFor(item.item_id).length" size="sm" color="neutral" variant="outline" :disabled="!preview || busy" @click="countBegin(item)">用次卡</UButton>
                </template>
                <span class="ms-auto flex items-center gap-1">
                  <span v-if="canReprice || canOrderEdit" class="flex gap-1 opacity-0 group-hover/row:opacity-100 focus-within:opacity-100 any-pointer-coarse:opacity-100">
                    <UButton v-if="canReprice" size="sm" color="neutral" variant="ghost" @click="repriceBegin(item)">改价</UButton>
                    <UButton v-if="canOrderEdit" size="sm" color="error" variant="ghost" :loading="actionSaving" @click="removeItem(item)">移除</UButton>
                  </span>
                  <span class="w-14 text-right tabular-nums">{{ yuan(item.price) }}</span>
                </span>
              </div>
            </div>
            <UButton v-if="canOrderEdit" size="sm" color="neutral" variant="ghost" class="-ms-2 mt-1 text-muted hover:text-default" @click="addItemBegin">加项目</UButton>
          </div>

          <div v-if="canGroupbuy && order.groupbuy.length" class="border-b border-dashed border-accented py-3" data-testid="order-groupbuy">
            <p class="mb-1 text-meta text-muted">关联团购券</p>
            <div v-for="coupon in order.groupbuy" :key="coupon.redemption_id" class="flex flex-wrap items-center gap-x-3 gap-y-1 py-1 text-sm">
              <span>{{ coupon.deal_name }}</span>
              <span class="tag bg-tag-gray">{{ platformLabel(coupon.platform) }}</span>
              <span class="text-meta text-muted tabular-nums">购买价 {{ coupon.purchase_price }} · 门店标价 {{ coupon.store_price }}</span>
              <UButton size="sm" color="error" variant="ghost" class="ms-auto" :loading="actionSaving" @click="unlinkCoupon(coupon.redemption_id)">解除关联</UButton>
            </div>
          </div>

          <p v-if="!canCollect" class="pt-3 text-meta text-muted tabular-nums">应收 {{ yuanFixed(order.receivable) }} · 未结账</p>

          <div v-else class="space-y-3 pt-3">
            <div class="flex flex-wrap items-center gap-2 text-sm">
              <span class="text-muted">计价卡</span>
              <USelect v-model="selectedCardID" :items="[{ label: '不使用卡', value: NONE }, ...cardItems]" size="sm" class="min-w-0" aria-label="计价卡" @update:model-value="() => previewCheckout()" />
              <span v-if="selectedCardID === NONE && cardItems.length > 1" class="text-meta text-muted" data-testid="pick-card-hint">有 {{ cardItems.length }} 张卡，选一张计价</span>
              <span v-else-if="preview && selectedCardID !== NONE && !preview.pricing_card_id" class="text-meta text-muted" data-testid="card-price-hint">{{ cardCoversAll ? '卡价下已经抵完，按原价收' : '不用卡余额付，按原价收' }}</span>
              <span v-if="balanceShort" class="text-meta text-ink-orange" data-testid="card-short">余额不够</span>
              <UButton v-if="canSell" size="sm" color="neutral" variant="outline" :disabled="busy" data-testid="cashier-sell-card" @click="sellBegin">{{ rechargeCard ? '充值' : '办卡' }}</UButton>
              <span v-if="previewLoading" class="text-meta text-muted">试算中…</span>
              <span v-if="preview && discountTotal" class="ms-auto text-muted tabular-nums">−{{ yuanFixed(discountTotal / 100) }}</span>
            </div>
            <template v-if="preview">
              <div v-if="groupbuyTotal" class="flex justify-between text-sm text-muted tabular-nums"><span>团购抵扣</span><span>−{{ yuanFixed(groupbuyTotal / 100) }}</span></div>
              <div v-if="countTotal" class="flex justify-between text-sm text-muted tabular-nums"><span>次卡抵扣</span><span>−{{ yuanFixed(countTotal / 100) }}</span></div>
              <div v-if="countPayments.length" class="space-y-1" data-testid="count-payments">
                <div v-for="payment in countPayments" :key="payment.order_item_id" class="flex items-center justify-between gap-2 text-meta text-muted">
                  <span>次卡 {{ payment.card_name }} · {{ payment.item_name }} · {{ payment.amount }}</span>
                  <UButton size="xs" color="neutral" variant="ghost" @click="removeCountPayment(payment.order_item_id)">取消</UButton>
                </div>
              </div>
            </template>
            <p v-if="preview && (discountTotal || groupbuyTotal || countTotal)" class="text-meta text-muted tabular-nums">原价 {{ yuanFixed(order.receivable) }} · 折后 {{ yuanFixed(preview.net) }}</p>
            <div class="flex items-baseline justify-between pt-2">
              <span class="text-sm">待收</span>
              <!-- 试算回来之前写单上的实收（灰），回来后才是要收的钱（cash-expected）。 -->
              <span v-if="preview" class="font-serif text-title font-semibold tabular-nums">¥<span data-testid="cash-expected">{{ expectedCash }}</span></span>
              <span v-else class="font-serif text-title font-semibold text-dimmed tabular-nums">{{ yuanFixed(order.net) }}</span>
            </div>
            <template v-if="preview">
              <p v-if="groupbuyTotal" class="text-meta text-muted">团购支付由系统按关联的团购券生成，不需要在这里填写。</p>
              <PaymentEditor v-model="payments" v-model:touched="paymentsTouched" counter :expected="expectedCash" :methods="paymentMethods" :initial-method="initialMethod" :reset-key="paymentResetKey" :issue="paymentIssue" :submitting="busy" />
              <div class="flex gap-2">
                <UButton size="lg" color="neutral" variant="outline" :disabled="busy" @click="hold">挂起</UButton>
                <UButton size="lg" block class="flex-1 tabular-nums" data-testid="checkout" :loading="busy" :disabled="previewLoading || actionSaving || orderLoading || busy || (!pricingMismatch && !!paymentIssue)" @click="checkout">结账 {{ yuanFixed(expectedCash) }}</UButton>
              </div>
            </template>
          </div>
        </div>
      </div>

      <p v-if="orderGlance?.formula" class="mt-8 text-meta text-muted" data-testid="order-formula">
        配方记在顾客档案里：{{ orderGlance.formula.formula }}（{{ monthDay(orderGlance.formula.date) }} {{ orderGlance.formula.item }}）。
        <NuxtLink :to="`/customers/${order.customer_id}?record=${orderGlance.formula.orderItemID}`" class="tap-area inline-flex items-center text-default underline underline-offset-4 hover:no-underline">改配方</NuxtLink>
      </p>
    </template>
  </section>

  <CardSellModal ref="sell" @saved="sellSaved" />

  <UModal v-model:open="addItemOpen" title="加项目">
    <template #body>
      <div class="space-y-5">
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
      </div>
    </template>
    <template #footer>
      <ModalActions @cancel="addItemOpen = false">
        <UButton :loading="addItemSaving" @click="saveAddItem">添加</UButton>
      </ModalActions>
    </template>
  </UModal>

  <UModal v-model:open="repriceOpen" title="改价" :description="repriceItem ? `${repriceItem.item_name} · ${repriceItem.price_source === 'manual' ? '现价' : '原价'} ${yuan(repriceItem.price)}` : undefined">
    <template #body>
      <div class="space-y-5">
        <UFormField label="新价格">
          <AmountField v-model="repricePrice" label="新价格" :presets="repricePresets" />
        </UFormField>
        <UFormField label="改价原因"><UInput v-model="repriceReason" aria-label="改价原因" placeholder="比如：老顾客，上次颜色掉得快" class="w-full" /></UFormField>
      </div>
    </template>
    <template #footer>
      <ModalActions @cancel="repriceOpen = false">
        <UButton :loading="repriceSaving" class="tabular-nums" @click="saveReprice">改价为 {{ yuan(repricePrice) }}</UButton>
      </ModalActions>
    </template>
  </UModal>

  <UModal v-model:open="countOpen" title="用次卡" :description="`${countTarget?.item_name ?? ''} · 次卡抵扣 ${countTarget ? previewLineNet(countTarget.id) : ''}`">
    <template #body>
      <div class="space-y-5">
        <UFormField label="次卡">
          <USelect v-model="countCardID" :items="countCardOptions" class="w-full" aria-label="次卡" />
        </UFormField>
      </div>
    </template>
    <template #footer>
      <ModalActions @cancel="countOpen = false">
        <UButton @click="addCountPayment">用这张卡</UButton>
      </ModalActions>
    </template>
  </UModal>
</template>
