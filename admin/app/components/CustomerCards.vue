<script setup lang="ts">
import { cashierMethodItems } from '~/utils/paymentLabels'
import type { components } from '~/utils/api'

const props = defineProps<{ id: string }>()
// 卡变了（开卡、充值、调整、升级、转余额、退卡）：详情顶部的卡余额小卡取自列表行，要让列表重读
const emit = defineEmits<{ changed: [] }>()
const api = useApi()
const toast = useToast()
const { can } = useMe()

type CustomerCard = components['schemas']['Card']
type Payment = components['schemas']['Payment']
const cardCards = ref<CustomerCard[]>([])
const cardListAction = useGuardedAction()
const { busy: cardLoading } = cardListAction
const kept = useKept('customer-cards', { cardCards }, () => [props.id])

async function cardLoad() {
  const id = props.id
  await cardListAction.post(
    () => api.POST('/api/ops/list_customer_cards', { body: { customer_id: id } }),
    (data) => {
      cardCards.value = data.items
      kept.save()
    },
    { onError: kept.drop }
  )
}

// 有效的储值类卡合计成一个大数字；多张时大数字下面逐张列。
const active = computed(() => cardCards.value.filter(card => card.status === 'active'))
const stored = computed(() => active.value.filter(card => card.kind !== 'count'))
const counted = computed(() => active.value.filter(card => card.kind === 'count'))
const refunded = computed(() => cardCards.value.filter(card => card.status !== 'active'))
const cardSum = (card: CustomerCard) => ((cents(card.principal) + cents(card.bonus)) / 100).toFixed(2)
const storedTotal = computed(() => (stored.value.reduce((sum, card) => sum + cents(card.principal) + cents(card.bonus), 0) / 100).toFixed(2))
const expiryText = (card: CustomerCard) => card.expires_on ? `有效期至 ${card.expires_on}` : '长期有效'

// 开卡、充值弹窗和收银结账时共用（CardSellModal）。
const sell = useTemplateRef<{ begin: (customer: string, card: CustomerCard | null) => Promise<void> }>('sell')

function cardEdit(card: CustomerCard | null) {
  void sell.value?.begin(props.id, card)
}

type LedgerKind = 'upgrades' | 'points' | 'counts' | 'adjustments' | 'ledger'
const ledgerKind = ref<LedgerKind | ''>('')
const ledgerCard = ref('')

function cardCursor<T extends { id: string }>(
  fetch: (body: { card_id: string, before_id?: string }) => Promise<{ data?: { entries: T[] }, error?: unknown }>
) {
  return useCursorList<T>(async (beforeId) => {
    const { data, error } = await fetch({ card_id: ledgerCard.value, before_id: beforeId })
    return { data: data?.entries, error }
  })
}

const cardPoints = cardCursor(body => api.POST('/api/ops/list_card_points', { body }))
const cardLedger = cardCursor(body => api.POST('/api/ops/list_card_ledger', { body }))
const cardCounts = cardCursor(body => api.POST('/api/ops/list_card_counts', { body }))
const adjustments = cardCursor(body => api.POST('/api/ops/list_card_adjustments', { body }))
const upgrades = cardCursor(body => api.POST('/api/ops/list_card_upgrades', { body }))

const ledgerLists = { upgrades, points: cardPoints, counts: cardCounts, adjustments, ledger: cardLedger }

function showLedger(kind: LedgerKind, id: string) {
  ledgerKind.value = kind
  ledgerCard.value = id
  ledgerLists[kind].reload()
}

function closeLedgers() {
  ledgerKind.value = ''
  ledgerCard.value = ''
}

function saveCardModal<R extends { data?: unknown, error?: unknown }>(form: ReturnType<typeof useModalForm>, call: () => Promise<R>) {
  return form.post(call, () => {
    form.open.value = false
  }, { onSaved: () => refreshCards() })
}

const adjustForm = useModalForm()
const { open: adjustModal, loading: adjustLoading, saving: adjustSaving } = adjustForm
const adjustTarget = ref<CustomerCard | null>(null)
const adjustPoints = ref(0)
const adjustPrincipal = ref('')
const adjustBonus = ref('')
const clearCountBalance = ref(false)
const adjustExpires = ref('')
const adjustUnlimited = ref(false)
const adjustType = ref('')
const adjustReason = ref('')
const adjustCounts = ref<(components['schemas']['CardCountTarget'] & { name: string })[]>([])
const adjustTypes = ref<components['schemas']['CardType'][]>([])

