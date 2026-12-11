<script setup lang="ts">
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
const cardLoading = ref(false)
const cardListGuard = useRequestGuard()

async function cardLoad() {
  const id = props.id
  const current = cardListGuard.next()
  cardLoading.value = true
  try {
    const { data, error } = await api.POST('/api/ops/list_customer_cards', { body: { customer_id: id } })
    if (!current()) return
    if (data) cardCards.value = data.items
    else toast.add({ title: errorText(error), color: 'error' })
  } finally {
    if (current()) cardLoading.value = false
  }
}

const cardTypes = ref<components['schemas']['CardType'][]>([])
const cardStaff = ref<components['schemas']['StaffOption'][]>([])
const cardForm = useModalForm()
const { open: cardModal, loading: cardOptionsLoading, saving: cardSaving } = cardForm
const cardTarget = ref<CustomerCard | null>(null)
const cardCardType = ref('')
const openingType = computed(() => cardTypes.value.find(t => t.id === cardCardType.value))
const cardPrincipal = ref('0.00')
const cardBonus = ref('0.00')
const cardSales = ref<string[]>([])
const cardPayments = ref<Payment[]>([])
const cardPaymentsTouched = ref(false)
const openingExpected = computed(() => {
  if (cardTarget.value || !openingType.value || openingType.value.kind === 'stored_value') return cardPrincipal.value
  const counts = (openingType.value.items ?? []).reduce((sum, item) => sum + Number(item.unit_price || 0) * Number(item.paid_count || 0), 0)
  return (Number(cardPrincipal.value || 0) + counts).toFixed(2)
})
// 按钮为什么点不了（DESIGN.md 按钮）：按表单从上到下说第一个没填的，写在按钮栏左边。
const cardBlocked = computed(() => {
  if (cardOptionsLoading.value) return '卡类型和员工加载中'
  if (!cardTarget.value && !cardCardType.value) return '先选卡类型'
  if (!cardSales.value.length) return '选业绩归属人'
  return ''
})

async function cardEdit(card: CustomerCard | null) {
  cardForm.begin(() => {
    cardTarget.value = card
    cardPrincipal.value = '0.00'
    cardBonus.value = '0.00'
    cardSales.value = []
    cardPayments.value = []
    cardPaymentsTouched.value = false
    cardCardType.value = ''
    cardTypes.value = []
    cardStaff.value = []
  })
  await cardForm.load(async (current) => {
    const [t, s] = await Promise.all([
      api.POST('/api/ops/list_card_types', { body: {} }),
      api.POST('/api/ops/list_staff_options', { body: {} })
    ])
    if (!current()) return
    if (t.data && s.data) {
      cardTypes.value = t.data.items.filter(t => t.active)
      cardStaff.value = s.data.staff.filter(s => s.active)
    } else toast.add({ title: errorText(t.error ?? s.error), color: 'error' })
  })
}

// 充值弹窗（样稿 20）：卡面上先写充完的余额，旁边一笔一笔算给顾客看；描述写卡打几折。
const rechargeAfter = computed(() => cardTarget.value ? cents(cardTarget.value.principal) + cents(cardTarget.value.bonus) + cents(cardPrincipal.value) + cents(cardBonus.value) : 0)
const rechargeNote = computed(() => {
  const type = cardTarget.value && cardTypes.value.find(t => t.id === cardTarget.value!.card_type_id)
  return type?.discount_percent && Number(type.discount_percent) < 100 ? `储值 ${Number(type.discount_percent) / 10} 折` : undefined
})

async function cardSave() {
  const id = props.id
  const isRecharge = !!cardTarget.value
  const countsOnly = !cardTarget.value && openingType.value?.kind === 'count'
  const body = { principal: countsOnly ? '0.00' : cardPrincipal.value, bonus: countsOnly ? '0.00' : cardBonus.value, sales_staff_ids: [...cardSales.value], payments: cardPayments.value }
  await cardForm.save(async (current) => {
    const { data, error } = cardTarget.value
      ? await api.POST('/api/ops/recharge_card', { body: { ...body, card_id: cardTarget.value.id } })
      : await api.POST('/api/ops/open_card', { body: { ...body, customer_id: id, card_type_id: cardCardType.value } })
    if (!current()) {
      if (data) {
        toast.add({ title: isRecharge ? '已充值' : '已开卡', color: 'success' })
        await refreshCards()
      }
      return
    }
    if (data) {
      const upgradedTo = (data as components['schemas']['RechargeResult']).upgraded_to
      if (upgradedTo) toast.add({ title: `已充值，自动升级为 ${upgradedTo.name}`, color: 'success' })
      else toast.add({ title: cardTarget.value ? '已充值' : '已开卡', color: 'success' })
      cardModal.value = false
      await refreshCards()
    } else toast.add({ title: errorText(error), color: 'error' })
  })
}

