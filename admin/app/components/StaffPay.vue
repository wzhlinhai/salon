<script setup lang="ts">
import type { components } from '~/utils/api'
import type { StripItem } from '~/components/FigureStrip.vue'
import { LOG_PAGE_SIZE } from '~/utils/paging'

// 一个人一个月的工资：一行一项写怎么加出来的，加减项直接排在里面，最后一行是合计；底薪、加减项就在这里改。合计也交给页面顶上的数字条。
type Schema = components['schemas']
const props = defineProps<{ month: string, staffId: string }>()
const figures = defineModel<StripItem[]>('figures')
const api = useApi()
const toast = useToast()

const payroll = shallowRef<Schema['Payroll']>()
const salaries = shallowRef<Schema['StaffBaseSalary'][]>([])
const salary = computed(() => salaries.value.find(e => e.staff.id === props.staffId)?.base_salary)
// 工资表和底薪一读就是全店的，看过一位，再看同一个月的另一位也先有数。
const kept = useKept('payroll', { payroll, salaries }, () => [props.month])
const loadError = ref('')
const action = useGuardedAction()
const { busy } = action

async function load() {
  loadError.value = ''
  await action.run(async (current) => {
    const body = { month: props.month }
    const [p, s] = await Promise.all([
      api.POST('/api/ops/get_payroll', { body }),
      api.POST('/api/ops/list_base_salaries', { body })
    ])
    if (!current()) return
    if (!p.data || !s.data) {
      kept.drop()
      loadError.value = errorText(p.error ?? s.error)
      return
    }
    payroll.value = p.data
    salaries.value = s.data.entries
    kept.save()
  })
}

const line = computed(() => payroll.value?.lines.find(l => l.staff.id === props.staffId))
const locked = computed(() => !!payroll.value?.locked)
const status = computed(() => {
  const p = payroll.value
  if (!p) return ''
  if (p.locked) return '已锁定'
  return p.auto_lock_date ? `${dayLabel(p.auto_lock_date)}自动锁定` : '未锁定'
})
// 底薪没设、本月也没有提成：合计不写成真的零。
const unset = computed(() => !locked.value && !salary.value && (!line.value || zeroText(line.value.total)) && !adjustments.items.value.length)
const parts = computed(() => {
  const l = line.value
  if (!l) return []
  return [
    { key: 'item_commission', label: '项目提成', value: l.item_commission, always: true },
    { key: 'consume_commission', label: '耗卡提成', value: l.consume_commission },
    { key: 'labor_commission', label: '手工费', value: l.labor_commission },
    { key: 'sale_commission', label: '销售提成', value: l.sale_commission },
    { key: 'guarantee_top_up', label: '保底补差', value: l.guarantee_top_up }
  ].filter(row => row.always || !zeroText(row.value))
})

const adjustments = useCursorList(async (beforeId) => {
  const { data, error } = await api.POST('/api/ops/list_payroll_adjustments', { body: { month: props.month, staff_id: props.staffId, limit: LOG_PAGE_SIZE, before_id: beforeId } })
  return { data: data?.entries, error }
}, { keep: { name: 'payroll-adjustments', params: () => [props.month, props.staffId] } })
// 有上次留下的数时这里一建好就会跑，要放在加减项后面。
watchEffect(() => {
  const pay = { key: 'pay', label: '工资' }
  if (!payroll.value) figures.value = loadError.value ? [{ ...pay, note: '加载失败' }] : undefined
  else figures.value = [unset.value ? { ...pay, note: '底薪未设置，本月没有提成' } : { ...pay, money: line.value?.total ?? '0', note: status.value }]
})
const commissions = useCursorList(async (beforeId) => {
  const { data, error } = await api.POST('/api/ops/list_payroll_commissions', { body: { month: props.month, staff_id: props.staffId, limit: LOG_PAGE_SIZE, before_id: beforeId } })
  return { data: data?.entries, error }
})
const showCommissions = ref(false)

function toggleCommissions() {
  showCommissions.value = !showCommissions.value
  if (showCommissions.value) void commissions.reload()
}

function reload() {
  void load()
  void adjustments.reload()
  if (showCommissions.value) void commissions.reload()
}