function hasInvalidCountBalance(card: CustomerCard) {
  return card.kind === 'count' && (cents(card.principal) !== 0 || cents(card.bonus) !== 0)
}

const adjustBlocked = computed(() => {
  if (adjustTarget.value && hasInvalidCountBalance(adjustTarget.value) && !clearCountBalance.value) return '请先核对次卡余额'
  if (adjustLoading.value) return '卡类型加载中'
  if (!adjustUnlimited.value && !adjustExpires.value) return '填有效期，或打开「有效期不限」'
  if (!adjustReason.value.trim()) return '请填写原因'
  return ''
})

async function editAdjustment(card: CustomerCard) {
  adjustForm.begin(() => {
    adjustTarget.value = card
    adjustCounts.value = card.items.map(x => ({ item_id: x.item_id, paid: x.paid_remaining, gift: x.gift_remaining, name: x.item_name }))
    adjustPoints.value = card.points
    adjustPrincipal.value = card.principal
    adjustBonus.value = card.bonus
    clearCountBalance.value = false
    adjustExpires.value = card.expires_on || ''
    adjustUnlimited.value = !card.expires_on
    adjustType.value = card.card_type_id
    adjustReason.value = ''
    adjustTypes.value = []
  })
  await adjustForm.loadPost(
    () => api.POST('/api/ops/list_card_types', { body: {} }),
    (data) => {
      const kind = data.items.find(t => t.id === card.card_type_id)?.kind
      adjustTypes.value = data.items.filter(t => t.id === card.card_type_id || (t.active && t.kind === kind))
    }
  )
}

async function saveAdjustment() {
  const card = adjustTarget.value
  if (!card || adjustBlocked.value) return
  const body: components['schemas']['AdjustCardInput'] = { card_id: card.id, reason: adjustReason.value.trim() }
  const changedCounts = adjustCounts.value.filter((x) => {
    const old = card.items.find(i => i.item_id === x.item_id)!
    return Number(x.paid) !== old.paid_remaining || Number(x.gift) !== old.gift_remaining
  }).map(x => ({ item_id: x.item_id, paid: Number(x.paid), gift: Number(x.gift) }))
  if (changedCounts.length) body.counts = changedCounts
  if (Number(adjustPoints.value) !== card.points) body.points = Number(adjustPoints.value)
  if (card.kind !== 'count') {
    if (adjustPrincipal.value !== card.principal) body.principal = adjustPrincipal.value
    if (adjustBonus.value !== card.bonus) body.bonus = adjustBonus.value
  } else if (hasInvalidCountBalance(card) && clearCountBalance.value) {
    body.principal = '0.00'
    body.bonus = '0.00'
  }
  const expires = adjustUnlimited.value ? null : adjustExpires.value
  if (expires !== (card.expires_on || null)) body.expiry = { expires_on: expires }
  if (adjustType.value !== card.card_type_id) body.card_type_id = adjustType.value
  await saveCardModal(adjustForm, () => api.POST('/api/ops/adjust_card', { body }))
}

// 升级与转余额

const balanceForm = useModalForm()
const staffRoster = useStaffRoster()
const { open: balanceOpen, loading: balanceLoading, saving: balanceSaving } = balanceForm
const balanceMode = ref<'upgrade' | 'transfer'>('upgrade')
const balanceCard = ref<CustomerCard | null>(null)
const balanceTo = ref('')
const balancePrincipal = ref('0.00')
const balanceBonus = ref('0.00')
const balanceSales = ref<string[]>([])
const balancePayments = ref<Payment[]>([])
const balancePaymentsTouched = ref(false)
const balanceReason = ref('')
const balanceTypes = ref<components['schemas']['CardType'][]>([])
const balanceStaff = ref<components['schemas']['StaffOption'][]>([])
const hasDifference = computed(() => Number(balancePrincipal.value) > 0 || Number(balanceBonus.value) > 0)
const transferTargets = computed(() => cardCards.value.filter(c => c.status === 'active' && c.id !== balanceCard.value?.id && c.kind !== 'count'))
const balanceBlocked = computed(() => {
  if (balanceLoading.value) return '卡类型和员工加载中'
  if (balanceMode.value === 'upgrade') {
    if (!balanceTo.value) return '请选择目标卡类型'
    if (hasDifference.value && !balanceSales.value.length) return '选业绩归属人'
    return ''
  }
  if (!balanceTo.value) return '请选择目标卡'
  if (!hasDifference.value) return '请填写转出的本金或赠送金'
  if (!balanceReason.value.trim()) return '请填写原因'
  return ''
})