const pointsCard = ref('')
const cardPoints = useCursorList(async (beforeId) => {
  const { data, error } = await api.POST('/api/ops/list_card_points', { body: { card_id: pointsCard.value, before_id: beforeId } })
  return { data: data?.entries, error }
})

function showPoints(id: string) {
  closeLedgers()
  pointsCard.value = id
  cardPoints.reload()
}

const cardLedgerCard = ref('')
const cardLedger = useCursorList(async (beforeId) => {
  const { data, error } = await api.POST('/api/ops/list_card_ledger', { body: { card_id: cardLedgerCard.value, before_id: beforeId } })
  return { data: data?.entries, error }
})

function cardShowLedger(id: string) {
  closeLedgers()
  cardLedgerCard.value = id
  cardLedger.reload()
}

const countCard = ref('')
const cardCounts = useCursorList(async (beforeId) => {
  const { data, error } = await api.POST('/api/ops/list_card_counts', { body: { card_id: countCard.value, before_id: beforeId } })
  return { data: data?.entries, error }
})

function showCounts(id: string) {
  closeLedgers()
  countCard.value = id
  cardCounts.reload()
}

const adjustmentCard = ref('')
const adjustments = useCursorList(async (beforeId) => {
  const { data, error } = await api.POST('/api/ops/list_card_adjustments', { body: { card_id: adjustmentCard.value, before_id: beforeId } })
  return { data: data?.entries, error }
})

function showAdjustments(id: string) {
  closeLedgers()
  adjustmentCard.value = id
  adjustments.reload()
}

const adjustForm = useModalForm()
const { open: adjustModal, loading: adjustLoading, saving: adjustSaving } = adjustForm
const adjustTarget = ref<CustomerCard | null>(null)
const adjustPoints = ref(0)
const adjustPrincipal = ref('')
const adjustBonus = ref('')
const adjustExpires = ref('')
const adjustUnlimited = ref(false)
const adjustType = ref('')
const adjustReason = ref('')
const adjustCounts = ref<(components['schemas']['CardCountTarget'] & { name: string })[]>([])
const adjustTypes = ref<components['schemas']['CardType'][]>([])
const adjustBlocked = computed(() => {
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
    adjustExpires.value = card.expires_on || ''
    adjustUnlimited.value = !card.expires_on
    adjustType.value = card.card_type_id
    adjustReason.value = ''
    adjustTypes.value = []
  })
  await adjustForm.load(async (current) => {
    const { data, error } = await api.POST('/api/ops/list_card_types', { body: {} })
    if (!current()) return
    if (data) {
      const kind = data.items.find(t => t.id === card.card_type_id)?.kind
      adjustTypes.value = data.items.filter(t => t.id === card.card_type_id || (t.active && t.kind === kind))
    } else toast.add({ title: errorText(error), color: 'error' })
  })
}

async function saveAdjustment() {
  const card = adjustTarget.value
  if (!card) return
  const body: components['schemas']['AdjustCardInput'] = { card_id: card.id, reason: adjustReason.value.trim() }
  const changedCounts = adjustCounts.value.filter((x) => {
    const old = card.items.find(i => i.item_id === x.item_id)!
    return Number(x.paid) !== old.paid_remaining || Number(x.gift) !== old.gift_remaining
  }).map(x => ({ item_id: x.item_id, paid: Number(x.paid), gift: Number(x.gift) }))
  if (changedCounts.length) body.counts = changedCounts
  if (Number(adjustPoints.value) !== card.points) body.points = Number(adjustPoints.value)
  if (adjustPrincipal.value !== card.principal) body.principal = adjustPrincipal.value
  if (adjustBonus.value !== card.bonus) body.bonus = adjustBonus.value
  const expires = adjustUnlimited.value ? null : adjustExpires.value
  if (expires !== (card.expires_on || null)) body.expiry = { expires_on: expires }
  if (adjustType.value !== card.card_type_id) body.card_type_id = adjustType.value
  await adjustForm.save(async (current) => {
    const { data, error } = await api.POST('/api/ops/adjust_card', { body })
    if (!current()) {
      if (data) await refreshCards()
      return
    }
    if (data) {
      adjustModal.value = false
      await refreshCards()
    } else toast.add({ title: errorText(error), color: 'error' })
  })
}

