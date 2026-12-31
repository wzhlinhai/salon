<script setup lang="ts">
import type { components } from '~/utils/api'

// 已结、已撤的单一行一张，点开在原位看项目、怎么付的，收款记录、更换服务人员、撤单、售后都在里面；
// 能不能改直接读后端在单据列表里算好的 actions，改完通知页面重读。
type Order = components['schemas']['Order']
type OrderItem = components['schemas']['OrderItem']
const props = defineProps<{
  orders: Order[]
  customerName: (id: string) => string
  staffItems: { label: string, value: string }[]
  staffName: (id: string | null | undefined) => string
  // 售后期限内最早的营业日；不给就不出现「售后」。
  aftersaleSince?: string
}>()
const emit = defineEmits<{ voided: [order: Order], changed: [], aftersale: [order: Order] }>()
const api = useApi()
const toast = useToast()
const { can } = useMe()
// 撤单授权窗口没开时 void_order 的拒绝原因，见 backend/internal/orders/void.go。
const NEEDS_PASSWORD = '请先输入登录密码开启撤单授权窗口'

const opened = ref('')

function staffNames(order: Order) {
  return [...new Set(activeItems(order).flatMap(i => i.positions.map(p => p.staff_id)).filter((id): id is string => !!id))].map(id => props.staffName(id)).join('、')
}

function paymentText(order: Order) {
  return order.payments.map(p => `${paymentLabel(p.method)} ${yuan(p.amount)}`).join('，')
}

const canAftersale = (order: Order) => can('aftersales.manage') && order.status === 'paid' && !!props.aftersaleSince && order.business_date >= props.aftersaleSince

function itemNames(order: Order) {
  return order.items.filter(i => !i.removed_at).map(i => i.item_name).join('、') || '无项目'
}

// 撤单弹窗「撤了以后」：把这张单的收款、卡、红包、挂账和做的人逐条列出来，让人看清撤掉的是什么。
function voidEffects(order: Order) {
  const rows: { label: string, value: string }[] = []
  const of = (method: Order['payments'][number]['method']) => order.payments.filter(p => p.method === method)
  const sum = (list: Order['payments']) => yuan(money(list.reduce((total, p) => total + cents(p.amount), 0)))
  const paid = order.payments.filter(p => ['cash', 'unionpay', 'wechat', 'alipay'].includes(p.method))
  if (paid.length) rows.push({ label: '收款作废', value: paid.map(p => `${performanceMethodNames[p.method as keyof typeof performanceMethodNames] ?? p.method} ${yuan(p.amount)}`).join('，') })
  // 团购券撤单后只解除和这张单的关联，券还能再关联或撤销（payments.releaseGroupbuy），不算作废。
  if (of('groupbuy').length) rows.push({ label: '团购券放回', value: `${of('groupbuy').length} 张，可再次使用` })
  if (of('card').length) rows.push({ label: '卡余额退回', value: `+${sum(of('card'))}` })
  const counts = of('count').reduce((total, p) => total + (p.count ? p.count.paid + p.count.gift : 0), 0)
  if (counts) rows.push({ label: '次卡退回', value: `+${counts} 次` })
  if (of('red_packet').length) rows.push({ label: '红包退回', value: sum(of('red_packet')) })
  if (of('debt').length) rows.push({ label: '挂账作废', value: sum(of('debt')) })
  const staff = [...new Set(activeItems(order).flatMap(i => i.positions.map(p => p.staff_id)).filter((id): id is string => !!id))]
  if (staff.length) rows.push({ label: '业绩冲回', value: `${staff.map(id => props.staffName(id)).join('、')}，提成同步重算` })
  return rows
}

// 改人历史一行：项目名加每个变了的岗位「原员工 → 新员工」。
function changeText(order: Order, change: Order['staff_changes'][number]) {
  const item = order.items.find(i => i.id === change.order_item_id)
  const parts = change.after
    .map(a => ({ slot: a.slot, from: change.before.find(b => b.slot === a.slot)?.staff_id ?? null, to: a.staff_id ?? null }))
    .filter(p => p.from !== p.to)
    .map(p => `岗位${p.slot} ${props.staffName(p.from)} → ${props.staffName(p.to)}`)
  return `${item?.item_name ?? '项目'} ${parts.join('，')}`
}

