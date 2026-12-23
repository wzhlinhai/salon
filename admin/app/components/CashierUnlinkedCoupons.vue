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
    <h2 class="sec">未关联团购券<span class="ms-1 font-normal text-dimmed">{{ unlinked.length }}</span><span class="ms-auto text-meta font-normal text-dimmed">近 90 天</span></h2>
    <div class="border-y border-default">
      <div v-for="row in unlinked" :key="row.id" class="flex flex-wrap items-center gap-x-3 gap-y-1 border-t border-default px-3 py-2 text-sm first:border-t-0 hover:bg-hover">
        <span class="tag bg-tag-gray">{{ platformLabel(row.platform) }}</span>
        <span class="font-medium tabular-nums">{{ row.coupon_code }}</span>
        <span class="text-meta text-muted">{{ row.redeemed_at ? storeDateTime(row.redeemed_at) : '' }}</span>
        <UButton size="sm" color="neutral" variant="ghost" icon="i-lucide-link" class="ms-auto" @click="linkBegin(row)">关联挂单</UButton>
        <UButton size="sm" color="error" variant="ghost" icon="i-lucide-undo-2" :loading="revoking" @click="revokeCoupon(row)">撤销核销</UButton>
      </div>
    </div>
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
