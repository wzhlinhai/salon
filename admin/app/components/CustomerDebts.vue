<script setup lang="ts">
import { paymentLabel } from '~/utils/paymentLabels'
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
const listAction = useGuardedAction()
const statusNames = { outstanding: '未还清', repaid: '已还清', voided: '已撤单' }
const methodNames: Record<Method, string> = { cash: paymentLabel('cash'), unionpay: paymentLabel('unionpay'), wechat: paymentLabel('wechat'), alipay: paymentLabel('alipay') }
const methodItems = (Object.keys(methodNames) as Method[]).map(value => ({ label: methodNames[value], value }))

async function load() {
  await listAction.post(
    () => api.POST('/api/ops/list_customer_debts', { body: { customer_id: props.id } }),
    (data) => {
      debts.value = data.items
      totals.value = data.totals
    }
  )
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
  await repayForm.post(
    () => api.POST('/api/ops/repay_debt', { body }),
    async () => {
      repayOpen.value = false
      toast.add({ title: `已收还款 ${yuanFixed(body.amount)}`, color: 'success' })
      await load()
    }
  )
}

// 历史欠款：上线前在旧系统或账本上欠下、不关联单的钱，按导入数据的权限登记。
const historyForm = useModalForm()
const { open: historyOpen, saving: historySaving } = historyForm
const history = reactive({ amount: '', incurredOn: '', note: '' })
// 按钮为什么点不了（DESIGN.md 按钮），写在按钮栏左边。
const historyBlocked = computed(() => {
  if (!history.amount.trim() && !history.incurredOn) return '请填写欠款金额和日期'
  if (!history.amount.trim()) return '请填写欠款金额'
  if (!history.incurredOn) return '请填写欠款日期'
  return ''
})

function editHistory() {
  historyForm.begin(() => {
    Object.assign(history, { amount: '', incurredOn: props.today, note: '' })
  })
}

async function registerHistory() {
  const body = { customer_id: props.id, amount: history.amount.trim(), incurred_on: history.incurredOn, note: history.note.trim() || undefined }
  await historyForm.post(
    () => api.POST('/api/ops/register_historical_debt', { body }),
    async () => {
      historyOpen.value = false
      toast.add({ title: `已登记历史欠款 ${yuanFixed(body.amount)}`, color: 'success' })
      await load()
    }
  )
}

onMounted(load)
defineExpose({ editHistory })
</script>

<template>
  <!-- 档案右栏：有欠款才出现；登记历史欠款在页头 ··· 菜单里（defineExpose）。 -->
  <section v-if="debts.length" data-testid="debts">
    <div class="flex min-h-7 items-center gap-2">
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
      <UButton v-if="can('payment.collect') && debt.status === 'outstanding'" size="sm" color="neutral" variant="ghost" icon="i-lucide-banknote" class="-mx-2" :aria-label="`收还款 ${debt.business_date} 未还 ${yuanFixed(debt.outstanding)}`" @click="editRepay(debt)">收还款</UButton>
    </div>
  </section>
  <FormModal v-model:open="historyOpen" title="登记历史欠款" description="系统上线前产生、无关联订单的欠款" submit-label="登记" :loading="historySaving" :blocked="historyBlocked" @submit="registerHistory">
    <UFormField label="欠款金额" required><UInput v-model="history.amount" inputmode="decimal" class="w-full" /></UFormField>
    <UFormField label="欠款日期" required><DateInput v-model="history.incurredOn" :max="today" /></UFormField>
    <UFormField label="备注"><UTextarea v-model="history.note" :maxlength="200" class="w-full" placeholder="例如：旧账本第 3 页" /></UFormField>
  </FormModal>
  <FormModal v-model:open="repayOpen" title="收还款" :description="target ? `剩余欠款 ${yuanFixed(target.outstanding)}，可部分还款` : undefined" submit-label="收款" :loading="repaying" :blocked="amount.trim() ? '' : '请填写还款金额'" @submit="repay">
    <UFormField label="还款金额" required><UInput v-model="amount" inputmode="decimal" class="w-full" /></UFormField>
    <UFormField label="收款方式"><MethodPicker v-model="method" :items="methodItems" label="收款方式" /></UFormField>
  </FormModal>
</template>