async function editBalance(card: CustomerCard, mode: 'upgrade' | 'transfer') {
  balanceForm.begin(() => {
    balanceCard.value = card
    balanceMode.value = mode
    balanceTo.value = ''
    balancePrincipal.value = '0.00'
    balanceBonus.value = '0.00'
    balanceSales.value = []
    balancePayments.value = []
    balancePaymentsTouched.value = false
    balanceReason.value = ''
    balanceTypes.value = []
    balanceStaff.value = []
  })
  if (mode === 'transfer') return
  await balanceForm.load(async (current) => {
    const [types, staff] = await Promise.all([
      api.POST('/api/ops/list_card_types', { body: {} }),
      staffRoster.load({ force: true })
    ])
    if (!current()) return
    if (types.data && staff.data) {
      balanceTypes.value = types.data.items.filter(t => t.active && t.kind === 'stored_value' && t.id !== card.card_type_id)
      balanceStaff.value = staff.data.staff.filter(s => s.active)
    } else toast.add({ title: errorText(types.error ?? staff.error), color: 'error' })
  })
}

async function saveBalance() {
  const card = balanceCard.value
  if (!card) return
  const amounts = { principal: balancePrincipal.value, bonus: balanceBonus.value }
  await saveCardModal(balanceForm, async () => balanceMode.value === 'upgrade'
    ? await api.POST('/api/ops/upgrade_card', { body: { ...amounts, card_id: card.id, to_type_id: balanceTo.value, sales_staff_ids: hasDifference.value ? [...balanceSales.value] : [], payments: balancePayments.value } })
    : await api.POST('/api/ops/transfer_card_balance', { body: { ...amounts, from_card_id: card.id, to_card_id: balanceTo.value, reason: balanceReason.value.trim() } }))
}

const refundForm = useModalForm()
const { open: refundOpen, loading: refundLoading, saving: refundSaving } = refundForm
const refundQuote = ref<components['schemas']['CardRefundQuote'] | null>(null)
const refundMethod = ref<components['schemas']['RefundCardInput']['method']>()
const refundError = ref('')
const refundBlocked = computed(() => {
  if (refundLoading.value) return '退款计算中'
  if (!refundQuote.value) return '退款金额计算失败，请关闭后重试'
  if (!refundMethod.value) return '选退款方式'
  return ''
})
const refundMethods: { label: string, value: NonNullable<typeof refundMethod.value> }[] = cashierMethodItems.map(({ label, value }) => ({ label, value: value as NonNullable<typeof refundMethod.value> }))

async function editRefund(card: CustomerCard) {
  refundForm.begin(() => {
    refundQuote.value = null
    refundMethod.value = undefined
    refundError.value = ''
  })
  await refundForm.load(async (current) => {
    const { data, error } = await api.POST('/api/ops/preview_card_refund', { body: { card_id: card.id } })
    if (!current()) return
    if (data) refundQuote.value = data
    else refundError.value = errorText(error)
  })
}

async function saveRefund() {
  const quote = refundQuote.value
  const method = refundMethod.value
  if (!quote || !method) return
  await refundForm.save(async (current) => {
    const { data, error, response } = await api.POST('/api/ops/refund_card', { body: { card_id: quote.card_id, amount: quote.amount, method } })
    if (!current()) {
      if (data) await refreshCards()
      return
    }
    if (data) {
      refundOpen.value = false
      await refreshCards()
    } else {
      refundError.value = errorText(error)
      if (response.status === 409) {
        refundQuote.value = null
        await refreshCards()
      }
    }
  })
}

