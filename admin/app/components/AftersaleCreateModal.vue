<script setup lang="ts">
import type { components } from '~/utils/api'

// 办售后（DESIGN.md 新建、短表单；样稿 18）：挑原单 → 选修补、重做还是退款 → 写原因；退款再一行一种方式填退多少。
// 挑好的原单收成一条灰底条（头像、顾客、项目、怎么付的），右边「换一单」再回到挑单。
// 提交后是待审批，批准了才真的退钱；可退金额、卡本金能退多少取 get_order_refundable，和后端校验同一个数。
type Schema = components['schemas']
type Aftersale = Schema['Aftersale']
type Order = Schema['Order']
type Method = Schema['RefundLine']['method']
type Line = { _key: number, method: Method, card_id: string, amount: string }
let nextLineKey = 1

const props = defineProps<{
  businessDate: string
  windowDays: number
  initialOrderId: string
  customerName: (id: string) => string
  resolveNames: (ids: string[]) => Promise<void>
}>()
const open = defineModel<boolean>('open', { required: true })
const emit = defineEmits<{ created: [row: Aftersale] }>()
const api = useApi()
const toast = useToast()
const form = useModalForm()
const { open: formOpen, saving } = form

const NONE = '__none__'
const date = ref('')
const orders = ref<Order[]>([])
const staffNames = shallowRef(new Map<string, string>())
const ordersLoading = ref(false)
const ordersGuard = useRequestGuard()
const orderID = ref(NONE)
// 从别处带进来的那一单（?order=）：当天超过 100 单时不一定在列表里，单独留着好显示灰条。
const pinned = ref<Order>()
const refundable = ref<Schema['OrderRefundable']>()
const refundableGuard = useRequestGuard()
const type = ref<Aftersale['type']>('repair')
const reason = ref('')
const lines = ref<Line[]>([])

const minDate = computed(() => addDays(props.businessDate, -props.windowDays))

// 同名、未识别顾客可能点了同一个项目。选单和选中后都跟小票核对前八位，查询、提交仍用完整 ID。
function orderIdentity(order: Order) {
  const ids = order.items.filter(i => !i.removed_at).flatMap(i => i.positions.map(p => p.staff_id))
  const staff = [...new Set(ids)].map(id => id && staffNames.value.get(id)).filter(Boolean)
  return [
    `单号 ${order.id.slice(0, 8)}`,
    Number.isFinite(Date.parse(order.opened_at)) ? `${formatStamp(order.opened_at)} 开单` : '',
    staff.join('、')
  ].filter(Boolean).join(' · ')
}

const orderItems = computed(() => [
  { label: ordersLoading.value ? '加载中…' : (orders.value.length ? '选择原单' : '当日没有已结账订单'), value: NONE, detail: '' },
  ...orders.value.map(o => ({
    label: `${props.customerName(o.customer_id)} · ${orderItemNames(o)} · 应收 ${yuan(o.receivable)}`,
    detail: orderIdentity(o),
    value: o.id
  }))
])
const typeItems = (Object.keys(aftersaleTypeLabels) as Aftersale['type'][]).map(value => ({ value, label: aftersaleTypeLabels[value] }))
const refund = computed(() => isRefundType(type.value))
const cards = computed(() => (refundable.value?.cards ?? []).filter(c => cents(c.remaining) > 0))
const methodItems = computed(() => (Object.keys(refundMethodLabels) as Method[])
  .filter(m => m !== 'card_principal' || cards.value.length)
  .map(value => ({ value, label: refundMethodLabels[value] })))
const cardItems = computed(() => cards.value.map(c => ({ value: c.card_id, label: `${c.card_type_name} · 可退本金 ${yuan(c.remaining)}` })))
const picked = computed(() => orders.value.find(o => o.id === orderID.value) ?? (pinned.value?.id === orderID.value ? pinned.value : undefined))
const total = computed(() => lines.value.reduce((sum, l) => sum + cents(l.amount), 0))
const limit = computed(() => cents(refundable.value?.refundable ?? '0'))

// 按钮栏左边一句：退款时写可退多少，超了或全额退款没对上时说差在哪、标红；合计写在「取消」前面（样稿 18）。
const status = computed(() => {
  if (!refund.value || !refundable.value) return { text: '', tone: '' }
  const can = `可退 ${yuan(refundable.value.refundable)}`
  if (total.value > limit.value) return { text: `${can}，多填了 ${yuan(money(total.value - limit.value))}`, tone: 'text-ink-red' }
  if (type.value === 'full_refund' && total.value !== limit.value) return { text: `${can}，全额退款还差 ${yuan(money(limit.value - total.value))}`, tone: 'text-ink-red' }
  return { text: can, tone: 'text-muted' }
})

