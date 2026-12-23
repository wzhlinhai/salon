<script setup lang="ts">
import type { components } from '~/utils/api'
import type { CouponOrderOption } from '~/utils/cashier'

// 收银扫到券码后的团购面板：验券 → 核销 → 立即开单 / 关联挂单 / 暂不开单，核销结果未知时查询状态。
// 平台下拉在页面的扫码框旁边，这一张券处理期间锁住（locked），免得查询、核销换了平台。
type Deal = components['schemas']['Deal']
type Redemption = components['schemas']['Redemption']

const props = defineProps<{
  platform: string
  orderOptions: CouponOrderOption[]
}>()
const emit = defineEmits<{
  'open-order': [deal: Deal, redemption: Redemption]
  'linked': [orderId: string]
  'unlinked': []
  'changed': []
  'cleared': []
}>()
const api = useApi()
const toast = useToast()
const { can } = useMe()
const canGroupbuy = computed(() => can('groupbuy.redeem'))

const couponPlatform = ref('')
const couponCode = ref('')
const couponKey = ref('')
const couponAction = useGuardedAction()
const { key: couponBusy } = couponAction
const verifyResult = ref<components['schemas']['CouponResult'] | null>(null)
const redemption = ref<Redemption | null>(null)
const couponUnknown = ref(false)
const action = useGuardedAction()
const { busy: actionSaving } = action
const {
  selectedDealID,
  linkOrderID,
  activeDeals,
  dealItems,
  dealPicked,
  orderPicked,
  reset: resetLink,
  loadDeals,
  callLink,
  callRevoke
} = useCouponLink(() => props.orderOptions)

const linking = computed(() => couponBusy.value === 'link')
const shown = computed(() => !!verifyResult.value || !!redemption.value || couponUnknown.value)
const locked = computed(() => couponBusy.value !== '' || !!verifyResult.value || !!redemption.value || couponUnknown.value)

async function verify(code: string) {
  if (!canGroupbuy.value) {
    toast.add({ title: '没有团购核销权限', color: 'error' })
    return
  }
  couponCode.value = code.trim()
  if (!couponCode.value) return
  couponKey.value = crypto.randomUUID()
  couponPlatform.value = props.platform
  couponUnknown.value = false
  resetLink()
  redemption.value = null
  verifyResult.value = null
  await couponAction.post(
    () => api.POST('/api/ops/verify_coupon', {
      body: { platform: couponPlatform.value, coupon_code: couponCode.value, key: couponKey.value }
    }),
    (data) => {
      verifyResult.value = data
    },
    { key: 'verify' }
  )
}

async function redeemCoupon() {
  if (!canGroupbuy.value || !verifyResult.value || couponBusy.value) return
  await couponAction.post(
    () => api.POST('/api/ops/redeem_coupon', {
      body: { platform: couponPlatform.value, coupon_code: couponCode.value, key: couponKey.value }
    }),
    async (data, current) => {
      redemption.value = data
      verifyResult.value = { platform: data.platform, status: 'redeemed', redeemed_at: data.redeemed_at }
      await loadDeals(data.platform)
      if (!current()) return
      emit('changed')
      focusScan()
    },
    {
      mode: 'hold',
      key: 'redeem',
      onError: () => {
        couponUnknown.value = true
      }
    }
  )
}

async function queryRedemption() {
  if (!canGroupbuy.value || !couponKey.value || couponBusy.value) return
  await couponAction.post(
    () => api.POST('/api/ops/get_redemption', { body: { key: couponKey.value } }),
    async (data, current) => {
      redemption.value = data
      couponUnknown.value = data.status === 'unknown'
      if (data.status === 'redeemed') await loadDeals(data.platform)
      if (!current()) return
      emit('changed')
      focusScan()
    },
    { mode: 'hold', key: 'query' }
  )
}

async function linkRedeemed() {
  if (!canGroupbuy.value || redemption.value?.status !== 'redeemed' || redemption.value.order_id) return
  if (!dealPicked.value || !orderPicked.value || couponBusy.value || actionSaving.value) return
  const id = linkOrderID.value
  const redemptionID = redemption.value.id
  await couponAction.post(
    () => callLink(redemptionID),
    () => {
      toast.add({ title: '已关联挂单', color: 'success' })
      clear()
      emit('linked', id)
    },
    { mode: 'hold', key: 'link' }
  )
}

function openOrderFromCoupon() {
  const deal = activeDeals.value.find(d => d.id === selectedDealID.value)
  if (!deal || !redemption.value) return
  emit('open-order', deal, redemption.value)
}

async function revokeCoupon(row: Redemption) {
  if (!canGroupbuy.value) return
  await action.post(
    () => callRevoke(row),
    () => {
      toast.add({ title: '已撤销核销', color: 'success' })
      clear()
      emit('changed')
    }
  )
}

async function unlinkCoupon(redemptionID: string) {
  if (!canGroupbuy.value) return
  await action.post(
    () => api.POST('/api/ops/unlink_coupon_order', { body: { redemption_id: redemptionID } }),
    () => {
      toast.add({ title: '已解除关联', color: 'success' })
      emit('unlinked')
    }
  )
}

