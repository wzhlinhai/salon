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
const kept = useKept('customer-debts', { debts, totals }, () => [props.id])
const owing = computed(() => debts.value.filter(debt => debt.status === 'outstanding'))
const closed = computed(() => debts.value.filter(debt => debt.status !== 'outstanding'))
const showClosed = ref(false)
const statusNames = { outstanding: '未还清', repaid: '已还清', voided: '已撤单' }
const methodNames: Record<Method, string> = { cash: paymentLabel('cash'), unionpay: paymentLabel('unionpay'), wechat: paymentLabel('wechat'), alipay: paymentLabel('alipay') }
const methodItems = (Object.keys(methodNames) as Method[]).map(value => ({ label: methodNames[value], value }))

function debtMeta(debt: Debt) {
  return [debt.business_date, debt.outstanding !== debt.amount && `原欠 ${yuanFixed(debt.amount)}`, debt.note].filter(Boolean).join('，')
}

const repaidText = (r: Debt['repayments'][number]) => `${r.business_date} 还 ${yuanFixed(r.amount)}，${methodNames[r.method]}`

async function load() {
  await listAction.post(
    () => api.POST('/api/ops/list_customer_debts', { body: { customer_id: props.id } }),
    (data) => {
      debts.value = data.items
      totals.value = data.totals
      kept.save()
    },
    { onError: kept.drop }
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
  <!-- 顾客档案右栏：有欠款才出现，未还清的一笔一行，还清的收起。登记历史欠款在页头「更多」里（defineExpose）。 -->
  <section v-if="debts.length" class="facts" data-testid="debts" aria-label="欠款">
    <div v-for="debt in owing" :key="debt.id" :data-debt="debt.id" class="fact">
      <div class="min-w-0 flex-1">
        <p class="text-muted">{{ debt.kind === 'order' ? '挂账' : '历史欠款' }}</p>
        <p class="text-meta wrap-anywhere text-muted tabular-nums">{{ debtMeta(debt) }}</p>
        <p v-for="r in debt.repayments" :key="r.id" class="text-meta text-muted tabular-nums">{{ repaidText(r) }}</p>
      </div>
      <span class="text-base font-medium tabular-nums">未还 {{ yuanFixed(debt.outstanding) }}</span>
      <UButton v-if="can('payment.collect')" size="sm" color="neutral" variant="ghost" :aria-label="`收还款 ${debt.business_date} 未还 ${yuanFixed(debt.outstanding)}`" @click="editRepay(debt)">收款</UButton>
    </div>
    <p v-if="owing.length > 1 && totals" class="fact justify-between"><span class="text-muted">欠款合计</span><span class="text-base font-medium tabular-nums">未还 {{ yuanFixed(totals.outstanding) }}</span></p>
    <template v-if="closed.length">
      <button type="button" class="unfold" :aria-expanded="showClosed" @click="showClosed = !showClosed">{{ showClosed ? '收起已结清欠款' : `已结清欠款 ${closed.length} 笔` }}</button>
      <FoldBox>
        <div v-if="showClosed">
          <div v-for="debt in closed" :key="debt.id" :data-debt="debt.id" class="fact text-muted">
            <div class="min-w-0 flex-1">
              <p>{{ debt.kind === 'order' ? '挂账' : '历史欠款' }}，{{ statusNames[debt.status] }}</p>
              <p class="text-meta wrap-anywhere tabular-nums">{{ [debt.business_date, debt.note].filter(Boolean).join('，') }}</p>
              <p v-for="r in debt.repayments" :key="r.id" class="text-meta tabular-nums">{{ repaidText(r) }}</p>
            </div>
            <span class="tabular-nums">{{ yuanFixed(debt.amount) }}</span>
          </div>
        </div>
      </FoldBox>
    </template>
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
