<script setup lang="ts">
import type { components } from '~/utils/api'

// 售后：待审批的列在收银页右边，点一张在原位展开看怎么退、原单，直接批准或拒绝。近 90 天处理过的收着。
// 新开售后从单据里点「售后」（见 SettledOrders）。
type Schema = components['schemas']
type Aftersale = Schema['Aftersale']
type Order = Schema['Order']
const props = defineProps<{ today: string, refreshKey: number, settings: (key: string) => unknown }>()
const emit = defineEmits<{ decided: [] }>()
const opened = defineModel<string>('opened', { default: '' })

const DAYS = 90
const LIMIT = 50
const api = useApi()
const toast = useToast()
const { me } = useMe()
const roster = useCustomerRoster()
const pending = ref<Aftersale[]>()
const done = ref<Aftersale[]>()
const failed = ref('')
const showDone = ref(false)
const action = useGuardedAction()
const doneAction = useGuardedAction()
const kept = useKept('cashier-aftersales', { pending, names: roster.entries }, () => [props.today])

async function fetchRows(status: Aftersale['status'], limit: number) {
  return api.POST('/api/ops/list_aftersales', { body: { date_from: addDays(props.today, -DAYS), date_to: props.today, status, limit } })
}

async function load() {
  failed.value = ''
  await action.run(async (current) => {
    const { data, error } = await fetchRows('pending', 200)
    if (!current()) return
    if (!data) {
      kept.drop()
      failed.value = errorText(error)
      return
    }
    await roster.resolve(data.items.map(r => r.order.customer_id))
    if (!current()) return
    pending.value = data.items
    kept.save()
  })
  if (showDone.value) await loadDone()
}

async function loadDone() {
  await doneAction.run(async (current) => {
    const results = await Promise.all([fetchRows('approved', LIMIT), fetchRows('rejected', LIMIT)])
    if (!current()) return
    const broken = results.find(r => !r.data)
    if (broken) {
      toast.add({ title: errorText(broken.error), color: 'error' })
      showDone.value = !!done.value
      return
    }
    const rows = results.flatMap(r => r.data?.items ?? []).sort((a, b) => b.created_at.localeCompare(a.created_at))
    await roster.resolve(rows.map(r => r.order.customer_id))
    if (current()) done.value = rows
  })
}

onMounted(load)
watch(() => props.refreshKey, load)
watch(showDone, open => open && loadDone())

const customerName = (id: string) => roster.label(id, '顾客')
const what = (row: Aftersale) => isRefundType(row.type) ? `退 ${yuan(refundTotal(row))}` : aftersaleTypeLabels[row.type]

// —— 展开的那一张 ——
const order = ref<Order>()
const orderError = ref('')
const orderGuard = useRequestGuard()
const deductPerformance = ref(false)
const deductCommission = ref(false)
const rejecting = ref(false)
const rejectNote = ref('')
const noteBox = useTemplateRef<{ textareaRef?: HTMLTextAreaElement | null }[]>('noteBox')
const decideAction = useGuardedAction()
const { busy: deciding } = decideAction
const selected = computed(() => [...pending.value ?? [], ...done.value ?? []].find(r => r.id === opened.value))

function toggle(row: Aftersale) {
  opened.value = opened.value === row.id ? '' : row.id
}

// 刚开的那张由页面指定展开，列表回来以后才认得出是哪一张，所以盯着 selected 的编号。
watch(() => selected.value?.id, async (id) => {
  // 换一张单时，上一张还没回来的批准、拒绝作废。
  decideAction.invalidate()
  rejecting.value = false
  rejectNote.value = ''
  order.value = undefined
  orderError.value = ''
  deductPerformance.value = props.settings('aftersale_deduct_performance') === 'on'
  deductCommission.value = deductPerformance.value && props.settings('aftersale_deduct_commission') === 'on'
  const current = orderGuard.next()
  if (!id || !selected.value) return
  const { data, error } = await api.POST('/api/ops/get_order', { body: { id: selected.value.order_id } })
  if (!current()) return
  if (data) order.value = data
  else orderError.value = errorText(error)
}, { immediate: true })

watch(deductPerformance, (value) => {
  if (!value) deductCommission.value = false
})

// 审批方式是「另一名员工审批」时，开单的人自己不能批也不能拒。
const own = (row: Aftersale) => props.settings('aftersale_approval_mode') === 'other' && row.created_by.id === me.value?.staff.id
const eventLabels: Record<Schema['AftersaleEvent']['kind'], string> = { created: '提交', approved: '批准', rejected: '拒绝' }

function outcome(row: Aftersale) {
  if (row.status !== 'approved' || !isRefundType(row.type)) return ''
  return row.deduct_performance ? (row.deduct_commission ? '已扣减原单业绩和提成' : '已扣减原单业绩，未扣减提成') : '未扣减原单业绩和提成'
}

async function decide(row: Aftersale, call: () => Promise<{ data?: Aftersale, error?: unknown }>, title: string) {
  if (own(row)) return
  await decideAction.post(call, async () => {
    toast.add({ title, color: 'success' })
    opened.value = ''
    // 退款、扣业绩都会改这天的数，整页跟着重读（这里也会）。
    emit('decided')
  }, { onError: () => void load() })
}

function approve(row: Aftersale) {
  const refund = isRefundType(row.type)
  return decide(row, () => api.POST('/api/ops/approve_aftersale', {
    body: refund ? { id: row.id, deduct_performance: deductPerformance.value, deduct_commission: deductCommission.value } : { id: row.id }
  }), refund ? `已批准，退 ${yuan(refundTotal(row))}` : '已批准')
}

async function askReject() {
  rejecting.value = true
  await nextTick()
  noteBox.value?.[0]?.textareaRef?.focus()
}

