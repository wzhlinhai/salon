<script setup lang="ts">
import type { components } from '~/utils/api'
import type { CouponOrderOption } from '~/utils/cashier'

// 近 90 天核销了但还没关联挂单的团购券：可以补关联到一张挂单，或撤销核销。
type Redemption = components['schemas']['Redemption']

const props = defineProps<{
  businessDate: string
  orderOptions: CouponOrderOption[]
}>()
const emit = defineEmits<{ linked: [redemptionID: string], revoked: [row: Redemption] }>()
const api = useApi()
const toast = useToast()
const { can } = useMe()
const canGroupbuy = computed(() => can('groupbuy.redeem'))
const unlinked = ref<Redemption[]>([])
const SHORT = 3
const all = ref(false)
const loadAction = useGuardedAction()
const revokeAction = useGuardedAction()
const { busy: revoking } = revokeAction

const linkForm = useModalForm()
const { open: linkOpen, saving: linkSaving } = linkForm
const linkTarget = ref<Redemption | null>(null)
const {
  selectedDealID: linkDealID,
  linkOrderID: linkTargetOrderID,
  dealItems,
  dealPicked,
  orderPicked,
  reset: resetLink,
  loadDeals,
  callLink,
  callRevoke
} = useCouponLink(() => props.orderOptions)

async function load() {
  if (!canGroupbuy.value || !props.businessDate) return
  await loadAction.post(
    () => api.POST('/api/ops/list_redemptions', {
      body: { from: addDays(props.businessDate, -90), to: props.businessDate, status: 'redeemed', unlinked_only: true }
    }),
    (data) => {
      unlinked.value = data.items
    }
  )
}

async function revokeCoupon(row: Redemption) {
  if (!canGroupbuy.value) return
  await revokeAction.post(
    () => callRevoke(row),
    async () => {
      toast.add({ title: '已撤销核销', color: 'success' })
      emit('revoked', row)
      await load()
      focusScan()
    }
  )
}

async function linkBegin(row: Redemption) {
  if (!canGroupbuy.value) return
  linkForm.begin(() => {
    linkTarget.value = row
    resetLink()
  })
  await linkForm.load(current => loadDeals(row.platform, current).then(() => {}))
}

async function saveLink() {
  const row = linkTarget.value
  if (!canGroupbuy.value || !row || !dealPicked.value || !orderPicked.value) return
  await linkForm.post(
    () => callLink(row.id),
    async () => {
      linkOpen.value = false
      toast.add({ title: '已关联挂单', color: 'success' })
      emit('linked', row.id)
      await load()
      focusScan()
    }
  )
}

defineExpose({ load })
</script>

<template>
  <!-- 没有未关联的券就整块不出现（DESIGN.md 取舍：不写「没有」的区块），平时收银台少一块。
       单根加 v-show：原来区块 v-if 和弹窗并列成两个根，区块从无到有时 Vue 偶发 nextSibling 空引用；弹窗本来就传送到 body。 -->
  <section v-show="canGroupbuy && unlinked.length" data-testid="unlinked-coupons">
    <HomeWidget title="未关联团购券">
      <template #aside>近 90 天 {{ unlinked.length }} 张</template>
      <div class="row-list mt-1">
        <div v-for="row in all ? unlinked : unlinked.slice(0, SHORT)" :key="row.id" class="flex items-center gap-2 py-2">
          <span class="min-w-0 flex-1"><span class="block truncate text-base tabular-nums">{{ row.coupon_code }}</span><span class="block text-meta text-dimmed">{{ platformLabel(row.platform) }}{{ row.redeemed_at ? `，${storeDateTime(row.redeemed_at)}` : '' }}</span></span>
          <UButton size="sm" color="neutral" variant="ghost" @click="linkBegin(row)">关联挂单</UButton>
          <UButton size="sm" color="error" variant="ghost" :loading="revoking" @click="revokeCoupon(row)">撤销核销</UButton>
        </div>
      </div>
      <button v-if="unlinked.length > SHORT" type="button" class="mt-1 flex h-10 items-center gap-1.5 text-sm text-muted hover:text-default" :aria-expanded="all" data-testid="unlinked-toggle" @click="all = !all">{{ all ? '收起' : `展开全部 ${unlinked.length} 张` }}<UIcon name="i-lucide-chevron-down" class="size-4 transition-transform motion-reduce:transition-none" :class="all && 'rotate-180'" aria-hidden="true" /></button>
    </HomeWidget>
    <FormModal
      v-model:open="linkOpen"
      title="关联团购券到挂单"
      :description="`券码 ${linkTarget?.coupon_code ?? ''}（${linkTarget ? platformLabel(linkTarget.platform) : ''}）`"
      submit-label="关联"
      :loading="linkSaving"
      :disabled="!dealPicked || !orderPicked"
      @submit="saveLink"
    >
      <UFormField label="团购商品"><USelect v-model="linkDealID" :items="dealItems" :disabled="linkSaving" class="w-full" aria-label="关联团购商品" /></UFormField>
      <UFormField label="挂单"><CashierCouponOrderSelect v-model="linkTargetOrderID" :options="orderOptions" :disabled="linkSaving" aria-label="关联到挂单" /></UFormField>
    </FormModal>
  </section>
</template>
