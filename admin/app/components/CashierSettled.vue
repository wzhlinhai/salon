<script setup lang="ts">
import type { components } from '~/utils/api'

type Order = components['schemas']['Order']
type OrderItem = components['schemas']['OrderItem']
const props = defineProps<{
  refreshKey: number
  customerName: (id: string) => string
  resolveNames: (orders: Order[]) => Promise<void>
  canVoid: (order: Order) => boolean
  canChangeStaff: (order: Order) => boolean
  staffItems: { label: string, value: string }[]
  staffName: (id: string | null | undefined) => string
}>()
const emit = defineEmits<{ voided: [order: Order] }>()
const api = useApi()
const toast = useToast()
const { can } = useMe()
const orders = ref<Order[]>([])
const total = ref(0)
const loading = ref(false)
const failed = ref(false)
const listGuard = useRequestGuard()
// 撤单授权窗口没开时 void_order 的拒绝原因，见 backend/internal/orders/void.go。
const NEEDS_PASSWORD = '请先输入登录密码开启撤单授权窗口'

async function load() {
  const current = listGuard.next()
  loading.value = true
  try {
    const { data, error } = await api.POST('/api/ops/list_orders', { body: {} })
    if (!current()) return
    failed.value = !data
    if (!data) {
      toast.add({ title: errorText(error), color: 'error' })
      return
    }
    orders.value = data.items
    total.value = data.total
    await props.resolveNames(data.items)
  } finally {
    if (current()) loading.value = false
  }
}

watch(() => props.refreshKey, load)

const expanded = ref(false)
// 列表只取了最近一批时不知道全天合计，只写单数。
const summary = computed(() => {
  if (loading.value && !orders.value.length) return '今日已结订单…'
  const paid = orders.value.filter(order => order.status === 'paid')
  if (failed.value && !orders.value.length) return '今日已结订单加载失败'
  if (!total.value) return '今日暂无结账'
  // total 含撤掉的单，所以这里说「张单」不说「结了」。
  if (total.value > orders.value.length) return `今天 ${total.value} 张单`
  return `今日已结 ${paid.length} 单 · ${yuan(money(paid.reduce((sum, order) => sum + cents(order.net), 0)))}`
})
onMounted(load)

function itemNames(order: Order) {
  return order.items.filter(i => !i.removed_at).map(i => i.item_name).join('、') || '无项目'
}

// 撤单弹窗「撤了以后」（样稿 21）：把这张单的收款、卡、红包、挂账和做的人逐条列出来，让人看清撤掉的是什么。
function voidEffects(order: Order) {
  const rows: { label: string, value: string }[] = []
  const of = (method: Order['payments'][number]['method']) => order.payments.filter(p => p.method === method)
  const sum = (list: Order['payments']) => yuan(money(list.reduce((total, p) => total + cents(p.amount), 0)))
  const paid = order.payments.filter(p => ['cash', 'unionpay', 'wechat', 'alipay'].includes(p.method))
  if (paid.length) rows.push({ label: '收款作废', value: paid.map(p => `${performanceMethodNames[p.method as keyof typeof performanceMethodNames] ?? p.method} ${yuan(p.amount)}`).join('，') })
  // 团购券撤单后只解除和这张单的关联，券还能再关联或撤销（payments.releaseGroupbuy），不算作废。
  if (of('groupbuy').length) rows.push({ label: '团购券放回', value: `${of('groupbuy').length} 张，可以再用` })
  if (of('card').length) rows.push({ label: '卡余额退回', value: `+${sum(of('card'))}` })
  const counts = of('count').reduce((total, p) => total + (p.count ? p.count.paid + p.count.gift : 0), 0)
  if (counts) rows.push({ label: '次卡退回', value: `+${counts} 次` })
  if (of('red_packet').length) rows.push({ label: '红包退回', value: sum(of('red_packet')) })
  if (of('debt').length) rows.push({ label: '挂账作废', value: sum(of('debt')) })
  const staff = [...new Set(activeItems(order).flatMap(i => i.positions.map(p => p.staff_id)).filter((id): id is string => !!id))]
  if (staff.length) rows.push({ label: '业绩冲回', value: `${staff.map(id => props.staffName(id)).join('、')}，提成跟着重算` })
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
    let changed = false
    for (const item of items) {
      const staff = item.positions
        .map(p => ({ slot: p.slot, staff_id: draft.value[item.id]?.[p.slot] ?? '' }))
        .filter(p => p.staff_id)
      const { data, error } = await api.POST('/api/ops/set_paid_item_staff', { body: { order_id: order.id, order_item_id: item.id, staff } })
      if (!current()) return
      if (!data) {
        toast.add({ title: `${item.item_name}：${errorText(error)}`, color: 'error' })
        // 前面已改成功的项目刷新出来，弹窗留着让用户看清哪一项没改成。
        if (changed) await load()
        return
      }
      changed = true
    }
    staffOpen.value = false
    toast.add({ title: '已更换服务人员，业绩和提成已重算', color: 'success' })
    await load()
  })
}