function reject(row: Aftersale) {
  const note = rejectNote.value.trim()
  return decide(row, () => api.POST('/api/ops/reject_aftersale', { body: note ? { id: row.id, note } : { id: row.id } }), '已拒绝')
}
</script>

<template>
  <LoadError v-if="failed && !pending" whole title="售后单加载失败" :hint="failed" @retry="load()" />
  <BoxSection v-else-if="pending" id="aftersales" rows :title="pending.length ? '售后待审批' : '售后'" data-testid="cashier-aftersales">
    <template v-if="pending.length" #aside>{{ pending.length }} 单</template>
    <template v-for="group in [{ key: 'pending', rows: pending }, { key: 'done', rows: showDone ? done ?? [] : [] }]" :key="group.key">
      <button v-if="group.key === 'done'" type="button" class="unfold mt-2" :aria-expanded="showDone" data-testid="aftersales-done" @click="showDone = !showDone">{{ showDone ? '收起已处理' : '近 90 天已处理' }}</button>
      <EmptyState v-if="group.key === 'done' && showDone && done && !done.length" title="近 90 天暂无售后" />
      <ul v-if="group.rows.length" class="row-list [--row-inset:12px]">
        <li v-for="row in group.rows" :key="row.id" class="-mx-3 rounded-md" :class="opened === row.id ? 'bg-row-hover' : 'hover:bg-row-hover'" :data-aftersale-id="row.id" :data-status="row.status" data-testid="aftersale-card">
          <button type="button" class="flex w-full items-center gap-4 px-3 py-2.5 text-start" :aria-expanded="opened === row.id" @click="toggle(row)">
            <span class="min-w-0 flex-1">
              <span class="block truncate text-base font-medium">{{ customerName(row.order.customer_id) }}</span>
              <span class="block text-meta" :class="opened === row.id ? 'wrap-anywhere' : 'truncate text-dimmed'">{{ row.reason }}</span>
            </span>
            <span class="shrink-0 text-right">
              <span class="block text-base font-medium tabular-nums">{{ what(row) }}</span>
              <span class="block text-meta text-dimmed">{{ row.status === 'pending' ? `${row.created_by.name} ${formatShortStamp(row.created_at)}` : aftersaleStatusLabels[row.status] }}</span>
            </span>
          </button>
          <FoldBox>
            <div v-if="opened === row.id" class="px-3 pb-3 text-sm" data-testid="aftersale-detail">
              <p v-for="(line, i) in row.refund_lines" :key="i" class="flex justify-between gap-4 py-1.5 tabular-nums" data-testid="detail-refund-line"><span>{{ refundMethodLabels[line.method] }}</span><span>{{ yuan(line.amount) }}</span></p>
              <p v-if="orderError" class="py-1.5 text-muted" data-testid="detail-order-error">{{ orderError }}</p>
              <p v-else class="flex justify-between gap-4 py-1.5 text-muted tabular-nums"><span class="min-w-0">原单 {{ shortDate(row.order.business_date) }}<template v-if="order">，{{ [orderItemNames(order), ...order.payments.map(p => `${orderPaymentLabels[p.method] ?? p.method} ${yuan(p.amount)}`)].join('，') }}</template></span><span class="shrink-0">应收 {{ yuan(row.order.receivable) }}</span></p>
              <template v-if="row.status !== 'pending'">
                <p v-if="outcome(row)" class="py-1.5 text-muted">{{ outcome(row) }}</p>
                <p v-for="event in row.events" :key="event.id" class="py-1.5 text-muted" data-testid="aftersale-event" :data-kind="event.kind">{{ event.actor.name }}{{ eventLabels[event.kind] }}，<span class="tabular-nums">{{ formatStamp(event.at) }}</span><template v-if="event.note">，{{ event.note }}</template></p>
              </template>
              <p v-else-if="own(row)" class="py-1.5 text-muted" data-testid="own-pending">本单由你提交，须由其他人审批</p>
              <template v-else-if="rejecting">
                <UTextarea ref="noteBox" v-model="rejectNote" :maxlength="200" :rows="2" placeholder="拒绝原因，可不填" aria-label="拒绝原因" class="mt-2 w-full [&_textarea]:bg-page" data-testid="reject-note" />
                <div class="mt-3 flex items-center gap-2">
                  <UButton size="sm" color="error" variant="solid" :loading="deciding" data-testid="reject-confirm" @click="reject(row)">确认拒绝</UButton>
                  <UButton size="sm" color="neutral" variant="ghost" class="bg-page" :disabled="deciding" @click="rejecting = false">返回</UButton>
                  <span class="text-meta text-dimmed">拒绝后不可撤回</span>
                </div>
              </template>
              <template v-else>
                <div v-if="isRefundType(row.type)" class="flex flex-wrap gap-x-6 gap-y-2 py-2">
                  <UCheckbox v-model="deductPerformance" label="扣减原单业绩" data-testid="deduct-performance" />
                  <UCheckbox v-model="deductCommission" :disabled="!deductPerformance" label="同时扣减提成" data-testid="deduct-commission" />
                </div>
                <div class="mt-2 flex items-center gap-2">
                  <UButton size="sm" color="neutral" variant="ghost" class="bg-page" :loading="deciding" data-testid="aftersale-approve" @click="approve(row)">{{ isRefundType(row.type) ? `批准，退 ${yuan(refundTotal(row))}` : '批准' }}</UButton>
                  <UButton size="sm" color="error" variant="ghost" :disabled="deciding" data-testid="aftersale-reject" @click="askReject">拒绝</UButton>
                </div>
              </template>
            </div>
          </FoldBox>
        </li>
      </ul>
    </template>
  </BoxSection>
</template>
