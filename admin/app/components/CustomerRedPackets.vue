<script setup lang="ts">
import type { components } from '~/utils/api'

const props = defineProps<{ id: string }>()
const api = useApi()
const toast = useToast()
const { can } = useMe()
type RedPacket = components['schemas']['RedPacket']
type Payment = components['schemas']['Payment']
const packets = ref<RedPacket[]>([])
const loading = ref(false)
const listGuard = useRequestGuard()
const statusNames = { available: '可用', used: '已用', revoked: '已撤回', expired: '已过期' }

async function load() {
  const current = listGuard.next()
  loading.value = true
  try {
    const { data, error } = await api.POST('/api/ops/list_customer_red_packets', { body: { customer_id: props.id } })
    if (!current()) return
    if (data) packets.value = data.items
    else toast.add({ title: errorText(error), color: 'error' })
  } finally {
    if (current()) loading.value = false
  }
}

const issueForm = useModalForm()
const { open: issueOpen, loading: staffLoading, saving: issuing } = issueForm
const kind = ref<'sold' | 'gift'>('sold')
const faceValue = ref('')
const price = ref('')
const expiresOn = ref('')
const sales = ref<string[]>([])
const payments = ref<Payment[]>([])
const paymentsTouched = ref(false)
const staff = ref<components['schemas']['StaffOption'][]>([])
// 按钮为什么点不了（DESIGN.md 按钮）：说第一个没填的，写在按钮栏左边。
const issueBlocked = computed(() => {
  if (staffLoading.value) return '员工加载中'
  if (!faceValue.value && !expiresOn.value) return '先填面额和有效期'
  if (!expiresOn.value) return '先填有效期'
  if (!faceValue.value) return '先填面额'
  if (kind.value === 'sold' && !price.value) return '填售价'
  if (kind.value === 'sold' && !sales.value.length) return '选业绩归属人'
  return ''
})

async function editIssue() {
  issueForm.begin(() => {
    kind.value = 'sold'
    faceValue.value = ''
    price.value = ''
    expiresOn.value = ''
    sales.value = []
    payments.value = []
    paymentsTouched.value = false
    staff.value = []
  })
  await issueForm.load(async (current) => {
    const { data, error } = await api.POST('/api/ops/list_staff_options', { body: {} })
    if (!current()) return
    if (data) staff.value = data.staff.filter(s => s.active)
    else toast.add({ title: errorText(error), color: 'error' })
  })
}

async function issue() {
  const body: components['schemas']['IssueRedPacketInput'] = { customer_id: props.id, kind: kind.value, face_value: faceValue.value, expires_on: expiresOn.value, payments: [] }
  if (kind.value === 'sold') {
    body.price = price.value
    body.sales_staff_ids = [...sales.value]
    body.payments = payments.value
  } else {
    body.payments = []
  }
  await issueForm.save(async (current) => {
    const { data, error } = await api.POST('/api/ops/issue_red_packet', { body })
    if (!current()) return
    if (data) {
      issueOpen.value = false
      await load()
    } else toast.add({ title: errorText(error), color: 'error' })
  })
}

const revokeForm = useModalForm()
const { open: revokeOpen, saving: revoking } = revokeForm
const target = ref<RedPacket | null>(null)
const reason = ref('')

function editRevoke(packet: RedPacket) {
  revokeForm.begin(() => {
    target.value = packet
    reason.value = ''
  })
}

async function revoke() {
  if (!target.value) return
  const body = { red_packet_id: target.value.id, reason: reason.value.trim() }
  await revokeForm.save(async (current) => {
    const { data, error } = await api.POST('/api/ops/revoke_red_packet', { body })
    if (!current()) return
    if (data) {
      revokeOpen.value = false
      await load()
    } else toast.add({ title: errorText(error), color: 'error' })
  })
}

onMounted(load)
defineExpose({ editIssue })
</script>

