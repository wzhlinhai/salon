<script setup lang="ts">
import type { components } from '~/utils/api'

// 开卡、充值弹窗：顾客档案的卡片区和收银结账时（设计审查 P1-14）共用。
// begin(顾客, 卡)：卡为空是开卡；存好后发 saved，带上这张卡和存好时弹窗还开没开，调用方自己重读卡。
const emit = defineEmits<{ saved: [card: components['schemas']['Card'], stillOpen: boolean] }>()
const api = useApi()
const toast = useToast()

type CustomerCard = components['schemas']['Card']
type Payment = components['schemas']['Payment']

const customerID = ref('')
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

async function begin(customer: string, card: CustomerCard | null) {
  cardForm.begin(() => {
    customerID.value = customer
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

defineExpose({ begin })

// 充值弹窗（样稿 20）：卡面上先写充完的余额，旁边一笔一笔算给顾客看；描述写卡打几折。
const rechargeAfter = computed(() => cardTarget.value ? cents(cardTarget.value.principal) + cents(cardTarget.value.bonus) + cents(cardPrincipal.value) + cents(cardBonus.value) : 0)
const rechargeNote = computed(() => {
  const type = cardTarget.value && cardTypes.value.find(t => t.id === cardTarget.value!.card_type_id)
  return type?.discount_percent && Number(type.discount_percent) < 100 ? `储值 ${Number(type.discount_percent) / 10} 折` : undefined
})

async function cardSave() {
  const id = customerID.value
  const target = cardTarget.value
  const countsOnly = !target && openingType.value?.kind === 'count'
  const body = { principal: countsOnly ? '0.00' : cardPrincipal.value, bonus: countsOnly ? '0.00' : cardBonus.value, sales_staff_ids: [...cardSales.value], payments: cardPayments.value }
  await cardForm.save(async (current) => {
    const { data, error } = target
      ? await api.POST('/api/ops/recharge_card', { body: { ...body, card_id: target.id } })
      : await api.POST('/api/ops/open_card', { body: { ...body, customer_id: id, card_type_id: cardCardType.value } })
    if (!data) {
      if (current()) toast.add({ title: errorText(error), color: 'error' })
      return
    }
    // 弹窗中途关了，钱也已经收了：照样告诉一声、让调用方重读卡。
    const upgradedTo = (data as components['schemas']['RechargeResult']).upgraded_to
    if (upgradedTo) toast.add({ title: `已充值，自动升级为 ${upgradedTo.name}`, color: 'success' })
    else toast.add({ title: target ? '已充值' : '已开卡', color: 'success' })
    const stillOpen = current()
    if (stillOpen) cardModal.value = false
    emit('saved', data, stillOpen)
  })
}
</script>

<template>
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