// 明细一次只看一种：从右侧滑出，标题写哪张卡的哪种记录。
interface LedgerRow { id: string, head: string, at: string, changes?: { label: string, text: string }[], meta: string }
const LEDGER_META: Record<LedgerKind, { title: string, testid: string, entryTestid: string, empty: string }> = {
  upgrades: { title: '升级记录', testid: 'card-upgrades', entryTestid: 'card-upgrade-entry', empty: '暂无升级记录' },
  points: { title: '积分流水', testid: 'card-points', entryTestid: 'card-points-entry', empty: '暂无积分流水' },
  counts: { title: '次数流水', testid: 'card-counts', entryTestid: 'card-count-entry', empty: '暂无次数流水' },
  adjustments: { title: '调整记录', testid: 'card-adjustments', entryTestid: 'card-adjustment-entry', empty: '暂无调整记录' },
  ledger: { title: '流水', testid: 'card-ledger', entryTestid: 'card-ledger-entry', empty: '暂无流水' }
}
const ledgerTitle = computed(() => {
  const name = cardCards.value.find(card => card.id === ledgerCard.value)?.card_type_name ?? '卡'
  return `${name}，${ledgerKind.value ? LEDGER_META[ledgerKind.value].title : '流水'}`
})
const activeLedger = computed(() => {
  const kind = ledgerKind.value
  if (!kind) return null
  const list = ledgerLists[kind]
  let rows: LedgerRow[] = []
  if (kind === 'upgrades') {
    rows = upgrades.items.value.map(entry => ({
      id: entry.id,
      head: `${entry.type_before.name} → ${entry.type_after.name}`,
      at: ledgerWhen(entry.at),
      meta: ledgerMeta(entry, { note: entry.trigger === 'auto' ? '自动升级' : '手动升级' })
    }))
  } else if (kind === 'points') {
    rows = cardPoints.items.value.map(entry => ({
      id: entry.id,
      head: ledgerKinds[entry.kind] || entry.kind,
      at: ledgerWhen(entry.at),
      changes: [{ label: '积分', text: `${entry.before} + ${entry.delta} = ${entry.after}` }],
      meta: ledgerMeta(entry, { reason: entry.reason })
    }))
  } else if (kind === 'counts') {
    rows = cardCounts.items.value.map(entry => ({
      id: entry.id,
      head: `${ledgerKinds[entry.kind] || entry.kind}，${entry.item.name}`,
      at: ledgerWhen(entry.at),
      changes: changedLines([['购买', entry.paid_before, entry.paid_delta, entry.paid_after], ['赠送', entry.gift_before, entry.gift_delta, entry.gift_after]]),
      meta: ledgerMeta(entry, { reason: entry.reason })
    }))
  } else if (kind === 'adjustments') {
    rows = adjustments.items.value.map(entry => ({
      id: entry.id,
      head: '调整',
      at: ledgerWhen(entry.at),
      changes: [
        ...entry.counts.flatMap(change => [
          ...(change.paid_before !== change.paid_after ? [{ label: `${change.item.name} 购买`, text: `${change.paid_before} → ${change.paid_after}` }] : []),
          ...(change.gift_before !== change.gift_after ? [{ label: `${change.item.name} 赠送`, text: `${change.gift_before} → ${change.gift_after}` }] : [])
        ]),
        ...(entry.balance ? changedLines([['本金', entry.balance.principal_before, entry.balance.principal_delta, entry.balance.principal_after], ['赠送金', entry.balance.bonus_before, entry.balance.bonus_delta, entry.balance.bonus_after]]) : []),
        ...(entry.expiry_before && entry.expiry_after ? [{ label: '有效期', text: `${entry.expiry_before.expires_on || '不限'} → ${entry.expiry_after.expires_on || '不限'}` }] : []),
        ...(entry.card_type_before && entry.card_type_after ? [{ label: '卡类型', text: `${entry.card_type_before.name} → ${entry.card_type_after.name}` }] : [])
      ],
      meta: ledgerMeta(entry, { reason: entry.reason })
    }))
  } else {
    rows = cardLedger.items.value.map(entry => ({
      id: entry.id,
      head: `${ledgerKinds[entry.kind] || entry.kind}${entry.other_card_id ? `${entry.kind === 'transfer_in' ? '，从' : '，到'}${otherCardName(entry.other_card_id)}` : ''}`,
      at: ledgerWhen(entry.at),
      changes: changedLines([['本金', entry.principal_before, entry.principal_delta, entry.principal_after], ['赠送金', entry.bonus_before, entry.bonus_delta, entry.bonus_after]]),
      meta: ledgerMeta(entry, { note: entry.sales_staff.length ? `业绩归属 ${entry.sales_staff.map(s => s.name).join('、')}` : '', reason: entry.reason })
    }))
  }
  return { ...LEDGER_META[kind], list, rows }
})

const ledgerKinds: Record<string, string> = { open: '开卡', recharge: '充值', adjust: '调整', upgrade: '升级', transfer_out: '转出', transfer_in: '转入', consume: '消费', void: '撤单退回', refund: '退卡', import: '从旧系统导入', aftersale_refund: '售后退回' }

// 流水里一项变动写成「前 + 变动 = 后」（DESIGN.md：储值卡流水的算式保持纯数字）；变动为 0 的项不写，全为 0 时留第一项，免得一条只剩标题。
type ChangeRow = [label: string, before: string | number, delta: string | number, after: string | number]