// 升级与转余额
const upgradeCardID = ref('')
const upgrades = useCursorList(async (beforeId) => {
  const { data, error } = await api.POST('/api/ops/list_card_upgrades', { body: { card_id: upgradeCardID.value, before_id: beforeId } })
  return { data: data?.entries, error }
})

function showUpgrades(id: string) {
  closeLedgers()
  upgradeCardID.value = id
  upgrades.reload()
}

const balanceForm = useModalForm()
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
    if (!balanceTo.value) return '先选目标卡类型'
    if (hasDifference.value && !balanceSales.value.length) return '选业绩归属人'
    return ''
  }
  if (!balanceTo.value) return '先选目标卡'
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
      api.POST('/api/ops/list_staff_options', { body: {} })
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
  await balanceForm.save(async (current) => {
    const { data, error } = balanceMode.value === 'upgrade'
      ? await api.POST('/api/ops/upgrade_card', { body: { ...amounts, card_id: card.id, to_type_id: balanceTo.value, sales_staff_ids: hasDifference.value ? [...balanceSales.value] : [], payments: balancePayments.value } })
      : await api.POST('/api/ops/transfer_card_balance', { body: { ...amounts, from_card_id: card.id, to_card_id: balanceTo.value, reason: balanceReason.value.trim() } })
    if (!current()) {
      if (data) await refreshCards()
      return
    }
    if (data) {
      balanceOpen.value = false
      await refreshCards()
    } else toast.add({ title: errorText(error), color: 'error' })
  })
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
const refundMethods: { label: string, value: NonNullable<typeof refundMethod.value> }[] = [{ label: '现金', value: 'cash' }, { label: '银联', value: 'unionpay' }, { label: '微信', value: 'wechat' }, { label: '支付宝', value: 'alipay' }]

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
const ledgerCard = computed(() => upgradeCardID.value || pointsCard.value || countCard.value || adjustmentCard.value || cardLedgerCard.value)
const ledgerTitle = computed(() => {
  const name = cardCards.value.find(card => card.id === ledgerCard.value)?.card_type_name ?? '卡'
  const kind = upgradeCardID.value ? '升级记录' : pointsCard.value ? '积分流水' : countCard.value ? '次数流水' : adjustmentCard.value ? '调整记录' : '流水'
  return `${name} · ${kind}`
})

function closeLedgers() {
  upgradeCardID.value = ''
  pointsCard.value = ''
  countCard.value = ''
  adjustmentCard.value = ''
  cardLedgerCard.value = ''
}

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
  return parts.join(' · ')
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
    ...(pointsCard.value ? [cardPoints.reload()] : []),
    ...(cardLedgerCard.value ? [cardLedger.reload()] : []),
    ...(countCard.value ? [cardCounts.reload()] : []),
    ...(adjustmentCard.value ? [adjustments.reload()] : []),
    ...(upgradeCardID.value ? [upgrades.reload()] : [])
  ])
}

// 卡的操作（DESIGN.md 行内操作）：充值常显，其余收进 ··· 菜单，分成改卡、看记录、退卡三组。
function canRecharge(card: CustomerCard) {
  return card.status === 'active' && card.kind !== 'count' && can('card.sell')
}