onMounted(reload)
watch(() => [props.month, props.staffId], () => {
  payroll.value = undefined
  salaries.value = []
  showCommissions.value = false
  salaryForm.open.value = false
  adjustForm.open.value = false
  removal.open.value = false
  commissions.clear()
  reload()
})
onDataChanged(['payroll', 'orders'], reload)

const signed = (amount: string) => amount.startsWith('-') ? yuanFixed(amount) : `+${yuanFixed(amount)}`

// 底薪：从这个月起执行。
const salaryForm = useModalForm()
const { open: salaryOpen, saving: salarySaving } = salaryForm
const pay = reactive({ mode: 'base' as 'base' | 'guarantee', amount: '' })

function editSalary() {
  salaryForm.begin(() => {
    Object.assign(pay, { mode: salary.value?.mode ?? 'base', amount: salary.value?.amount ?? '' })
  })
}

const saveSalary = () => salaryForm.post(
  () => api.POST('/api/ops/set_base_salary', { body: { month: props.month, staff_id: props.staffId, mode: pay.mode, amount: String(pay.amount) } }),
  () => {
    toast.add({ title: '底薪已保存', color: 'success' })
    salaryOpen.value = false
  },
  { onSaved: reload }
)

const adjustForm = useModalForm()
const { open: adjustOpen, saving: adjustSaving } = adjustForm
const extra = reactive({ name: '', amount: '', note: '' })

function addExtra() {
  adjustForm.begin(() => {
    Object.assign(extra, { name: '', amount: '', note: '' })
  })
}

const saveExtra = () => adjustForm.post(
  () => api.POST('/api/ops/add_payroll_adjustment', { body: { month: props.month, staff_id: props.staffId, name: extra.name, amount: String(extra.amount), note: extra.note } }),
  () => {
    toast.add({ title: '加减项已保存', color: 'success' })
    adjustOpen.value = false
  },
  { onSaved: reload }
)

const removal = useModalForm()
const { open: removeOpen, saving: removing } = removal
const target = ref<Schema['PayrollAdjustment']>()

function askRemove(a: Schema['PayrollAdjustment']) {
  removal.begin(() => {
    target.value = a
  })
}

const remove = () => removal.post(
  () => api.POST('/api/ops/delete_payroll_adjustment', { body: { id: target.value!.id } }),
  () => {
    toast.add({ title: '已删除' })
    removeOpen.value = false
  },
  { onSaved: reload }
)
</script>