const NONE = '__none__'
const positionNames = ref(new Map<string, string>())
onMounted(async () => {
  const { data } = await api.POST('/api/ops/list_positions', { body: {} })
  if (data) positionNames.value = new Map(data.items.map(p => [p.id, p.name]))
})

function positionLabel(position: components['schemas']['OrderItemPosition']) {
  return positionNames.value.get(position.position_id) ?? `岗位 ${position.slot}`
}

const staffForm = useModalForm()
const { open: staffOpen, saving: staffSaving } = staffForm
const staffTarget = ref<Order | null>(null)
// 每个项目行每个岗位当前选的员工（'' 表示未填），键是项目行 id。
const draft = ref<Record<string, Record<number, string>>>({})

function activeItems(order: Order) {
  return order.items.filter(i => !i.removed_at)
}

function sortedPositions(item: OrderItem) {
  return [...item.positions].sort((a, b) => a.slot - b.slot)
}

function editStaff(order: Order) {
  staffForm.begin(() => {
    staffTarget.value = order
    draft.value = Object.fromEntries(activeItems(order).map(i => [i.id, Object.fromEntries(i.positions.map(p => [p.slot, p.staff_id ?? '']))]))
  })
}

function changedItems(order: Order) {
  return activeItems(order).filter(i => i.positions.some(p => (draft.value[i.id]?.[p.slot] ?? '') !== (p.staff_id ?? '')))
}

const missingRequired = computed(() => {
  const order = staffTarget.value
  if (!order) return false
  return activeItems(order).some(i => i.positions.some(p => p.required && !draft.value[i.id]?.[p.slot]))
})

// 按钮为什么点不了（DESIGN.md 按钮），写在按钮栏左边。
const staffBlocked = computed(() => {
  const order = staffTarget.value
  if (!order) return '请选择订单'
  if (missingRequired.value) return '请为必填岗位选择员工'
  if (!changedItems(order).length) return '未做修改'
  return ''
})

async function submitStaff() {
  const order = staffTarget.value
  if (!order) return
  const items = changedItems(order)
  if (!items.length) {
    staffOpen.value = false
    return
  }
  await staffForm.save(async (current) => {
    const changes = items.map(item => ({
      order_item_id: item.id,
      staff: item.positions
        .map(p => ({ slot: p.slot, staff_id: draft.value[item.id]?.[p.slot] ?? '' }))
        .filter(p => p.staff_id)
    }))
    const { data, error } = await api.POST('/api/ops/set_paid_items_staff', { body: { order_id: order.id, items: changes } })
    if (!current()) return
    if (!data) {
      toast.add({ title: errorText(error), color: 'error' })
      return
    }
    staffOpen.value = false
    toast.add({ title: '已更换服务人员，业绩和提成已重算', color: 'success' })
    emit('changed')
  })
}

// 收款记录弹窗：结过账、撤过单的都能看。
const collectionsOpen = ref(false)
const collectionsOrder = ref<Order | null>(null)
const collectionsSummary = computed(() => {
  const order = collectionsOrder.value
  if (!order) return ''
  // 支付明细里是结账当时挂的金额，不是扣掉后来还款后的未还余额。
  const debt = order.payments.reduce((sum, p) => p.method === 'debt' ? sum + cents(p.amount) : sum, 0)
  const parts = [props.customerName(order.customer_id), itemNames(order)]
  if (order.status === 'voided') parts.push('已撤单')
  parts.push(`结账金额 ${yuanFixed(order.net)}`)
  if (debt) parts.push(`结账时挂账 ${yuanFixed(money(debt))}`)
  return parts.join('，')
})

function showCollections(order: Order) {
  collectionsOrder.value = order
  collectionsOpen.value = true
}

const voidForm = useModalForm()
const { open: voidOpen, saving: voiding } = voidForm
const target = ref<Order | null>(null)
const reason = ref('')
const password = ref('')
const needPassword = ref(false)
const voidBlocked = computed(() => {
  if (!reason.value.trim()) return '请填写撤单原因'
  if (needPassword.value && !password.value) return '请输入登录密码确认'
  return ''
})