function cardMenu(card: CustomerCard) {
  const active = card.status === 'active'
  const change = [
    ...(active && can('card.adjust') ? [{ label: '调整', icon: 'i-lucide-sliders-horizontal', onSelect: () => editAdjustment(card) }] : []),
    ...(active && can('card.sell') && card.kind === 'stored_value' ? [{ label: '升级', icon: 'i-lucide-arrow-up-circle', onSelect: () => editBalance(card, 'upgrade') }] : []),
    ...(active && can('card.adjust') ? [{ label: '转余额', icon: 'i-lucide-arrow-right-left', onSelect: () => editBalance(card, 'transfer') }] : [])
  ]
  const records = [
    { label: '流水', icon: 'i-lucide-receipt-text', onSelect: () => cardShowLedger(card.id) },
    { label: '积分流水', icon: 'i-lucide-star', onSelect: () => showPoints(card.id) },
    ...(card.items.length ? [{ label: '次数流水', icon: 'i-lucide-list-ordered', onSelect: () => showCounts(card.id) }] : []),
    { label: '升级记录', icon: 'i-lucide-history', onSelect: () => showUpgrades(card.id) },
    { label: '调整记录', icon: 'i-lucide-file-clock', onSelect: () => showAdjustments(card.id) }
  ]
  const refund = active && can('card.adjust') ? [{ label: '退卡', icon: 'i-lucide-undo-2', color: 'error' as const, onSelect: () => editRefund(card) }] : []
  return [change, records, refund].filter(group => group.length)
}

onMounted(cardLoad)
</script>