const blocked = computed(() => {
  if (!picked.value || picked.value.business_date !== date.value || !refundable.value) return '先选原单'
  if (!refundable.value.within_window) return `已过售后期限（到 ${shortDate(refundable.value.window_ends_on)}）`
  if (!reason.value.trim()) return '请填写原因'
  if (refund.value) {
    if (!limit.value) return '该订单无可退金额'
    if (!lines.value.length || lines.value.some(l => cents(l.amount) <= 0 || (l.method === 'card_principal' && !l.card_id))) return '请完整填写每笔退款'
    if (total.value > limit.value) return '退款金额超过可退金额'
    if (type.value === 'full_refund' && total.value !== limit.value) return '全额退款要正好退完可退的钱'
  }
  return ''
})

async function loadOrders(day: string) {
  const current = ordersGuard.next()
  orders.value = []
  if (!day) {
    ordersLoading.value = false
    return
  }
  ordersLoading.value = true
  try {
    const [{ data, error }, staff] = await Promise.all([
      api.POST('/api/ops/list_orders', { body: { business_date: day, status: 'paid', limit: 100 } }),
      api.POST('/api/ops/list_staff_options', { body: {} })
    ])
    if (!current()) return
    staffNames.value = new Map(staff.data?.staff.map(s => [s.id, s.name]))
    if (!data) {
      toast.add({ title: errorText(error), color: 'error' })
      return
    }
    const ids = data.items.map(o => o.customer_id)
    if (pinned.value?.business_date === day) ids.push(pinned.value.customer_id)
    await props.resolveNames(ids)
    if (!current()) return
    orders.value = data.items
  } finally {
    if (current()) ordersLoading.value = false
  }
}

async function loadRefundable(id: string) {
  const current = refundableGuard.next()
  refundable.value = undefined
  if (id === NONE) return
  const { data, error } = await api.POST('/api/ops/get_order_refundable', { body: { order_id: id } })
  if (!current()) return
  if (!data) {
    toast.add({ title: errorText(error), color: 'error' })
    return
  }
  refundable.value = data
  fillLines()
}

// 换成退款时先替店长填一份：每张付过本金的卡退回剩下的本金，其余退现金；全额退款加起来正好是可退金额。
function fillLines() {
  if (!refund.value || !refundable.value) {
    lines.value = []
    return
  }
  const cardLines: Line[] = cards.value.map(c => ({ _key: nextLineKey++, method: 'card_principal' as const, card_id: c.card_id, amount: c.remaining }))
  const rest = limit.value - cardLines.reduce((sum, l) => sum + cents(l.amount), 0)
  const next: Line[] = type.value === 'full_refund' ? cardLines : []
  if (type.value === 'partial_refund' || rest > 0) next.push({ _key: nextLineKey++, method: 'cash', card_id: '', amount: type.value === 'full_refund' ? money(rest) : '' })
  lines.value = next
}

function addLine() {
  lines.value.push({ _key: nextLineKey++, method: 'cash', card_id: '', amount: '' })
}

// 换营业日：同一天再选一次时值没变、监听不触发，这里直接读一遍。
function setDate(day: string) {
  if (date.value === day) void loadOrders(day)
  else date.value = day
}

function changeOrder() {
  orderID.value = NONE
}

function pickMethod(line: Line, method: Method) {
  line.method = method
  line.card_id = method === 'card_principal' ? (cards.value[0]?.card_id ?? '') : ''
}

watch(date, (day) => {
  if (!formOpen.value) return
  if (orderID.value !== NONE && orders.value.every(o => o.id !== orderID.value || o.business_date !== day)) orderID.value = NONE
  void loadOrders(day)
})
watch(orderID, id => void loadRefundable(id))
watch(type, fillLines)

// 弹窗开关由父页面控制；关掉时让这一次打开里的请求全部作废（useModalForm 的 open 跟着关）。
watch(open, async (value) => {
  if (!value) {
    formOpen.value = false
    ordersGuard.invalidate()
    refundableGuard.invalidate()
    return
  }
  form.begin(() => {
    orders.value = []
    staffNames.value = new Map()
    pinned.value = undefined
    orderID.value = NONE
    refundable.value = undefined
    type.value = 'repair'
    reason.value = ''
    lines.value = []
  })
  if (!props.initialOrderId) {
    setDate(props.businessDate)
    return
  }
  // 从别处带着原单进来（?order=）：先读那一单，定下营业日再选中它。
  await form.load(async (current) => {
    const { data, error } = await api.POST('/api/ops/get_order', { body: { id: props.initialOrderId } })
    if (!current()) return
    if (!data) {
      toast.add({ title: errorText(error), color: 'error' })
      setDate(props.businessDate)
      return
    }
    pinned.value = data
    setDate(data.business_date)
    await nextTick()
    orderID.value = data.id
  })
}, { immediate: true })