function clear() {
  couponAction.invalidate()
  verifyResult.value = null
  redemption.value = null
  couponUnknown.value = false
  couponCode.value = ''
  couponKey.value = ''
  couponPlatform.value = ''
  resetLink()
  emit('cleared')
}

// 扫码框改了字：还没核销的验券结果作废，免得面板留着上一张券的「核销」被点到（正在验的也作废）。
// 已经核销、正在核销或查询、结果未知的不动：那张券还要接着开单、关联或查询，清掉就找不回来。
// 不发 cleared：框里是店员正在打的字，不能清。
function dropUnredeemed() {
  if (redemption.value || couponUnknown.value || couponBusy.value === 'redeem' || couponBusy.value === 'query') return
  if (!verifyResult.value && couponBusy.value !== 'verify') return
  couponAction.invalidate()
  verifyResult.value = null
  couponCode.value = ''
  couponKey.value = ''
  couponPlatform.value = ''
}

// 未关联列表里撤销或关联了同一张券：面板跟着关掉。
function forget(redemptionID: string) {
  if (redemption.value?.id === redemptionID) clear()
}

defineExpose({ verify, clear, forget, dropUnredeemed, locked })
</script>

<template>
  <div v-if="canGroupbuy && shown" class="box space-y-3" data-testid="coupon-panel">
    <div class="flex flex-wrap items-center gap-2">
      <span class="tag bg-tag-gray">{{ platformLabel(couponPlatform || platform) }}</span>
      <span class="font-medium tabular-nums">券码 {{ couponCode }}</span>
      <span v-if="redemption" data-testid="coupon-status" class="tag" :class="redemption.status === 'redeemed' ? 'bg-tag-gray' : 'bg-tag-yellow'">{{ couponStatusLabel(redemption.status) }}</span>
      <span v-else-if="verifyResult" class="tag" :class="verifyResult.status === 'unused' ? 'bg-tag-gray' : 'bg-tag-yellow'">{{ couponStatusLabel(verifyResult.status) }}</span>
    </div>

    <div v-if="verifyResult && !redemption && verifyResult.status === 'unused' && !couponUnknown" class="flex flex-wrap items-center gap-2">
      <span class="text-sm">券未使用，可以核销。</span>
      <UButton size="sm" color="neutral" :loading="couponBusy === 'redeem'" @click="redeemCoupon">核销</UButton>
    </div>

    <div v-if="couponUnknown || (redemption && redemption.status === 'unknown')" class="flex flex-wrap items-center gap-2">
      <span class="text-sm text-ink-orange">核销结果未知，请先查询状态，不要再次核销。</span>
      <UButton size="sm" color="neutral" variant="ghost" icon="i-lucide-rotate-cw" :loading="couponBusy === 'query'" @click="queryRedemption">查询状态</UButton>
    </div>

    <template v-if="redemption && redemption.status === 'redeemed' && !redemption.order_id">
      <div class="grid gap-2 md:grid-cols-2">
        <UFormField label="团购商品">
          <USelect v-model="selectedDealID" :items="dealItems" :disabled="linking" class="w-full" aria-label="团购商品" data-testid="coupon-deal" />
        </UFormField>
        <UFormField label="关联挂单">
          <CashierCouponOrderSelect v-model="linkOrderID" :options="orderOptions" :disabled="linking" aria-label="关联挂单" />
        </UFormField>
      </div>
      <p v-if="!activeDeals.length" class="text-sm text-ink-orange">这个平台还没有启用的团购商品，请先到“团购商品”登记。</p>
      <p v-else-if="!dealPicked" class="text-sm text-ink-orange" data-testid="coupon-deal-hint">这个平台有 {{ activeDeals.length }} 个团购商品，先选顾客买的是哪个。</p>
      <div class="flex flex-wrap gap-2">
        <UButton size="sm" color="neutral" :disabled="!dealPicked || linking" @click="openOrderFromCoupon">立即开单</UButton>
        <UButton size="sm" color="neutral" variant="ghost" icon="i-lucide-link" :disabled="!dealPicked || !orderPicked || actionSaving" :loading="linking" @click="linkRedeemed">关联挂单</UButton>
        <UButton size="sm" color="neutral" variant="ghost" :disabled="linking" @click="clear">暂不开单</UButton>
        <UButton size="sm" color="error" variant="ghost" icon="i-lucide-undo-2" class="ms-auto" :loading="actionSaving" :disabled="linking" @click="revokeCoupon(redemption)">撤销核销</UButton>
      </div>
    </template>

    <div v-if="redemption && redemption.order_id" class="flex flex-wrap items-center gap-2">
      <span class="tag bg-tag-gray">已关联挂单</span>
      <UButton size="sm" color="neutral" variant="ghost" icon="i-lucide-unlink" :loading="actionSaving" @click="unlinkCoupon(redemption.id)">解除关联</UButton>
      <UButton size="sm" color="neutral" variant="ghost" icon="i-lucide-check" @click="clear">完成</UButton>
    </div>

    <div v-if="redemption && redemption.status === 'revoked'" class="flex items-center gap-2">
      <span class="tag bg-tag-gray">已撤销</span>
      <UButton size="sm" color="neutral" variant="ghost" @click="clear">关闭</UButton>
    </div>
  </div>
</template>