function editVoid(order: Order) {
  voidForm.begin(() => {
    target.value = order
    reason.value = ''
    password.value = ''
    needPassword.value = false
  })
}

async function submitVoid() {
  const order = target.value
  if (!order) return
  const body = { order_id: order.id, reason: reason.value.trim() }
  await voidForm.save(async (current) => {
    if (needPassword.value) {
      const opened = await api.POST('/api/ops/open_void_window', { body: { password: password.value } })
      if (!current()) return
      if (!opened.data) {
        toast.add({ title: errorText(opened.error), color: 'error' })
        return
      }
      // 窗口已开：这次撤单若被别的规则拒绝，再提交不必重开窗口、再验一次密码。
      needPassword.value = false
      password.value = ''
    }
    const { data, error } = await api.POST('/api/ops/void_order', { body })
    if (!current()) return
    if (!data) {
      const detail = errorText(error)
      if (detail === NEEDS_PASSWORD && !needPassword.value) {
        needPassword.value = true
        return
      }
      toast.add({ title: detail, color: 'error' })
      return
    }
    voidOpen.value = false
    toast.add({ title: '已撤单，卡余额、次数和红包已退回', color: 'success' })
    emit('voided', data)
  })
}
</script>

<template>
  <ul class="row-list [--row-inset:12px]">
    <li v-for="order in orders" :key="order.id" :data-settled-order="order.id" class="-mx-3 rounded-md" :class="opened === order.id ? 'bg-row-hover' : 'hover:bg-row-hover'">
      <button type="button" class="row w-full px-3 py-2.5 text-start" :class="order.status === 'voided' && 'text-muted'" :aria-expanded="opened === order.id" @click="opened = opened === order.id ? '' : order.id">
        <span class="truncate text-base font-medium" :title="customerName(order.customer_id)">{{ customerName(order.customer_id) }}</span>
        <span class="truncate text-base max-sm:text-meta" :title="itemNames(order)">{{ itemNames(order) }}</span>
        <span class="sum text-right text-base font-medium tabular-nums" :class="order.status === 'voided' && 'line-through'">{{ yuanFixed(order.net) }}</span>
        <span class="text-meta text-dimmed tabular-nums">{{ storeTime(order.opened_at) }} 开单</span>
        <span class="truncate text-meta text-dimmed">{{ order.status === 'voided' ? '已撤单' : staffNames(order) }}</span>
      </button>
      <FoldBox>
        <div v-if="opened === order.id" class="px-3 pb-3 text-sm" data-testid="settled-detail">
          <p v-for="item in activeItems(order)" :key="item.id" class="flex items-baseline gap-4 py-1.5 tabular-nums">
            <span class="min-w-0 flex-1 truncate">{{ item.item_name }}<span class="ms-3 text-dimmed">{{ [...new Set(sortedPositions(item).filter(p => p.staff_id).map(p => staffName(p.staff_id)))].join('、') }}</span></span>
            <span>{{ yuanFixed(item.price) }}</span>
          </p>
          <p v-if="order.payments.length" class="py-1.5 text-muted tabular-nums">{{ paymentText(order) }}</p>
          <p v-if="order.void" class="py-1.5 text-muted">撤单原因：{{ order.void.reason }}</p>
          <p v-for="change in order.staff_changes" :key="change.id" class="py-1.5 text-muted">改人：{{ changeText(order, change) }}</p>
          <div class="mt-2 flex flex-wrap gap-2">
            <UButton v-if="can('payment.collect')" size="sm" color="neutral" variant="ghost" class="bg-page" :aria-label="`收款记录 ${customerName(order.customer_id)} ${yuanFixed(order.net)}`" @click="showCollections(order)">收款记录</UButton>
            <UButton v-if="order.status === 'paid' && order.actions?.change_staff" size="sm" color="neutral" variant="ghost" class="bg-page" :aria-label="`更换服务人员 ${customerName(order.customer_id)} ${yuanFixed(order.net)}`" @click="editStaff(order)">更换服务人员</UButton>
            <UButton v-if="canAftersale(order)" size="sm" color="neutral" variant="ghost" class="bg-page" :aria-label="`售后 ${customerName(order.customer_id)} ${yuanFixed(order.net)}`" @click="emit('aftersale', order)">售后</UButton>
            <UButton v-if="order.status === 'paid' && order.actions?.void" size="sm" color="neutral" variant="ghost" class="bg-page hover:text-error" :aria-label="`撤单 ${customerName(order.customer_id)} ${yuanFixed(order.net)}`" @click="editVoid(order)">撤单</UButton>
          </div>
        </div>
      </FoldBox>
    </li>
  </ul>
  <CashierCollections
    v-model:open="collectionsOpen"
    :order-id="collectionsOrder?.id ?? null"
    :summary="collectionsSummary"
  />
  <FormModal
    v-model:open="staffOpen"
    title="更换服务人员"
    description="收款金额不变。原员工该项业绩和客数于今日冲回，改计入新员工，提成同步重算。"
    :has-body="!!staffTarget"
    submit-label="保存"
    :loading="staffSaving"
    :blocked="staffBlocked"
    @submit="submitStaff"
  >
    <template v-if="staffTarget">
      <p class="rounded-card bg-side px-3 py-2 text-sm">
        {{ customerName(staffTarget.customer_id) }}，{{ dayLabel(staffTarget.business_date) }}，结账金额 {{ yuan(staffTarget.net) }}
      </p>
      <div v-for="item in activeItems(staffTarget)" :key="item.id" class="space-y-2">
        <p class="text-sm font-medium">{{ item.item_name }}</p>
        <div v-for="position in sortedPositions(item)" :key="position.slot" class="flex items-center gap-2">
          <span class="min-w-12 max-w-28 truncate text-meta text-muted" :title="positionLabel(position)">{{ positionLabel(position) }}</span>
          <USelect
            :model-value="draft[item.id]?.[position.slot] || NONE"
            :items="[...(position.required ? [] : [{ label: '未填', value: NONE }]), ...staffItems]"
            size="sm"
            class="w-48"
            :aria-label="`${item.item_name} 岗位${position.slot}员工`"
            @update:model-value="value => { draft[item.id]![position.slot] = value === NONE ? '' : String(value) }"
          />
          <span v-if="position.required" class="tag tag-notice">必填</span>
        </div>
      </div>
    </template>
  </FormModal>
  <FormModal
    v-model:open="voidOpen"
    :title="target ? `确认撤销${customerName(target.customer_id)}的订单？` : '撤单'"
    :description="target ? `${itemNames(target)}，结账金额 ${yuanFixed(target.net)}` : undefined"
    :has-body="!!target"
    submit-label="撤单"
    submit-color="error"
    :loading="voiding"
    :blocked="voidBlocked"
    @submit="submitVoid"
  >
    <template v-if="target">
      <div v-if="voidEffects(target).length" data-testid="void-effects">
        <p class="mb-1 text-meta text-muted">撤单后</p>
        <div class="divide-y divide-line border-b border-line text-sm">
          <div v-for="row in voidEffects(target)" :key="row.label" class="flex items-baseline justify-between gap-4 py-2">
            <span class="shrink-0">{{ row.label }}</span>
            <span class="text-right tabular-nums">{{ row.value }}</span>
          </div>
        </div>
      </div>
      <UFormField label="撤单原因" required><UTextarea v-model="reason" :maxlength="200" placeholder="例如：项目录入错误" /></UFormField>
      <UFormField v-if="needPassword" label="登录密码" required help="多次输错将暂时锁定登录">
        <UInput v-model="password" type="password" autocomplete="current-password" class="w-full" />
      </UFormField>
    </template>
    <template #leading>
      <span class="text-meta text-muted">{{ voidBlocked || '撤单后不可恢复，操作人将记入日志' }}</span>
    </template>
  </FormModal>
</template>

<style scoped>
.row { display: grid; grid-template-columns: minmax(0, 1fr) minmax(0, 1.6fr) 5.5rem; gap: 2px 20px; align-items: baseline; }
.sum { grid-row: 1 / span 2; grid-column: 3; align-self: center; }
</style>