function changedLines(rows: ChangeRow[]) {
  const lines = rows.map(([label, before, delta, after]) => ({ label, changed: Number(delta) !== 0, text: `${before} + ${delta} = ${after}` }))
  const changed = lines.filter(line => line.changed)
  return changed.length ? changed : lines.slice(0, 1)
}

// 灰字一行：谁经手；营业日和发生时间不是同一天时写记在哪天（补录）；再接各明细自己的说明和原因。
function ledgerMeta(entry: { actor: { name: string }, business_date: string, at: string }, extra: { note?: string, reason?: string | null } = {}) {
  const parts = [`${entry.actor.name} 经手`]
  if (entry.business_date !== storeCalendarDay(entry.at)) parts.push(`记在 ${entry.business_date}`)
  if (extra.note) parts.push(extra.note)
  if (extra.reason) parts.push(`原因：${extra.reason}`)
  return parts.join('，')
}

// 明细的时间：12月7日 13:37，不是今年的加上年份；不写秒。
function ledgerWhen(at: string) {
  const clock = storeClock(at)
  const year = clock.day.slice(0, 4)
  return `${year === storeCalendarDay().slice(0, 4) ? '' : `${year}年`}${clock.month}月${clock.date}日 ${clock.time}`
}

// 转余额的对方卡：卡类型加卡号末 6 位，同一种卡有两张时分得开。
function otherCardName(id: string) {
  const name = cardCards.value.find(card => card.id === id)?.card_type_name ?? '另一张卡'
  return `${name}（${id.slice(-6)}）`
}

// 所有写操作刷新同一组已展开的明细，避免某个弹窗漏掉积分或升级记录。
async function refreshCards() {
  emit('changed')
  await Promise.all([
    cardLoad(),
    ...(ledgerKind.value ? [ledgerLists[ledgerKind.value].reload()] : [])
  ])
}

// 卡的操作：充值常显，其余收进 ··· 菜单，依次是改卡、看记录、退卡。
function canRecharge(card: CustomerCard) {
  return card.status === 'active' && card.kind !== 'count' && can('card.sell')
}

function cardMenu(card: CustomerCard) {
  const live = card.status === 'active'
  return [
    ...(live && can('card.adjust') ? [{ label: '调整', run: () => editAdjustment(card) }] : []),
    ...(live && can('card.sell') && card.kind === 'stored_value' ? [{ label: '升级', run: () => editBalance(card, 'upgrade') }] : []),
    ...(live && can('card.adjust') && card.kind !== 'count' ? [{ label: '转余额', run: () => editBalance(card, 'transfer') }] : []),
    { label: '流水', run: () => showLedger('ledger', card.id) },
    { label: '积分流水', run: () => showLedger('points', card.id) },
    ...(card.items.length ? [{ label: '次数流水', run: () => showLedger('counts', card.id) }] : []),
    { label: '升级记录', run: () => showLedger('upgrades', card.id) },
    { label: '调整记录', run: () => showLedger('adjustments', card.id) },
    ...(live && can('card.adjust') ? [{ label: '退卡', danger: true, run: () => editRefund(card) }] : [])
  ]
}

onMounted(cardLoad)
defineExpose({ open: () => cardEdit(null) })
</script>