<template>
  <!-- 档案右栏：有红包才出现；发放红包在页头 ··· 菜单里（defineExpose）。 -->
  <section v-if="packets.length" data-testid="red-packets">
    <div class="flex h-7 items-center gap-2">
      <h2 class="text-base font-semibold text-default">红包</h2>
      <span class="ms-auto text-meta text-dimmed">{{ packets.length }} 个</span>
    </div>
    <div v-for="packet in packets" :key="packet.id" :data-red-packet="packet.id" class="space-y-1 border-t border-default py-2 text-sm first-of-type:border-t-0" :class="packet.status === 'available' ? '' : 'text-muted'">
      <p class="flex flex-wrap items-center gap-x-2 gap-y-1">
        <span class="tag bg-tag-gray">{{ packet.kind === 'sold' ? '售卖' : '赠送' }}</span>
        <span class="font-medium tabular-nums"><span class="font-normal text-muted">面额</span> {{ yuanFixed(packet.face_value) }}</span>
        <span v-if="packet.status !== 'available'" class="tag bg-tag-gray">{{ statusNames[packet.status] }}</span>
        <span class="ms-auto text-meta text-muted">有效期至 {{ packet.expires_on }}</span>
      </p>
      <p v-if="packet.price" class="text-meta text-muted">售价 {{ yuanFixed(packet.price) }} · 业绩归属人：{{ packet.sales_staff.map(s => s.name).join('、') }}</p>
      <p v-if="packet.order_id" class="text-meta text-muted">已用单据 {{ packet.order_id }} · 抵扣 {{ yuanFixed(packet.used_amount) }}</p>
      <p v-if="packet.revoke_reason" class="text-meta text-muted">撤回原因：{{ packet.revoke_reason }}</p>
      <UButton v-if="can('card.adjust') && (packet.status === 'available' || packet.status === 'expired')" size="sm" color="error" variant="ghost" class="-mx-2" @click="editRevoke(packet)">撤回</UButton>
    </div>
  </section>
  <UModal v-model:open="issueOpen" title="发放红包">
    <template #body>
      <div class="space-y-5">
        <div class="grid grid-cols-1 gap-4 sm:grid-cols-2">
          <UFormField label="发放方式"><MethodPicker v-model="kind" label="发放方式" :items="[{ label: '售卖', value: 'sold' }, { label: '赠送', value: 'gift' }]" /></UFormField>
          <UFormField label="有效期"><DateInput v-model="expiresOn" class="w-full" /></UFormField>
        </div>
        <div class="grid grid-cols-2 gap-4">
          <UFormField label="面额"><UInput v-model="faceValue" inputmode="decimal" class="w-full" /></UFormField>
          <UFormField v-if="kind === 'sold'" label="售价"><UInput v-model="price" inputmode="decimal" class="w-full" /></UFormField>
        </div>
        <template v-if="kind === 'sold'">
          <UFormField label="业绩归属人"><USelect v-model="sales" multiple :items="staff.map(s => ({ label: s.name, value: s.id }))" class="w-full" /></UFormField>
          <PaymentEditor v-model="payments" v-model:touched="paymentsTouched" :expected="price" />
        </template>
      </div>
    </template>
    <template #footer>
      <ModalActions @cancel="issueOpen = false">
        <template v-if="issueBlocked" #leading><span class="text-meta text-muted">{{ issueBlocked }}</span></template>
        <UButton :loading="issuing" :disabled="!!issueBlocked" :title="issueBlocked || undefined" @click="issue">发放</UButton>
      </ModalActions>
    </template>
  </UModal>
  <UModal v-model:open="revokeOpen" title="撤回红包">
    <template #body><UFormField label="撤回原因" required><UTextarea v-model="reason" :maxlength="200" class="w-full" /></UFormField></template>
    <template #footer>
      <ModalActions cancel-label="取消" @cancel="revokeOpen = false">
        <template v-if="!reason.trim()" #leading><span class="text-meta text-muted">先写撤回原因</span></template>
        <UButton :loading="revoking" :disabled="!reason.trim()" :title="reason.trim() ? undefined : '先写撤回原因'" color="error" @click="revoke">撤回</UButton>
      </ModalActions>
    </template>
  </UModal>
</template>
