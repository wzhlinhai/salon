<script setup lang="ts">
import type { components } from '~/utils/api'

definePageMeta({ permission: 'report.view', title: '团购对账' })

type GroupbuyMonth = components['schemas']['GroupbuyMonth']
type Platform = components['schemas']['GroupbuyMonthInput']['platform']

const api = useApi()
const toast = useToast()
const { can } = useMe()
const platformTabs: { key: Platform, label: string }[] = [{ key: 'meituan', label: '美团' }, { key: 'douyin', label: '抖音' }]
const platform = useQueryChoice<Platform>('platform', platformTabs.map(t => t.key), 'meituan')
const month = ref('')
const data = ref<GroupbuyMonth | null>(null)

function currentMonth() {
  return storeMonth()
}

// 读失败时丢掉上一个平台或月份的对账，原地给「重试」：不然看着的是别的月份的数，却以为是这个月的（hasData 恒为否）。
const { loading, error: loadError, load } = usePageLoad({
  refreshOn: ['orders', 'catalog'],
  fetch: () => [api.POST('/api/ops/get_groupbuy_month', { body: { platform: platform.value, month: month.value } })],
  apply: ([r]) => {
    data.value = r.data!
  },
  hasData: () => false,
  onFail: () => {
    data.value = null
  }
})

onMounted(() => {
  month.value = currentMonth()
})
// 换平台或月份就重新对账，不用再点查询。
watch([platform, month], () => {
  if (/^\d{4}-\d{2}$/.test(month.value)) void load()
})

// 核销的券按去向分三段，长条和下面三行同色。
const parts = computed(() => data.value
  ? [
      { key: 'linked-paid', label: '已关联已结账', color: 'var(--color-chart-1)', count: data.value.linked_paid.count, amount: data.value.linked_paid.purchase_total },
      { key: 'linked-open', label: '已关联挂单', color: 'var(--color-chart-2)', count: data.value.linked_open.count, amount: data.value.linked_open.purchase_total },
      { key: 'unlinked', label: '未关联', color: 'var(--color-chart-4)', count: data.value.unlinked.count, amount: data.value.unlinked.purchase_total }
    ]
  : [])
const empty = computed(() => !!data.value && !data.value.redeemed_count && !data.value.history.length)

const settlementForm = useModalForm()
const { open: settlementOpen, saving: settlementSaving } = settlementForm
const settlementAmount = ref('0.00')
const settlementNote = ref('')

function openSettlement() {
  settlementForm.begin(() => {
    settlementAmount.value = '0.00'
    settlementNote.value = ''
  })
}

async function saveSettlement() {
  await settlementForm.post(
    () => api.POST('/api/ops/record_groupbuy_settlement', {
      body: { platform: platform.value, month: month.value, amount: settlementAmount.value, note: settlementNote.value.trim() }
    }),
    async () => {
      settlementOpen.value = false
      toast.add({ title: '已录入结算额', color: 'success' })
      await load()
    }
  )
}
</script>

<template>
  <div class="space-y-8">
    <PageActions>
      <MonthPicker v-model="month" label="结算月" />
      <PrimaryAction>
        <UButton v-if="can('closing.daily')" @click="openSettlement">录入结算</UButton>
      </PrimaryAction>
    </PageActions>
    <ViewTabs v-model="platform" :items="platformTabs" label="平台" />

    <LoadError v-if="loadError" :title="`${monthLabel(month)}的对账加载失败`" :hint="loadError" @retry="load()" />
    <ListSkeleton v-else-if="loading && !data" :rows="4" />
    <EmptyState v-else-if="empty" :title="`本月${platformTabs.find(p => p.key === platform)?.label}无核销券`" hint="且未录入结算" />
    <!-- 左边是本店核销的，右边是平台结给本店的。 -->
    <div v-else-if="data" class="home-two items-start tabular-nums" :class="loading && 'opacity-60'">
      <section>
        <h2 class="text-lead font-semibold">核销购买价</h2>
        <p class="text-amount font-semibold tracking-tight" data-testid="purchase-total">{{ yuan(data.purchase_total) }}</p>
        <p class="mt-1 text-muted">已核销 <span data-testid="redeemed-count">{{ data.redeemed_count }}</span> 张</p>
        <div v-if="data.redeemed_count" class="mt-6 flex h-14 gap-0.75" aria-hidden="true">
          <i v-for="part in parts.filter(p => p.count)" :key="part.key" class="min-w-1 rounded-tick" :style="{ flex: `${part.count} 1 0`, background: part.color }" />
        </div>
        <dl class="mt-4">
          <div v-for="part in parts" :key="part.key" class="flex min-h-12 items-center gap-2 border-b border-line text-base">
            <i class="size-2 rounded-tick" :style="{ background: part.color }" aria-hidden="true" />
            <dt>{{ part.label }}</dt>
            <dd class="ms-auto text-right"><span :data-testid="part.key"><b class="font-medium">{{ part.count }} 张</b><span class="ms-3 text-meta text-dimmed">购买价 {{ yuan(part.amount) }}</span></span></dd>
          </div>
        </dl>
        <!-- empty-state-exempt: 未关联那一行的补充 -->
        <p v-if="data.unlinked_no_deal" class="mt-3 text-meta text-muted" data-testid="unlinked-no-deal">未关联的券中，无团购商品信息 {{ data.unlinked_no_deal }} 张</p>
        <span v-else class="sr-only" data-testid="unlinked-no-deal">无团购商品信息 0 张</span>
      </section>

      <section>
        <h2 class="text-lead font-semibold">平台结算</h2>
        <dl class="mt-2 grid grid-cols-2 gap-x-6">
          <div><dt class="text-meta text-muted">当前结算额</dt><dd class="text-item font-semibold" :class="!data.settlement && 'text-dimmed'" data-testid="settlement-amount">{{ data.settlement ? yuan(data.settlement.amount) : '未录入' }}</dd></div>
          <div><dt class="text-meta text-muted">与购买价差额</dt><dd class="text-item font-semibold" :class="!Number(data.difference) && 'text-dimmed'" data-testid="difference">{{ data.difference ? yuan(data.difference) : '—' }}</dd></div>
        </dl>
        <template v-if="data.history.length">
          <h3 class="mt-9 text-base font-semibold">录入记录</h3>
          <ul class="mt-1" data-testid="settlement-history">
            <li v-for="(entry, i) in data.history" :key="i" class="flex items-start justify-between gap-4 border-b border-line py-3">
              <span class="min-w-0"><span class="block text-base">{{ entry.entered_by_name }}</span><span class="block text-meta text-dimmed wrap-anywhere">{{ storeDateTimeCell(entry.created_at) }}{{ entry.note ? `，${entry.note}` : '' }}</span></span>
              <span class="text-base font-medium">{{ yuanFixed(entry.amount) }}</span>
            </li>
          </ul>
        </template>
      </section>
    </div>

    <FormModal v-model:open="settlementOpen" title="录入团购平台结算额" submit-label="保存" :loading="settlementSaving" @submit="saveSettlement">
      <UFormField label="结算额"><UInput v-model="settlementAmount" inputmode="decimal" aria-label="结算额" class="w-full" /></UFormField>
      <UFormField label="备注"><UInput v-model="settlementNote" :maxlength="500" aria-label="结算备注" class="w-full" /></UFormField>
    </FormModal>
  </div>
</template>