<template>
  <!-- 顾客档案右栏的卡：储值余额是大数字，次卡、赠送次数一项一行，退了的收成灰行。流水类明细从右侧滑出。 -->
  <section class="ruled" data-testid="customer-cards">
    <div :data-card="stored.length === 1 ? stored[0]!.id : undefined">
      <div class="flex min-h-7 items-center gap-2">
        <h2 class="me-auto text-lead font-semibold">{{ stored.length ? '储值余额' : '卡项' }}</h2>
        <template v-if="stored.length === 1">
          <UButton v-if="canRecharge(stored[0]!)" size="sm" color="neutral" variant="ghost" @click="cardEdit(stored[0]!)">充值</UButton>
          <MoreMenu :items="cardMenu(stored[0]!)" :aria-label="`${stored[0]!.card_type_name} 的操作`" />
        </template>
        <UButton v-else-if="!active.length && !cardLoading && can('card.sell')" size="sm" color="neutral" variant="ghost" @click="cardEdit(null)">开卡</UButton>
      </div>
      <ListSkeleton v-if="cardLoading && !cardCards.length" :rows="2" />
      <EmptyState v-else-if="!cardCards.length" class="mt-3" title="暂无卡" />

      <p v-if="stored.length" class="mt-1 text-name font-semibold tabular-nums"><MoneyText :value="storedTotal" /></p>
      <div v-for="card in stored" :key="card.id" :data-card="stored.length > 1 ? card.id : undefined" :class="stored.length > 1 ? 'fact' : ''">
        <div class="min-w-0 flex-1 text-sm text-muted tabular-nums">
          <p v-if="stored.length > 1" class="truncate text-base text-default" :title="card.card_type_name">{{ card.card_type_name }}</p>
          <p>本金 {{ yuanFixed(card.principal) }}，赠送金 {{ yuanFixed(card.bonus) }}</p>
          <p>{{ [stored.length === 1 && card.card_type_name, `积分 ${card.points}`, expiryText(card)].filter(Boolean).join('，') }}</p>
          <div v-if="card.items.length" class="mt-2">
            <p v-for="item in card.items" :key="item.item_id" class="count" data-testid="remaining-counts"><span class="me-auto">{{ item.item_name }}</span>{{ ' ' }}<b>剩 {{ item.paid_remaining + item.gift_remaining }} 次</b>{{ ' ' }}<span class="text-meta">购买 {{ item.paid_remaining }}，赠送 {{ item.gift_remaining }}</span></p>
            <p class="text-meta">次数售价 {{ yuanFixed(card.counts_price) }}</p>
          </div>
        </div>
        <template v-if="stored.length > 1">
          <span class="text-base font-medium tabular-nums">{{ yuanFixed(cardSum(card)) }}</span>
          <UButton v-if="canRecharge(card)" size="sm" color="neutral" variant="ghost" @click="cardEdit(card)">充值</UButton>
          <MoreMenu :items="cardMenu(card)" :aria-label="`${card.card_type_name} 的操作`" />
        </template>
      </div>
    </div>

    <div class="facts" :class="counted.length || refunded.length ? 'mt-3' : ''">
      <div v-for="card in counted" :key="card.id" :data-card="card.id" class="fact">
        <div class="min-w-0 flex-1 text-sm">
          <p class="text-muted">{{ [card.card_type_name, expiryText(card)].join('，') }}</p>
          <p v-if="hasInvalidCountBalance(card)" class="text-meta text-error">
            次卡余额异常：本金 {{ yuanFixed(card.principal) }}，赠送金 {{ yuanFixed(card.bonus) }}。
            {{ can('card.adjust') ? '请在「调整」中核对并更正。' : '请联系有调卡权限的同事核对。' }}
          </p>
          <p v-for="item in card.items" :key="item.item_id" class="count" data-testid="remaining-counts"><span class="me-auto text-base text-default">{{ item.item_name }}</span>{{ ' ' }}<b>剩 {{ item.paid_remaining + item.gift_remaining }} 次</b>{{ ' ' }}<span class="text-meta">购买 {{ item.paid_remaining }}，赠送 {{ item.gift_remaining }}</span></p>
          <p v-if="card.items.length" class="text-meta text-muted tabular-nums">次数售价 {{ yuanFixed(card.counts_price) }}</p>
        </div>
        <MoreMenu :items="cardMenu(card)" :aria-label="`${card.card_type_name} 的操作`" />
      </div>
      <div v-for="card in refunded" :key="card.id" :data-card="card.id" class="fact text-muted">
        <span class="min-w-0 flex-1 truncate" :title="card.card_type_name">{{ card.card_type_name }}，已退</span>
        <MoreMenu :items="cardMenu(card)" :aria-label="`${card.card_type_name} 的操作`" />
      </div>
    </div>
  </section>
  <USlideover :open="!!ledgerCard" :title="ledgerTitle" @update:open="v => { if (!v) closeLedgers() }">
    <template #body>
      <!-- 明细一条一块：上行写发生了什么和时间，中间每项变动一行（变动为 0 的不写），下面一行灰字写谁经手、原因。 -->
      <div data-testid="card-history" class="contents">
        <div v-if="activeLedger" :data-testid="activeLedger.testid" class="ledger">
          <ListSkeleton v-if="activeLedger.list.loading.value && !activeLedger.rows.length" :rows="2" />
          <div v-for="entry in activeLedger.rows" :key="entry.id" :data-testid="activeLedger.entryTestid" class="ledger-entry">
            <p class="ledger-head"><span>{{ entry.head }}</span><time>{{ entry.at }}</time></p>
            <dl v-if="entry.changes" class="ledger-changes">
              <template v-for="line in entry.changes" :key="line.label">
                <dt>{{ line.label }}</dt><dd>{{ line.text }}</dd>
              </template>
            </dl>
            <p class="ledger-meta">{{ entry.meta }}</p>
          </div>
          <EmptyState v-if="!activeLedger.list.loading.value && !activeLedger.rows.length" :title="activeLedger.empty" />
          <UButton v-if="activeLedger.list.hasMore.value" :loading="activeLedger.list.loading.value" size="sm" color="neutral" variant="ghost" @click="activeLedger.list.loadMore">加载更多</UButton>
        </div>
      </div>
    </template>
  </USlideover>
  <FormModal
    v-model:open="refundOpen"
    title="退卡"
    submit-label="退卡"
    submit-color="error"
    :loading="refundSaving"
    :disabled="!!refundBlocked"
    :blocked="refundBlocked"
    @submit="saveRefund"
  >
    <p v-if="refundLoading" class="text-sm text-muted">退款计算中…</p>
    <p v-if="refundError" role="alert" class="text-sm text-error">{{ refundError }}</p>
    <template v-if="refundQuote">
      <!-- 退款明细照 Fresha 的金额汇总：左名目右金额，最后一行合计加粗、上方一道线。 -->
      <div class="space-y-2 text-sm tabular-nums">
        <p class="flex justify-between gap-4"><span class="text-muted">剩余本金</span>{{ ' ' }}<span>{{ refundQuote.principal }}</span></p>
        <p class="flex justify-between gap-4"><span class="text-muted">作废的赠送金</span>{{ ' ' }}<span>{{ refundQuote.bonus }}</span></p>
        <p v-for="item in refundQuote.items" :key="item.item.id" class="flex justify-between gap-4"><span class="text-muted">{{ item.item.name }}，购买次数 {{ item.paid_remaining }} × 单次金额 {{ item.unit_price }}</span>{{ ' ' }}<span>{{ item.amount }}</span></p>
        <p v-if="refundQuote.bonus_policy === 'deduct_used'" class="flex justify-between gap-4"><span class="text-muted">扣回赠送金</span>{{ ' ' }}<span>{{ refundQuote.bonus_deducted }}</span></p>
        <p class="flex justify-between gap-4"><span class="text-muted">手续费 {{ refundQuote.fee_percent }}%</span>{{ ' ' }}<span>{{ refundQuote.fee }}</span></p>
        <p data-testid="refund-amount" class="flex justify-between gap-4 border-t border-default pt-3 text-sm font-semibold text-highlighted"><span>退款金额</span>{{ ' ' }}<span>{{ refundQuote.amount }}</span></p>
      </div>
      <UFormField label="退款方式" required><MethodPicker v-model="refundMethod" :items="refundMethods" label="退款方式" /></UFormField>
    </template>
    <template v-if="refundBlocked || refundQuote" #leading>
      <span class="text-meta text-muted tabular-nums">{{ refundBlocked || (Number(refundQuote?.amount) > 0 ? `将退回 ${yuanFixed(refundQuote!.amount)}，退卡后不可恢复` : '退卡后不可恢复') }}</span>
    </template>
  </FormModal>
  <FormModal
    v-model:open="balanceOpen"
    :title="balanceMode === 'upgrade' ? '升级' : '转余额'"
    :submit-label="balanceMode === 'upgrade' ? '升级' : '确认转出'"
    :loading="balanceSaving"
    :blocked="balanceBlocked"
    @submit="saveBalance"
  >
    <template v-if="balanceMode === 'upgrade'">
      <UFormField label="目标卡类型" help="补差价（可为零），有效期不变。"><USelect v-model="balanceTo" :items="balanceTypes.map(t => ({ label: t.name, value: t.id }))" class="w-full" /></UFormField>
    </template>
    <UFormField v-else label="目标卡"><USelect v-model="balanceTo" :items="transferTargets.map(c => ({ label: `${c.card_type_name}，${c.id}`, value: c.id }))" class="w-full" /></UFormField>
    <div class="grid grid-cols-2 gap-4">
      <UFormField label="本金"><UInput v-model="balancePrincipal" inputmode="decimal" class="w-full" /></UFormField>
      <UFormField label="赠送金"><UInput v-model="balanceBonus" inputmode="decimal" class="w-full" /></UFormField>
    </div>
    <UFormField v-if="balanceMode === 'upgrade' && hasDifference" label="业绩归属人"><USelect v-model="balanceSales" multiple :items="balanceStaff.map(s => ({ label: s.name, value: s.id }))" class="w-full" /></UFormField>
    <PaymentEditor v-if="balanceMode === 'upgrade'" v-model="balancePayments" v-model:touched="balancePaymentsTouched" :expected="balancePrincipal" />
    <UFormField v-if="balanceMode === 'transfer'" label="原因" required><UTextarea v-model="balanceReason" :maxlength="200" class="w-full" /></UFormField>
  </FormModal>
  <FormModal
    v-model:open="adjustModal"
    title="调整"
    submit-label="保存"
    :loading="adjustSaving"
    :blocked="adjustBlocked"
    @submit="saveAdjustment"
  >
    <UFormField label="积分"><UInput v-model="adjustPoints" type="number" :min="0" :max="99999999" :step="1" class="w-full" /></UFormField>
    <div v-if="adjustTarget && adjustTarget.kind !== 'count'" class="grid grid-cols-2 gap-4">
      <UFormField label="本金"><UInput v-model="adjustPrincipal" inputmode="decimal" class="w-full" /></UFormField>
      <UFormField label="赠送金"><UInput v-model="adjustBonus" inputmode="decimal" class="w-full" /></UFormField>
    </div>
    <div v-else-if="adjustTarget && hasInvalidCountBalance(adjustTarget)" class="space-y-2">
      <p class="text-sm text-error">次卡不应有余额。请先核对原始单据，确认本金 {{ yuanFixed(adjustTarget.principal) }} 和赠送金 {{ yuanFixed(adjustTarget.bonus) }} 是误记的。</p>
      <UCheckbox v-model="clearCountBalance" label="已核对，保存时将本金和赠送金清零" />
    </div>
    <div v-for="row in adjustCounts" :key="row.item_id" class="grid grid-cols-2 gap-4" data-testid="adjust-count-item">
      <UFormField :label="`${row.name}购买次数`"><UInput v-model="row.paid" type="number" :min="0" /></UFormField>
      <UFormField :label="`${row.name}赠送次数`"><UInput v-model="row.gift" type="number" :min="0" /></UFormField>
    </div>
    <USwitch v-model="adjustUnlimited" label="有效期不限" />
    <UFormField v-if="!adjustUnlimited" label="有效期"><DateInput v-model="adjustExpires" class="w-full" /></UFormField>
    <UFormField label="卡类型"><USelect v-model="adjustType" :items="adjustTypes.map(t => ({ label: t.name, value: t.id }))" class="w-full" /></UFormField>
    <UFormField label="原因" required><UTextarea v-model="adjustReason" :maxlength="200" class="w-full" /></UFormField>
  </FormModal>
  <CardSellModal ref="sell" @saved="refreshCards" />
