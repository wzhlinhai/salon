<script setup lang="ts">
import type { components } from '~/utils/api'

// today 是营业日（顾客详情从 get_settings 取），后端按它校验欠款日期；没取到前不让登记。
const props = defineProps<{ id: string, today: string }>()
const api = useApi()
const toast = useToast()
const { can } = useMe()
type Debt = components['schemas']['Debt']
type Method = components['schemas']['RepayDebtInput']['method']
const debts = ref<Debt[]>([])
const totals = ref<components['schemas']['Totals'] | null>(null)
const loading = ref(false)
const listGuard = useRequestGuard()
const statusNames = { outstanding: '未还清', repaid: '已还清', voided: '已撤单' }
const methodNames: Record<Method, string> = { cash: '现金', unionpay: '银联', wechat: '微信', alipay: '支付宝' }
const methodItems = (Object.keys(methodNames) as Method[]).map(value => ({ label: methodNames[value], value }))

async function load() {
  const current = listGuard.next()
  loading.value = true
  try {
    const { data, error } = await api.POST('/api/ops/list_customer_debts', { body: { customer_id: props.id } })
    if (!current()) return
    if (data) {
      debts.value = data.items
      totals.value = data.totals
    } else toast.add({ title: errorText(error), color: 'error' })
  } finally {
    if (current()) loading.value = false
  }
}

const repayForm = useModalForm()
const { open: repayOpen, saving: repaying } = repayForm
const target = ref<Debt | null>(null)
const amount = ref('')
const method = ref<Method>('cash')

function editRepay(debt: Debt) {
  repayForm.begin(() => {
    target.value = debt
    amount.value = debt.outstanding
    method.value = 'cash'
  })
}

async function repay() {
  if (!target.value) return
  const body = { debt_id: target.value.id, amount: amount.value.trim(), method: method.value }
  await repayForm.save(async (current) => {
    const { data, error } = await api.POST('/api/ops/repay_debt', { body })
    if (!current()) return
    if (data) {
      repayOpen.value = false
      toast.add({ title: `已收还款 ${yuanFixed(body.amount)}`, color: 'success' })
      await load()
    } else toast.add({ title: errorText(error), color: 'error' })
  })
}

// 历史欠款：上线前在旧系统或账本上欠下、不关联单的钱，按导入数据的权限登记。
const historyForm = useModalForm()
const { open: historyOpen, saving: historySaving } = historyForm
const history = reactive({ amount: '', incurredOn: '', note: '' })
// 按钮为什么点不了（DESIGN.md 按钮），写在按钮栏左边。
const historyBlocked = computed(() => {
  if (!history.amount.trim() && !history.incurredOn) return '先填欠款金额和日期'
  if (!history.amount.trim()) return '先填欠款金额'
  if (!history.incurredOn) return '先填欠款日期'
  return ''
})

function editHistory() {
  historyForm.begin(() => {
    Object.assign(history, { amount: '', incurredOn: props.today, note: '' })
  })
}

async function registerHistory() {
  const body = { customer_id: props.id, amount: history.amount.trim(), incurred_on: history.incurredOn, note: history.note.trim() || undefined }
  await historyForm.save(async (current) => {
    const { data, error } = await api.POST('/api/ops/register_historical_debt', { body })
    if (!current()) return
    if (data) {
      historyOpen.value = false
      toast.add({ title: `已登记历史欠款 ${yuanFixed(body.amount)}`, color: 'success' })
      await load()
    } else toast.add({ title: errorText(error), color: 'error' })
  })
}

onMounted(load)
defineExpose({ editHistory })
</script>

<template>
  <!-- 档案右栏：有欠款才出现；登记历史欠款在页头 ··· 菜单里（defineExpose）。 -->
  <section v-if="debts.length" data-testid="debts">
    <div class="flex h-7 items-center gap-2">
      <h2 class="text-base font-semibold text-default">欠款</h2>
      <span v-if="totals && Number(totals.outstanding) > 0" class="ms-auto text-sm text-ink-orange tabular-nums">未还 {{ yuanFixed(totals.outstanding) }}</span>
    </div>
    <div v-for="debt in debts" :key="debt.id" :data-debt="debt.id" class="space-y-1 border-t border-default py-2 text-sm first-of-type:border-t-0" :class="debt.status === 'outstanding' ? '' : 'text-muted'">
      <p class="flex flex-wrap items-center gap-x-2 gap-y-1">
        <span class="tag bg-tag-gray">{{ debt.kind === 'order' ? '挂账' : '历史欠款' }}</span>
        <span class="font-medium tabular-nums">{{ yuanFixed(debt.amount) }}</span>
        <span v-if="debt.status === 'outstanding'" class="tabular-nums text-ink-orange">未还 {{ yuanFixed(debt.outstanding) }}</span>
        <span v-else class="tag bg-tag-gray">{{ statusNames[debt.status] }}</span>
        <span class="ms-auto text-meta text-muted">{{ debt.business_date }}</span>
      </p>
      <p v-if="debt.note" class="text-meta text-muted">{{ debt.note }}</p>
      <p v-for="r in debt.repayments" :key="r.id" class="text-meta text-muted tabular-nums">{{ r.business_date }} 还 {{ yuanFixed(r.amount) }} · {{ methodNames[r.method] }}</p>
      <UButton v-if="can('payment.collect') && debt.status === 'outstanding'" size="sm" color="neutral" variant="ghost" class="-mx-2" :aria-label="`收还款 ${debt.business_date} 未还 ${yuanFixed(debt.outstanding)}`" @click="editRepay(debt)">收还款</UButton>
    </div>
  </section>
  <UModal v-model:open="historyOpen" title="登记历史欠款" description="上线前欠下、不关联单的钱">
    <template #body>
      <div class="space-y-5">
        <UFormField label="欠款金额" required><UInput v-model="history.amount" inputmode="decimal" class="w-full" /></UFormField>
        <UFormField label="欠款日期" required><DateInput v-model="history.incurredOn" :max="today" /></UFormField>
        <UFormField label="备注"><UTextarea v-model="history.note" :maxlength="200" class="w-full" placeholder="例如：旧账本第 3 页" /></UFormField>
      </div>
    </template>
    <template #footer>
      <ModalActions @cancel="historyOpen = false">
        <template v-if="historyBlocked" #leading><span class="text-meta text-muted">{{ historyBlocked }}</span></template>
        <UButton :loading="historySaving" :disabled="!!historyBlocked" :title="historyBlocked || undefined" @click="registerHistory">登记</UButton>
      </ModalActions>
    </template>
  </UModal>
  <UModal v-model:open="repayOpen" title="收还款" :description="target ? `这笔还欠 ${yuanFixed(target.outstanding)}，可以只还一部分` : undefined">
    <template #body>
      <div class="space-y-5">
        <UFormField label="还款金额" required><UInput v-model="amount" inputmode="decimal" class="w-full" /></UFormField>
        <UFormField label="收款方式"><MethodPicker v-model="method" :items="methodItems" label="收款方式" /></UFormField>
      </div>
    </template>
    <template #footer>
      <ModalActions @cancel="repayOpen = false">
        <template v-if="!amount.trim()" #leading><span class="text-meta text-muted">先填还款金额</span></template>
        <UButton :loading="repaying" :disabled="!amount.trim()" :title="amount.trim() ? undefined : '先填还款金额'" @click="repay">收款</UButton>
      </ModalActions>
    </template>
  </UModal>
</template>