<template>
  <!-- 档案右栏的卡（layout.md）：每张有效的卡画成一张卡面，储值卡写余额、次卡写剩几次；退了的收成一行灰字。流水类明细从右侧滑出。 -->
  <section data-testid="customer-cards">
    <div class="flex h-7 items-center gap-2">
      <h2 class="text-meta text-muted">卡</h2>
      <UButton v-if="can('card.sell')" size="sm" color="neutral" variant="ghost" class="ms-auto -me-2" @click="cardEdit(null)">开卡</UButton>
    </div>
    <ListSkeleton v-if="cardLoading && !cardCards.length" :rows="2" />
    <p v-else-if="!cardCards.length" class="text-sm text-dimmed">暂无卡</p>
    <div class="space-y-3">
      <div
        v-for="card in cardCards"
        :key="card.id"
        :data-card="card.id"
        class="text-sm"
        :class="card.status === 'active' ? ['card-face', card.kind === 'count' ? 'bg-tag-blue' : 'bg-tag-pink'] : 'flex items-center gap-2 text-muted'"
      >
        <template v-if="card.status === 'active'">
          <div class="flex items-start gap-2">
            <p class="min-w-0 flex-1 truncate text-meta" :title="card.card_type_name">{{ card.card_type_name }}</p>
            <UDropdownMenu :items="cardMenu(card)" :content="{ align: 'end' }">
              <UButton size="sm" color="neutral" variant="ghost" icon="i-lucide-ellipsis" class="-me-2 -mt-1" :aria-label="`${card.card_type_name} 的操作`" />
            </UDropdownMenu>
          </div>
          <template v-if="card.kind !== 'count'">
            <p class="mt-3 text-meta text-toned">余额</p>
            <p class="figure tabular-nums">{{ yuan((cents(card.principal) + cents(card.bonus)) / 100) }}</p>
            <p class="text-meta text-toned tabular-nums">本金 {{ yuanFixed(card.principal) }} · 赠送金 {{ yuanFixed(card.bonus) }} · 积分 {{ card.points }}</p>
          </template>
          <div v-if="card.items.length" class="mt-3 space-y-0.5">
            <p v-for="item in card.items" :key="item.item_id" data-testid="remaining-counts" class="tabular-nums">
              {{ item.item_name }} 剩 <span class="figure">{{ item.paid_remaining + item.gift_remaining }}</span> 次<span class="text-meta text-toned"> · 购买 {{ item.paid_remaining }} · 赠送 {{ item.gift_remaining }}</span>
            </p>
            <p class="text-meta text-toned">次数售价 {{ yuanFixed(card.counts_price) }}</p>
          </div>
          <div class="mt-2 flex items-center gap-2">
            <span class="text-meta text-toned">有效期 {{ card.expires_on || '不限' }}</span>
            <UButton v-if="canRecharge(card)" size="sm" color="neutral" variant="outline" class="ms-auto bg-white" @click="cardEdit(card)">充值</UButton>
          </div>
        </template>
        <template v-else>
          <span class="tag bg-tag-gray">已退</span>
          <span class="min-w-0 flex-1 truncate" :title="card.card_type_name">{{ card.card_type_name }}</span>
          <UDropdownMenu :items="cardMenu(card)" :content="{ align: 'end' }">
            <UButton size="sm" color="neutral" variant="ghost" icon="i-lucide-ellipsis" class="-me-2" :aria-label="`${card.card_type_name} 的操作`" />
          </UDropdownMenu>
        </template>
      </div>
    </div>
  </section>
  <USlideover :open="!!ledgerCard" :title="ledgerTitle" @update:open="v => { if (!v) closeLedgers() }">
    <template #body>
      <!-- 明细一条一块：上行写发生了什么和时间，中间每项变动一行（变动为 0 的不写），下面一行灰字写谁经手、原因。 -->
      <div data-testid="card-history" class="contents">
        <div v-if="upgradeCardID" data-testid="card-upgrades" class="ledger">
          <ListSkeleton v-if="upgrades.loading.value && !upgrades.items.value.length" :rows="2" />
          <div v-for="entry in upgrades.items.value" :key="entry.id" data-testid="card-upgrade-entry" class="ledger-entry">
            <p class="ledger-head"><span>{{ entry.type_before.name }} → {{ entry.type_after.name }}</span><time>{{ ledgerWhen(entry.at) }}</time></p>
            <p class="ledger-meta">{{ ledgerMeta(entry, { note: entry.trigger === 'auto' ? '自动升级' : '手动升级' }) }}</p>
          </div>
          <p v-if="!upgrades.loading.value && !upgrades.items.value.length" class="text-muted">暂无升级记录</p>
          <UButton v-if="upgrades.hasMore.value" :loading="upgrades.loading.value" size="sm" color="neutral" variant="ghost" @click="upgrades.loadMore">加载更多</UButton>
        </div>
        <div v-if="pointsCard" data-testid="card-points" class="ledger">
          <ListSkeleton v-if="cardPoints.loading.value && !cardPoints.items.value.length" :rows="2" />
          <div v-for="entry in cardPoints.items.value" :key="entry.id" data-testid="card-points-entry" class="ledger-entry">
            <p class="ledger-head"><span>{{ ledgerKinds[entry.kind] || entry.kind }}</span><time>{{ ledgerWhen(entry.at) }}</time></p>
            <dl class="ledger-changes"><dt>积分</dt><dd>{{ entry.before }} + {{ entry.delta }} = {{ entry.after }}</dd></dl>
            <p class="ledger-meta">{{ ledgerMeta(entry, { reason: entry.reason }) }}</p>
          </div>
          <p v-if="!cardPoints.loading.value && !cardPoints.items.value.length" class="text-muted">暂无积分流水</p>
          <UButton v-if="cardPoints.hasMore.value" :loading="cardPoints.loading.value" size="sm" color="neutral" variant="ghost" @click="cardPoints.loadMore">加载更多</UButton>
        </div>
        <div v-if="countCard" data-testid="card-counts" class="ledger">
          <ListSkeleton v-if="cardCounts.loading.value && !cardCounts.items.value.length" :rows="2" />
          <div v-for="entry in cardCounts.items.value" :key="entry.id" data-testid="card-count-entry" class="ledger-entry">
            <p class="ledger-head"><span>{{ ledgerKinds[entry.kind] || entry.kind }} · {{ entry.item.name }}</span><time>{{ ledgerWhen(entry.at) }}</time></p>
            <dl class="ledger-changes">
              <template v-for="line in changedLines([['购买', entry.paid_before, entry.paid_delta, entry.paid_after], ['赠送', entry.gift_before, entry.gift_delta, entry.gift_after]])" :key="line.label">
                <dt>{{ line.label }}</dt><dd>{{ line.text }}</dd>
              </template>
            </dl>
            <p class="ledger-meta">{{ ledgerMeta(entry, { reason: entry.reason }) }}</p>
          </div>
          <p v-if="!cardCounts.loading.value && !cardCounts.items.value.length" class="text-muted">暂无次数流水</p>
          <UButton v-if="cardCounts.hasMore.value" :loading="cardCounts.loading.value" size="sm" color="neutral" variant="ghost" @click="cardCounts.loadMore">加载更多</UButton>
        </div>
        <div v-if="adjustmentCard" data-testid="card-adjustments" class="ledger">
          <ListSkeleton v-if="adjustments.loading.value && !adjustments.items.value.length" :rows="2" />
          <div v-for="entry in adjustments.items.value" :key="entry.id" data-testid="card-adjustment-entry" class="ledger-entry">
            <p class="ledger-head"><span>调整</span><time>{{ ledgerWhen(entry.at) }}</time></p>
            <dl class="ledger-changes">
              <template v-for="change in entry.counts" :key="change.id">
                <template v-if="change.paid_before !== change.paid_after"><dt>{{ change.item.name }} 购买</dt><dd>{{ change.paid_before }} → {{ change.paid_after }}</dd></template>
                <template v-if="change.gift_before !== change.gift_after"><dt>{{ change.item.name }} 赠送</dt><dd>{{ change.gift_before }} → {{ change.gift_after }}</dd></template>
              </template>
              <template v-if="entry.balance">
                <template v-for="line in changedLines([['本金', entry.balance.principal_before, entry.balance.principal_delta, entry.balance.principal_after], ['赠送金', entry.balance.bonus_before, entry.balance.bonus_delta, entry.balance.bonus_after]])" :key="line.label">
                  <dt>{{ line.label }}</dt><dd>{{ line.text }}</dd>
                </template>
              </template>
              <template v-if="entry.expiry_before && entry.expiry_after"><dt>有效期</dt><dd>{{ entry.expiry_before.expires_on || '不限' }} → {{ entry.expiry_after.expires_on || '不限' }}</dd></template>
              <template v-if="entry.card_type_before && entry.card_type_after"><dt>卡类型</dt><dd>{{ entry.card_type_before.name }} → {{ entry.card_type_after.name }}</dd></template>
            </dl>
            <p class="ledger-meta">{{ ledgerMeta(entry, { reason: entry.reason }) }}</p>
          </div>
          <p v-if="!adjustments.loading.value && !adjustments.items.value.length" class="text-muted">暂无调整记录</p>
          <UButton v-if="adjustments.hasMore.value" :loading="adjustments.loading.value" size="sm" color="neutral" variant="ghost" @click="adjustments.loadMore">加载更多</UButton>
        </div>
        <div v-if="cardLedgerCard" data-testid="card-ledger" class="ledger">
          <ListSkeleton v-if="cardLedger.loading.value && !cardLedger.items.value.length" :rows="2" />
          <div v-for="entry in cardLedger.items.value" :key="entry.id" data-testid="card-ledger-entry" class="ledger-entry">
            <p class="ledger-head">
              <span>{{ ledgerKinds[entry.kind] || entry.kind }}<template v-if="entry.other_card_id">{{ entry.kind === 'transfer_in' ? ' · 从' : ' · 到' }}{{ otherCardName(entry.other_card_id) }}</template></span>
              <time>{{ ledgerWhen(entry.at) }}</time>
            </p>
            <dl class="ledger-changes">
              <template v-for="line in changedLines([['本金', entry.principal_before, entry.principal_delta, entry.principal_after], ['赠送金', entry.bonus_before, entry.bonus_delta, entry.bonus_after]])" :key="line.label">
                <dt>{{ line.label }}</dt><dd>{{ line.text }}</dd>
              </template>
            </dl>
            <p class="ledger-meta">{{ ledgerMeta(entry, { note: entry.sales_staff.length ? `业绩归属 ${entry.sales_staff.map(s => s.name).join('、')}` : '', reason: entry.reason }) }}</p>
          </div>
          <p v-if="!cardLedger.loading.value && !cardLedger.items.value.length" class="text-muted">暂无流水</p>
          <UButton v-if="cardLedger.hasMore.value" :loading="cardLedger.loading.value" size="sm" color="neutral" variant="ghost" @click="cardLedger.loadMore">加载更多</UButton>
        </div>
      </div>
    </template>
  </USlideover>
  <UModal v-model:open="refundOpen" title="退卡">
    <template #body>
      <div class="space-y-5">
        <p v-if="refundLoading" class="text-sm text-muted">退款计算中…</p>
        <p v-if="refundError" role="alert" class="text-sm text-error">{{ refundError }}</p>
        <template v-if="refundQuote">
          <!-- 退款明细照 Fresha 的金额汇总：左名目右金额，最后一行合计加粗、上方一道线。 -->
          <div class="space-y-2 text-sm tabular-nums">
            <p class="flex justify-between gap-4"><span class="text-muted">剩余本金</span>{{ ' ' }}<span>{{ refundQuote.principal }}</span></p>
            <p class="flex justify-between gap-4"><span class="text-muted">作废的赠送金</span>{{ ' ' }}<span>{{ refundQuote.bonus }}</span></p>
            <p v-for="item in refundQuote.items" :key="item.item.id" class="flex justify-between gap-4"><span class="text-muted">{{ item.item.name }} · 购买次数 {{ item.paid_remaining }} × 单次金额 {{ item.unit_price }}</span>{{ ' ' }}<span>{{ item.amount }}</span></p>
            <p v-if="refundQuote.bonus_policy === 'deduct_used'" class="flex justify-between gap-4"><span class="text-muted">扣回赠送金</span>{{ ' ' }}<span>{{ refundQuote.bonus_deducted }}</span></p>
            <p class="flex justify-between gap-4"><span class="text-muted">手续费 {{ refundQuote.fee_percent }}%</span>{{ ' ' }}<span>{{ refundQuote.fee }}</span></p>
            <p data-testid="refund-amount" class="flex justify-between gap-4 border-t border-default pt-3 text-sm font-semibold text-highlighted"><span>退款金额</span>{{ ' ' }}<span>{{ refundQuote.amount }}</span></p>
          </div>
          <UFormField label="退款方式" required><MethodPicker v-model="refundMethod" :items="refundMethods" label="退款方式" /></UFormField>
        </template>
      </div>
    </template>
    <template #footer>
      <ModalActions @cancel="refundOpen = false">
        <template v-if="refundBlocked" #leading><span class="text-meta text-muted">{{ refundBlocked }}</span></template>
        <UButton :loading="refundSaving" :disabled="!!refundBlocked" :title="refundBlocked || undefined" @click="saveRefund">退卡</UButton>
      </ModalActions>
    </template>
  </UModal>
  <UModal v-model:open="balanceOpen" :title="balanceMode === 'upgrade' ? '升级' : '转余额'">
    <template #body>
      <div class="space-y-5">
        <template v-if="balanceMode === 'upgrade'">
          <UFormField label="目标卡类型" help="补差价（可为零），有效期不变。"><USelect v-model="balanceTo" :items="balanceTypes.map(t => ({ label: t.name, value: t.id }))" class="w-full" /></UFormField>
        </template>
        <UFormField v-else label="目标卡"><USelect v-model="balanceTo" :items="transferTargets.map(c => ({ label: `${c.card_type_name} · ${c.id}`, value: c.id }))" class="w-full" /></UFormField>
        <div class="grid grid-cols-2 gap-4">
          <UFormField label="本金"><UInput v-model="balancePrincipal" inputmode="decimal" class="w-full" /></UFormField>
          <UFormField label="赠送金"><UInput v-model="balanceBonus" inputmode="decimal" class="w-full" /></UFormField>
        </div>
        <UFormField v-if="balanceMode === 'upgrade' && hasDifference" label="业绩归属人"><USelect v-model="balanceSales" multiple :items="balanceStaff.map(s => ({ label: s.name, value: s.id }))" class="w-full" /></UFormField>
        <PaymentEditor v-if="balanceMode === 'upgrade'" v-model="balancePayments" v-model:touched="balancePaymentsTouched" :expected="balancePrincipal" />
        <UFormField v-if="balanceMode === 'transfer'" label="原因" required><UTextarea v-model="balanceReason" :maxlength="200" class="w-full" /></UFormField>
      </div>
    </template>
    <template #footer>
      <ModalActions @cancel="balanceOpen = false">
        <template v-if="balanceBlocked" #leading><span class="text-meta text-muted">{{ balanceBlocked }}</span></template>
        <UButton :loading="balanceSaving" :disabled="!!balanceBlocked" :title="balanceBlocked || undefined" @click="saveBalance">{{ balanceMode === 'upgrade' ? '升级' : '确认转出' }}</UButton>
      </ModalActions>
    </template>
  </UModal>
  <UModal v-model:open="adjustModal" title="调整">
    <template #body>
      <div class="space-y-5">
        <UFormField label="积分"><UInput v-model="adjustPoints" type="number" :min="0" :max="99999999" :step="1" class="w-full" /></UFormField>
        <div class="grid grid-cols-2 gap-4">
          <UFormField label="本金"><UInput v-model="adjustPrincipal" inputmode="decimal" class="w-full" /></UFormField>
          <UFormField label="赠送金"><UInput v-model="adjustBonus" inputmode="decimal" class="w-full" /></UFormField>
        </div>
        <div v-for="row in adjustCounts" :key="row.item_id" class="grid grid-cols-2 gap-4" data-testid="adjust-count-item">
          <UFormField :label="`${row.name}购买次数`"><UInput v-model="row.paid" type="number" :min="0" /></UFormField>
          <UFormField :label="`${row.name}赠送次数`"><UInput v-model="row.gift" type="number" :min="0" /></UFormField>
        </div>
        <USwitch v-model="adjustUnlimited" label="有效期不限" />
        <UFormField v-if="!adjustUnlimited" label="有效期"><DateInput v-model="adjustExpires" class="w-full" /></UFormField>
        <UFormField label="卡类型"><USelect v-model="adjustType" :items="adjustTypes.map(t => ({ label: t.name, value: t.id }))" class="w-full" /></UFormField>
        <UFormField label="原因" required><UTextarea v-model="adjustReason" :maxlength="200" class="w-full" /></UFormField>
      </div>
    </template>
    <template #footer>
      <ModalActions @cancel="adjustModal = false">
        <template v-if="adjustBlocked" #leading><span class="text-meta text-muted">{{ adjustBlocked }}</span></template>
        <UButton :loading="adjustSaving" :disabled="!!adjustBlocked" :title="adjustBlocked || undefined" @click="saveAdjustment">保存</UButton>
      </ModalActions>
    </template>
  </UModal>
  <UModal v-model:open="cardModal" :title="cardTarget ? `充值 · ${cardTarget.card_type_name}` : '开卡'" :description="rechargeNote">
    <template #body>
      <div class="space-y-5">
        <UFormField v-if="!cardTarget" label="卡类型"><USelect v-model="cardCardType" :items="cardTypes.map(t => ({ label: t.name, value: t.id }))" class="w-full" /></UFormField>
        <div v-if="cardTarget" class="flex items-center gap-4" data-testid="recharge-preview">
          <div class="card-face w-44 shrink-0 bg-tag-pink">
            <p class="text-meta text-toned">充值后余额</p>
            <p class="figure tabular-nums">{{ yuan(money(rechargeAfter)) }}</p>
          </div>
          <div class="space-y-1 text-meta text-muted tabular-nums">
            <p>现在 {{ yuan(money(cents(cardTarget.principal) + cents(cardTarget.bonus))) }}</p>
            <p>充 {{ yuan(cardPrincipal) }}<template v-if="cents(cardBonus)"> 送 {{ yuan(cardBonus) }}</template></p>
            <p>= {{ yuan(money(rechargeAfter)) }}</p>
          </div>
        </div>
        <UFormField v-if="cardTarget" label="充值金额">
          <AmountField v-model="cardPrincipal" label="本金" />
        </UFormField>
        <div v-if="cardTarget" class="grid grid-cols-2 gap-4">
          <UFormField label="赠送金"><UInput v-model="cardBonus" inputmode="decimal" class="w-full" /></UFormField>
        </div>
        <div v-else-if="openingType?.kind !== 'count'" class="grid grid-cols-2 gap-4">
          <UFormField label="本金"><UInput v-model="cardPrincipal" inputmode="decimal" class="w-full" /></UFormField>
          <UFormField label="赠送金"><UInput v-model="cardBonus" inputmode="decimal" class="w-full" /></UFormField>
        </div>
        <p v-for="item in openingType?.items ?? []" :key="item.item_id" class="text-sm">{{ item.item_name }} · 购买 {{ item.paid_count }} · 赠送 {{ item.gift_count }} · 单次金额 {{ item.unit_price }}</p>
        <UFormField label="业绩归属人"><USelect v-model="cardSales" multiple :items="cardStaff.map(s => ({ label: s.name, value: s.id }))" class="w-full" /></UFormField>
        <PaymentEditor v-model="cardPayments" v-model:touched="cardPaymentsTouched" :expected="openingExpected" />
      </div>
    </template>
    <template #footer>
      <ModalActions @cancel="cardModal = false">
        <template v-if="cardBlocked" #leading><span class="text-meta text-muted">{{ cardBlocked }}</span></template>
        <UButton :loading="cardSaving" :disabled="!!cardBlocked" :title="cardBlocked || undefined" @click="cardSave">{{ cardTarget ? `收 ${yuan(cardPrincipal)}` : '开卡' }}</UButton>
      </ModalActions>
    </template>
  </UModal>
</template>

<style scoped>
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
