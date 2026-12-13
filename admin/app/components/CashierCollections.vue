<script setup lang="ts">
import type { components } from '~/utils/api'

// 一张单的收款记录：结账时按收款方式自动登记，撤单时自动撤销。
// 这里的退款、撤销只改收款记录本身（对账用），不改结账金额和业绩。
type Collection = components['schemas']['Collection']
type Status = Collection['status']
const open = defineModel<boolean>('open', { required: true })
const props = defineProps<{ orderId: string | null, summary: string }>()
const api = useApi()
const toast = useToast()
const { can } = useMe()
const items = ref<Collection[]>([])
const loading = ref(false)
const loadError = ref('')
const listGuard = useRequestGuard()

const channelNames: Record<string, string> = { cash: '现金', unionpay_register: '银联登记' }
const statusNames: Record<Status, string> = { pending: '待收', processing: '收款中', succeeded: '已收', failed: '失败', cancelled: '已撤销', refunded: '已退款' }
const statusTags: Record<Status, string> = { pending: 'bg-tag-yellow', processing: 'bg-tag-yellow', succeeded: 'bg-tag-gray', failed: 'bg-tag-red', cancelled: 'bg-tag-gray', refunded: 'bg-tag-gray' }
// 与 backend/internal/collections/channels.go 的 transitions 一致。
const canCancel = (c: Collection) => ['pending', 'processing', 'succeeded'].includes(c.status)
const canRefund = (c: Collection) => c.status === 'succeeded'

async function load() {
  if (!open.value || !props.orderId) return
  const current = listGuard.next()
  loading.value = true
  loadError.value = ''
  // 登记退款或撤销后，旧行上的操作已经失效，重读失败也不能再让人点一次。
  items.value = []
  try {
    const { data, error } = await api.POST('/api/ops/list_collections', { body: { order_id: props.orderId } })
    if (!current()) return
    if (data) items.value = data.items
    else loadError.value = errorText(error)
  } catch (error) {
    if (current()) loadError.value = errorText(error)
  } finally {
    if (current()) loading.value = false
  }
}

const changeForm = useModalForm()
const { open: changeOpen, saving: changing } = changeForm
const target = ref<Collection | null>(null)
const action = ref<'refund' | 'cancel'>('refund')
const reason = ref('')
const reasonInput = useTemplateRef<{ textareaRef?: HTMLTextAreaElement | null }>('reasonInput')

watch([open, () => props.orderId], ([visible, orderId]) => {
  changeOpen.value = false
  if (!visible || !orderId) {
    listGuard.invalidate()
    loading.value = false
    return
  }
  void load()
})

function editChange(collection: Collection, kind: 'refund' | 'cancel') {
  changeForm.begin(() => {
    target.value = collection
    action.value = kind
    reason.value = ''
  })
  // 换到第二步时焦点进原因框（打开弹窗时那套自动聚焦只管第一次打开）。
  void nextTick(() => reasonInput.value?.textareaRef?.focus())
}

async function submitChange() {
  const collection = target.value
  if (!collection) return
  const body = { id: collection.id, reason: reason.value.trim() }
  const path = action.value === 'refund' ? '/api/ops/refund_collection' : '/api/ops/cancel_collection'
  await changeForm.save(async (current) => {
    const { data, error } = await api.POST(path, { body })
    if (!current()) return
    if (!data) {
      toast.add({ title: errorText(error), color: 'error' })
      return
    }
    changeOpen.value = false
    toast.add({ title: action.value === 'refund' ? '已登记退款' : '已撤销这笔收款', color: 'success' })
    await load()
  })
}
</script>

<template>
  <!-- 一次只开一个弹窗（DESIGN.md）：登记退款、撤销是同一个弹窗的第二步，取消写「返回」回到列表。 -->
  <UModal
    v-model:open="open"
    :title="changeOpen ? (action === 'refund' ? '登记退款' : '撤销收款') : '收款记录'"
    :description="changeOpen ? (target ? `${channelNames[target.channel] ?? target.channel} ${yuanFixed(target.amount)}，改了不能恢复` : undefined) : '这里的退款、撤销只改收款记录，不改结账金额和业绩；退钱给顾客走撤单或售后。'"
  >
    <template #body>
      <UFormField v-if="changeOpen" :label="action === 'refund' ? '退款原因' : '撤销原因'" :required="action === 'refund'">
        <UTextarea ref="reasonInput" v-model="reason" :maxlength="200" class="w-full" :placeholder="action === 'refund' ? '例如：通道那边已原路退回' : '可不填'" />
      </UFormField>
      <div v-else class="space-y-4">
        <p class="rounded-card bg-side px-3 py-2 text-sm">{{ summary }}</p>
        <div data-testid="collections" class="box overflow-hidden p-0">
          <ListSkeleton v-if="loading" :rows="2" />
          <LoadError v-else-if="loadError" title="收款记录没读出来" :hint="loadError" @retry="load()" />
          <EmptyState v-else-if="!items.length" class="px-3" title="这张单没有现金或银联收款记录" />
          <div v-for="c in items" :key="c.id" :data-collection="c.id" class="border-t border-default px-3 py-2 text-sm first:border-t-0">
            <p class="flex flex-wrap items-center gap-x-3 gap-y-1">
              <span>{{ channelNames[c.channel] ?? c.channel }}</span>
              <span class="font-medium tabular-nums">{{ yuanFixed(c.amount) }}</span>
              <span class="tag" :class="statusTags[c.status]">{{ statusNames[c.status] }}</span>
              <span class="ms-auto text-meta text-muted tabular-nums">{{ formatStamp(c.updated_at) }}</span>
            </p>
            <p v-if="c.external_ref" class="mt-0.5 text-meta text-muted">流水号 {{ c.external_ref }}</p>
            <div v-if="can('payment.collect') && (canRefund(c) || canCancel(c))" class="mt-1 -mx-2 flex gap-1">
              <UButton v-if="canRefund(c)" size="sm" color="neutral" variant="ghost" :aria-label="`登记退款 ${yuanFixed(c.amount)}`" @click="editChange(c, 'refund')">登记退款</UButton>
              <UButton v-if="canCancel(c)" size="sm" color="neutral" variant="ghost" :aria-label="`撤销收款 ${yuanFixed(c.amount)}`" @click="editChange(c, 'cancel')">撤销</UButton>
            </div>
          </div>
        </div>
      </div>
    </template>
    <template v-if="changeOpen" #footer>
      <ModalActions cancel-label="返回" @cancel="changeOpen = false">
        <template v-if="action === 'refund' && !reason.trim()" #leading><span class="text-meta text-muted">先写退款原因</span></template>
        <UButton color="error" :loading="changing" :disabled="action === 'refund' && !reason.trim()" :title="action === 'refund' && !reason.trim() ? '先写退款原因' : undefined" @click="submitChange">{{ action === 'refund' ? '退款' : '撤销' }}</UButton>
      </ModalActions>
    </template>
  </UModal>
</template>