<template>
  <BoxSection title="工资" data-testid="payroll-detail" :aria-busy="busy">
    <template v-if="payroll" #aside>
      <span v-if="locked" class="text-muted">已锁定</span>
      <UButton v-else size="sm" color="neutral" variant="ghost" @click="addExtra">添加加减项</UButton>
    </template>
    <LoadError v-if="loadError && !payroll" title="工资加载失败" :hint="loadError" @retry="load()" />
    <ListSkeleton v-else-if="!payroll" :rows="4" />
    <template v-else>
      <dl class="-mt-2 text-base tabular-nums">
        <div class="pay-row" data-col="base_pay">
          <dt>{{ line?.mode === 'guarantee' ? '保底' : '底薪' }}</dt>
          <dd>
            <span :class="!salary && 'text-dimmed'">{{ line?.mode === 'guarantee' ? yuanFixed(line.applied_amount) : salary ? yuanFixed(line?.base_pay ?? 0) : '未设置' }}</span>
            <UButton v-if="!locked" size="sm" color="neutral" variant="ghost" @click="editSalary">{{ salary ? '修改' : '设置' }}</UButton>
          </dd>
        </div>
        <div v-for="row in parts" :key="row.key" class="pay-row" :data-col="row.key"><dt>{{ row.label }}</dt><dd :class="dimZero(row.value)">{{ yuanCell(row.value) }}</dd></div>
        <div v-for="a in adjustments.items.value" :key="a.id" class="pay-row" data-testid="payroll-adjustment">
          <dt class="min-w-0"><span class="text-default">{{ a.name }}</span><p class="truncate text-meta text-dimmed" data-testid="adjustment-meta"><template v-if="a.note">{{ a.note }}，</template>{{ a.created_by.name }}，{{ storeDateTime(a.created_at) }}</p></dt>
          <dd>{{ signed(a.amount) }}<UButton v-if="!locked" size="sm" color="neutral" variant="ghost" @click="askRemove(a)">删除</UButton></dd>
        </div>
        <div class="pay-row">
          <dt class="font-medium text-default">合计</dt>
          <dd data-testid="pay-total" :class="unset ? 'text-dimmed' : 'text-figure font-semibold'">{{ unset ? '尚无工资' : yuanFixed(line?.total ?? 0) }}</dd>
        </div>
      </dl>
      <UButton v-if="adjustments.hasMore.value" :loading="adjustments.loading.value" size="sm" color="neutral" variant="ghost" class="mt-2" @click="adjustments.loadMore">加载更多加减项</UButton>

      <button type="button" class="unfold" :aria-expanded="showCommissions" @click="toggleCommissions">{{ showCommissions ? '收起提成明细' : '提成明细' }}</button>
      <FoldBox>
        <div v-if="showCommissions">
          <ListSkeleton v-if="commissions.loading.value && !commissions.items.value.length" :rows="3" />
          <EmptyState v-else-if="!commissions.items.value.length" title="本月暂无提成" />
          <ul v-else>
            <li v-for="c in commissions.items.value" :key="c.id" class="grid grid-cols-[minmax(0,1fr)_auto] gap-x-4 border-b border-line py-2.5 text-base last:border-0" data-testid="payroll-commission">
              <span class="min-w-0 truncate">{{ c.explanation.origin.item?.name ?? commissionSourceNames[c.source] }}<span v-if="c.reversal" class="tag ms-2">冲回</span></span>
              <span class="tabular-nums" :class="c.reversal && 'text-dimmed'">{{ yuanFixed(c.amount) }}</span>
              <span class="col-span-2 text-meta text-dimmed tabular-nums">{{ dayLabel(c.business_date) }}，{{ commissionExplanation(c) }}</span>
            </li>
          </ul>
          <UButton v-if="commissions.hasMore.value" :loading="commissions.loading.value" size="sm" color="neutral" variant="ghost" class="mt-2" @click="commissions.loadMore">加载更多</UButton>
        </div>
      </FoldBox>
    </template>

    <FormModal v-model:open="salaryOpen" title="设置底薪" :description="`从 ${monthLabel(month)} 起执行`" submit-label="保存" :loading="salarySaving" @submit="saveSalary">
      <UFormField label="计薪方式" :help="salary ? `当前：${salary.mode === 'base' ? '底薪 + 提成' : '保底'} ${salary.amount}，自 ${monthLabel(salary.effective_month)}起` : undefined"><URadioGroup v-model="pay.mode" orientation="horizontal" :items="[{ value: 'base', label: '底薪 + 提成' }, { value: 'guarantee', label: '保底' }]" /></UFormField>
      <UFormField label="金额"><UInput v-model="pay.amount" type="number" step="0.01" class="w-full" /></UFormField>
    </FormModal>
    <FormModal v-model:open="adjustOpen" title="添加加减项" submit-label="保存" :loading="adjustSaving" @submit="saveExtra">
      <UFormField label="名称"><UInput v-model="extra.name" :maxlength="20" class="w-full" /></UFormField>
      <UFormField label="金额" help="正数为加，负数为减"><UInput v-model="extra.amount" type="number" step="0.01" class="w-full" /></UFormField>
      <UFormField label="备注"><UTextarea v-model="extra.note" :maxlength="100" class="w-full" /></UFormField>
    </FormModal>
    <FormModal v-model:open="removeOpen" :title="`删除加减项「${target?.name ?? ''}」？`" :has-body="false" submit-label="删除" submit-color="error" :loading="removing" @submit="remove" />
  </BoxSection>
</template>

<style scoped>
.pay-row { display: flex; min-height: 44px; align-items: center; justify-content: space-between; gap: 16px; border-bottom: 1px solid var(--color-line); padding-block: 6px; }
.pay-row:last-child { border-bottom: 0; }
.pay-row dt:not(.text-default) { color: var(--ui-text-muted); }
.pay-row dd { display: flex; flex-shrink: 0; align-items: center; gap: 12px; }
</style>