</template>

<style scoped>
.count {
  display: flex;
  flex-wrap: wrap;
  align-items: baseline;
  column-gap: 8px;
  color: var(--ui-text-muted);
  font-variant-numeric: tabular-nums;
}
.count > b {
  font-weight: 500;
  font-size: var(--text-base);
  color: var(--ui-text);
}
/* 卡明细（侧滑）：一条一块，块之间一道细线。上行事由和时间，中间变动两列（名目灰、算式等宽），下行灰字经手和原因。 */
.ledger {
  display: flex;
  flex-direction: column;
  font-size: var(--text-sm);
}
.ledger-entry {
  padding: 12px 0;
  border-bottom: 1px solid var(--ui-border);
}
.ledger-entry:first-child {
  padding-top: 0;
}
.ledger-entry:last-of-type {
  border-bottom: 0;
}
.ledger-head {
  display: flex;
  align-items: baseline;
  justify-content: space-between;
  gap: 12px;
  font-weight: 500;
  color: var(--ui-text);
}
.ledger-head time {
  flex-shrink: 0;
  font-size: var(--text-meta);
  font-weight: 400;
  font-variant-numeric: tabular-nums;
  color: var(--ui-text-muted);
}
.ledger-changes {
  display: grid;
  grid-template-columns: max-content minmax(0, 1fr);
  column-gap: 12px;
  row-gap: 2px;
  margin-top: 4px;
}
.ledger-changes > dt {
  color: var(--ui-text-muted);
}
.ledger-changes > dd {
  font-variant-numeric: tabular-nums;
}
.ledger-meta {
  margin-top: 4px;
  font-size: var(--text-meta);
  color: var(--ui-text-muted);
}
.ledger > button {
  align-self: flex-start;
  margin-top: 8px;
}
</style>