// 收款记录弹窗：结过账、撤过单的都能看。
const collectionsOpen = ref(false)
const collectionsOrder = ref<Order | null>(null)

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
  if (!reason.value.trim()) return '先写撤单原因'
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
    await load()
  })
}
</script>

<template>
  <section data-testid="settled-orders">
    <!-- 收成一行（样稿 02）：结了几单、收了多少；点开才列明细，撤单、改做的人、收款记录都在明细里。 -->
    <button
      type="button"
      class="flex min-h-11 w-full items-center gap-2 rounded-md px-2 text-left text-sm text-muted hover:bg-hover"
      :aria-expanded="expanded"
      aria-controls="settled-list"
      data-testid="settled-toggle"
      @click="expanded = !expanded"
    >
      <span class="tabular-nums">{{ summary }}</span>
      <UIcon name="i-lucide-chevron-right" class="ms-auto size-4 transition-transform" :class="expanded && 'rotate-90'" aria-hidden="true" />
    </button>
    <div v-show="expanded" id="settled-list" class="mt-1 border-y border-default">
      <ListSkeleton v-if="loading && !orders.length" :rows="3" />
      <p v-else-if="!orders.length" class="px-3 py-2 text-sm text-muted">今天还没有结账的单。结过账的单会列在这里，结错了可以撤单。</p>
      <div
        v-for="order in orders"
        :key="order.id"
        :data-settled-order="order.id"
        class="group/row border-t border-default px-3 py-2 first:border-t-0"
        :class="order.status === 'voided' ? 'text-muted' : ''"
      >
        <div class="flex items-center justify-between gap-2 text-sm">
          <span class="truncate font-medium" :title="customerName(order.customer_id)">{{ customerName(order.customer_id) }}</span>
          <span class="font-medium tabular-nums" :class="order.status === 'voided' ? 'line-through' : ''">{{ yuanFixed(order.net) }}</span>
        </div>
        <div class="mt-0.5 flex items-center gap-2 text-meta text-muted">
          <span v-if="order.status === 'voided'" class="tag bg-tag-gray">已撤单</span>
          <span class="me-auto truncate" :title="itemNames(order)">{{ itemNames(order) }}</span>
          <UButton
            v-if="can('payment.collect')"
            size="sm"
            color="neutral"
            variant="ghost"
            class="-my-2 opacity-0 group-hover/row:opacity-100 focus-visible:opacity-100 any-pointer-coarse:opacity-100"
            :aria-label="`收款记录 ${customerName(order.customer_id)} ${yuanFixed(order.net)}`"
            @click="showCollections(order)"
          >
            收款记录
          </UButton>
          <UButton
            v-if="order.status === 'paid' && canChangeStaff(order)"
            size="sm"
            color="neutral"
            variant="ghost"
            class="-my-2 opacity-0 group-hover/row:opacity-100 focus-visible:opacity-100 any-pointer-coarse:opacity-100"
            :aria-label="`更换服务人员 ${customerName(order.customer_id)} ${yuanFixed(order.net)}`"
            @click="editStaff(order)"
          >
            更换服务人员
          </UButton>
          <UButton
            v-if="order.status === 'paid' && canVoid(order)"
            size="sm"
            color="error"
            variant="ghost"
            class="-my-2 opacity-0 group-hover/row:opacity-100 focus-visible:opacity-100 any-pointer-coarse:opacity-100"
            :aria-label="`撤单 ${customerName(order.customer_id)} ${yuanFixed(order.net)}`"
            @click="editVoid(order)"
          >
            撤单
          </UButton>
        </div>
        <p v-if="order.void" class="mt-0.5 text-meta text-muted">撤单原因：{{ order.void.reason }}</p>
        <p v-for="change in order.staff_changes" :key="change.id" class="mt-0.5 truncate text-meta text-muted" :title="changeText(order, change)">
          改人：{{ changeText(order, change) }}
        </p>
      </div>
      <p v-if="total > orders.length" class="border-t border-default px-3 py-2 text-meta text-muted">只显示最近 {{ orders.length }} 张</p>
    </div>
  </section>
  <CashierCollections
    v-model:open="collectionsOpen"
    :order-id="collectionsOrder?.id ?? null"
    :summary="collectionsOrder ? `${customerName(collectionsOrder.customer_id)} · ${itemNames(collectionsOrder)} · 实收 ${yuanFixed(collectionsOrder.net)}` : ''"
  />
  <UModal v-model:open="staffOpen" title="更换服务人员" description="钱不变。原员工这一行的业绩和客数在今天冲回，改记给新员工，提成跟着重算。">
    <template #body>
      <div v-if="staffTarget" class="space-y-5">
        <p class="rounded-card bg-side px-3 py-2 text-sm">
          {{ customerName(staffTarget.customer_id) }} · {{ staffTarget.business_date }} · 实收 {{ yuanFixed(staffTarget.net) }}
        </p>
        <div v-for="item in activeItems(staffTarget)" :key="item.id" class="space-y-2">
          <p class="text-sm font-medium">{{ item.item_name }}</p>
          <div v-for="position in sortedPositions(item)" :key="position.slot" class="flex items-center gap-2">
            <span class="w-12 text-meta text-muted">岗位 {{ position.slot }}</span>
            <USelect
              :model-value="draft[item.id]?.[position.slot] || NONE"
              :items="[...(position.required ? [] : [{ label: '未填', value: NONE }]), ...staffItems]"
              size="sm"
              class="w-48"
              :aria-label="`${item.item_name} 岗位${position.slot}员工`"
              @update:model-value="value => { draft[item.id]![position.slot] = value === NONE ? '' : String(value) }"
            />
            <span v-if="position.required" class="tag bg-tag-yellow">必填</span>
          </div>
        </div>
      </div>
    </template>
    <template #footer>
      <ModalActions @cancel="staffOpen = false">
        <template v-if="staffBlocked" #leading><span class="text-meta text-muted">{{ staffBlocked }}</span></template>
        <UButton :loading="staffSaving" :disabled="!!staffBlocked" :title="staffBlocked || undefined" @click="submitStaff">保存</UButton>
      </ModalActions>
    </template>
  </UModal>
  <UModal
    v-model:open="voidOpen"
    :title="target ? `确认撤销${customerName(target.customer_id)}的订单？` : '撤单'"
    :description="target ? `${itemNames(target)} · 实收 ${yuanFixed(target.net)}` : undefined"
  >
    <template #body>
      <div v-if="target" class="space-y-5">
        <div v-if="voidEffects(target).length" data-testid="void-effects">
          <p class="mb-1 text-meta text-muted">撤单后</p>
          <div class="divide-y divide-default border-b border-default text-sm">
            <div v-for="row in voidEffects(target)" :key="row.label" class="flex items-baseline justify-between gap-4 py-2">
              <span class="shrink-0">{{ row.label }}</span>
              <span class="text-right tabular-nums">{{ row.value }}</span>
            </div>
          </div>
        </div>
        <UFormField label="撤单原因" required><UTextarea v-model="reason" :maxlength="200" placeholder="比如：项目开错了" /></UFormField>
        <UFormField v-if="needPassword" label="登录密码" required help="输错太多次会暂时锁定登录">
          <UInput v-model="password" type="password" autocomplete="current-password" class="w-full" />
        </UFormField>
      </div>
    </template>
    <template #footer>
      <ModalActions cancel-label="取消" @cancel="voidOpen = false">
        <template #leading>
          <span class="text-meta text-muted">{{ voidBlocked || '撤了不能恢复，操作日志会记下是你撤的' }}</span>
        </template>
        <UButton color="error" :loading="voiding" :disabled="!!voidBlocked" :title="voidBlocked || undefined" @click="submitVoid">撤单</UButton>
      </ModalActions>
    </template>
  </UModal>
</template>
