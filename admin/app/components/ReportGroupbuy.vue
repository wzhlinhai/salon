<script setup lang="ts">
import type { components } from '~/utils/api'

// 团购对账：按月，和平台的结算周期一致。先看平台结了多少、差多少，再看本店核销的券去了哪；结算额由管日结的人录入。
type Month = components['schemas']['GroupbuyMonth']
type Platform = components['schemas']['GroupbuyMonthInput']['platform']
const props = defineProps<{ until: string, today: string }>()
const api = useApi()
const toast = useToast()
const { can } = useMe()
const choices: [Platform, string][] = [['meituan', '美团'], ['douyin', '抖音']]
const platform = useQueryChoice<Platform>('platform', choices.map(c => c[0]), 'meituan')
// 跟着页面范围的结束那天所在的月；在这里单独换月不动整页。
const month = ref(props.until.slice(0, 7))
watch(() => props.until, (value) => {
  month.value = value.slice(0, 7)
})

const data = shallowRef<Month>()
const failed = ref('')
const showHistory = ref(false)
const action = useGuardedAction()
const { busy } = action
const kept = useKept('report-groupbuy', { data }, () => [platform.value, month.value])

async function load() {
  failed.value = ''
  await action.run(async (current) => {
    const res = await api.POST('/api/ops/get_groupbuy_month', { body: { platform: platform.value, month: month.value } })
    if (!current()) return
    // 读失败就撤下旧数，不然看着的是别的月份，却以为是这个月的。
    data.value = res.data
    if (res.data) kept.save()
    else failed.value = errorText(res.error)
  })
}

watch([platform, month], load, { immediate: true })
onDataChanged(['orders', 'catalog'], load)

// 这个月没核销过、也没录过结算：只写一句，不摆一排 0。
const blank = computed(() => !!data.value && !data.value.settlement && !data.value.redeemed_count)
const rows = computed(() => data.value
  ? [
      { key: 'linked-paid', name: '已结账', ...data.value.linked_paid },
      { key: 'linked-open', name: '挂单中', ...data.value.linked_open },
      { key: 'unlinked', name: '未关联订单', ...data.value.unlinked }
    ]
  : [])

const form = useModalForm()
const { open, saving } = form
const entry = reactive({ amount: '', note: '' })

function record() {
  form.begin(() => {
    Object.assign(entry, { amount: '', note: '' })
  })
}

const save = () => form.post(
  () => api.POST('/api/ops/record_groupbuy_settlement', { body: { platform: platform.value, month: month.value, amount: entry.amount, note: entry.note.trim() } }),
  () => {
    open.value = false
    toast.add({ title: '已录入结算额', color: 'success' })
  },
  { onSaved: () => void load() }
)
</script>

<template>
  <HomeWidget id="groupbuy" title="团购对账" data-testid="report-groupbuy" :aria-busy="busy">
    <template #aside>
      <span class="-my-2 flex items-center gap-4"><MonthPicker v-model="month" label="结算月" :max="today.slice(0, 7)" class="shrink-0 text-default" /><ViewTabs v-model="platform" small label="平台" :items="choices.map(([key, label]) => ({ key, label }))" /></span>
    </template>
    <LoadError v-if="failed" whole title="团购对账加载失败" :hint="failed" @retry="load()" />
    <FigureSkeleton v-else-if="!data" />
    <div v-else class="tabular-nums" :class="busy && 'opacity-60'">
      <div class="mt-2 flex items-start justify-between gap-4">
        <EmptyState v-if="blank" title="本月暂无核销券" data-testid="settlement-amount" />
        <p v-else class="text-sum font-semibold" :class="!data.settlement && 'text-dimmed'" data-testid="settlement-amount"><MoneyText v-if="data.settlement" :value="data.settlement.amount" whole /><template v-else>未录入结算</template></p>
        <UButton v-if="can('closing.daily')" size="sm" color="neutral" variant="ghost" class="mt-1.5 shrink-0" @click="record">录入结算</UButton>
      </div>
      <p v-if="!blank" class="text-base text-dimmed">核销购买价 <span data-testid="purchase-total">{{ yuan(data.purchase_total) }}</span><template v-if="data.difference && !zeroText(data.difference)">，差额 <span class="text-default" data-testid="difference">{{ yuan(data.difference) }}</span></template></p>
      <EmptyState v-if="!data.redeemed_count && !blank" class="mt-6" title="本月暂无核销券" />
      <dl v-else-if="!blank" class="mt-6 border-t border-line text-base">
        <div v-for="row in rows" :key="row.key" class="flex min-h-11 items-center gap-4 border-b border-line last:border-0" :data-testid="row.key"><dt class="flex-1 text-muted">{{ row.name }}</dt><dd :class="!row.count && 'text-dimmed'">{{ countText(row.count) }} 张</dd><dd class="w-28 text-right" :class="!row.count && 'text-dimmed'">{{ yuanCell(row.purchase_total) }}</dd></div>
      </dl>
      <p v-if="data.unlinked_no_deal" class="mt-3 text-meta text-dimmed" data-testid="unlinked-no-deal">未关联的券中 {{ data.unlinked_no_deal }} 张无团购商品信息</p>
      <template v-if="data.history.length">
        <button type="button" class="unfold mt-4" :aria-expanded="showHistory" @click="showHistory = !showHistory">{{ showHistory ? '收起录入记录' : `录入记录 ${data.history.length} 条` }}</button>
        <FoldBox>
          <ul v-if="showHistory" data-testid="settlement-history">
            <li v-for="(h, i) in data.history" :key="i" class="flex items-start justify-between gap-4 border-b border-line last:border-0 py-2.5 text-base"><span class="min-w-0">{{ h.entered_by_name }}<span class="block text-meta text-dimmed wrap-anywhere">{{ storeDateTimeCell(h.created_at) }}{{ h.note ? `，${h.note}` : '' }}</span></span><span>{{ yuanFixed(h.amount) }}</span></li>
          </ul>
        </FoldBox>
      </template>
    </div>
    <FormModal v-model:open="open" :title="`录入 ${monthLabel(month)}${choices.find(c => c[0] === platform)![1]}结算额`" submit-label="保存" :loading="saving" @submit="save">
      <UFormField label="结算额"><UInput v-model="entry.amount" inputmode="decimal" aria-label="结算额" class="w-full" /></UFormField>
      <UFormField label="备注"><UInput v-model="entry.note" :maxlength="500" aria-label="结算备注" class="w-full" /></UFormField>
    </FormModal>
  </HomeWidget>
</template>