async function save() {
  if (blocked.value) return
  await form.save(async (current) => {
    const body: Schema['CreateAftersaleInput'] = { order_id: orderID.value, type: type.value, reason: reason.value.trim() }
    if (refund.value) body.refund_lines = lines.value.map(l => ({ method: l.method, amount: money(cents(l.amount)), ...(l.method === 'card_principal' ? { card_id: l.card_id } : {}) }))
    const { data, error } = await api.POST('/api/ops/create_aftersale', { body })
    if (!current()) return
    if (!data) {
      toast.add({ title: errorText(error), color: 'error' })
      return
    }
    open.value = false
    toast.add({ title: '售后单已提交，等审批', color: 'success' })
    emit('created', data)
  })
}
</script>

<template>
  <UModal
    v-model:open="open"
    title="新建售后单"
    description="提交后等审批，批准了才退钱。"
    :ui="{ content: 'sm:max-w-[600px]' }"
  >
    <template #body>
      <div class="space-y-5" data-testid="aftersale-form">
        <div v-if="picked" class="flex items-center gap-3 rounded-card bg-elevated px-3 py-2" data-testid="aftersale-order-strip">
          <PersonAvatar :name="customerName(picked.customer_id)" />
          <div class="min-w-0 flex-1 wrap-anywhere">
            <p class="text-sm">
              <span class="font-semibold">{{ customerName(picked.customer_id) }}</span>
              <span class="text-muted tabular-nums"> · {{ shortDate(picked.business_date) }} · 应收 {{ yuan(picked.receivable) }}</span>
            </p>
            <p class="text-meta text-muted tabular-nums">{{ orderIdentity(picked) }}</p>
            <p class="text-meta text-muted tabular-nums">{{ orderItemNames(picked) }} · {{ picked.payments.map(p => `${orderPaymentLabels[p.method] ?? p.method} ${yuan(p.amount)}`).join(' · ') }}</p>
          </div>
          <UButton color="neutral" variant="ghost" size="sm" class="text-muted hover:text-default" data-testid="aftersale-change-order" @click="changeOrder">更换原单</UButton>
        </div>
        <div v-else class="grid gap-4 sm:grid-cols-[10rem_minmax(0,1fr)]">
          <UFormField label="原单营业日"><DateInput v-model="date" :min="minDate" :max="businessDate" class="w-full" aria-label="原单营业日" /></UFormField>
          <UFormField label="原单">
            <USelect v-model="orderID" :items="orderItems" :disabled="ordersLoading || !date" class="w-full" aria-label="原单" data-testid="aftersale-order" :ui="{ itemLabel: 'whitespace-normal wrap-anywhere' }">
              <template #item-label="{ item }">
                {{ item.label }}
                <span v-if="item.detail" class="block text-meta text-muted tabular-nums">{{ item.detail }}</span>
              </template>
            </USelect>
          </UFormField>
        </div>
        <p v-if="refundable && !refundable.within_window" class="text-sm text-ink-red" data-testid="aftersale-expired">
          这单的售后期限到 {{ shortDate(refundable.window_ends_on) }}，已经过了。
        </p>
        <p v-else-if="refundable && refundable.pending_count" class="text-meta text-muted">这单已有 {{ refundable.pending_count }} 张售后单在等审批。</p>
        <UFormField label="处理方式">
          <MethodPicker v-model="type" :items="typeItems" label="售后类型" />
        </UFormField>
        <UFormField label="原因">
          <UTextarea v-model="reason" :maxlength="200" :rows="2" placeholder="比如：烫后卷度不满意" class="w-full" aria-label="原因" data-testid="aftersale-reason" />
        </UFormField>
        <FieldGroup v-if="refund" label="退款方式">
          <div v-for="(line, i) in lines" :key="line._key" class="flex items-center gap-2" data-testid="refund-line">
            <USelect :model-value="line.method" :items="methodItems" class="w-32" aria-label="退款方式" @update:model-value="pickMethod(line, $event as Method)" />
            <USelect v-if="line.method === 'card_principal'" v-model="line.card_id" :items="cardItems" class="min-w-0 flex-1" aria-label="退款至卡" />
            <UInput v-model="line.amount" inputmode="decimal" placeholder="金额" class="w-32" :class="line.method === 'card_principal' ? '' : 'ms-auto'" aria-label="退款金额" />
            <UButton color="error" variant="ghost" icon="i-lucide-x" :aria-label="`去掉第 ${i + 1} 笔`" @click="lines.splice(i, 1)" />
          </div>
          <UButton color="neutral" variant="ghost" class="-ms-2 self-start text-muted hover:text-default" @click="addLine">添加一笔</UButton>
        </FieldGroup>
      </div>
    </template>
    <template #footer>
      <ModalActions @cancel="open = false">
        <template #leading>
          <span class="text-meta tabular-nums" :class="status.tone" data-testid="refund-status">{{ status.text }}</span>
        </template>
        <template v-if="refund && refundable" #before>
          <span class="me-2 font-semibold tabular-nums" data-testid="refund-total">退 {{ yuan(money(total)) }}</span>
        </template>
        <UButton :loading="saving" :disabled="!!blocked" :title="blocked || undefined" data-testid="aftersale-submit" @click="save">提交审批</UButton>
      </ModalActions>
    </template>
  </UModal>
</template>
