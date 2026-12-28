<script setup lang="ts">
import type { components } from '~/utils/api'

const props = defineProps<{ id: string }>()
const api = useApi()
const { can } = useMe()
type RedPacket = components['schemas']['RedPacket']
type Payment = components['schemas']['Payment']
const packets = ref<RedPacket[]>([])
const listAction = useGuardedAction()
const kept = useKept('customer-red-packets', { packets }, () => [props.id])
const usable = computed(() => packets.value.filter(packet => packet.status === 'available'))
const spent = computed(() => packets.value.filter(packet => packet.status !== 'available'))
const showSpent = ref(false)
const statusNames = { available: '可用', used: '已用', revoked: '已撤回', expired: '已过期' }

async function load() {
  await listAction.post(
    () => api.POST('/api/ops/list_customer_red_packets', { body: { customer_id: props.id } }),
    (data) => {
      packets.value = data.items
      kept.save()
    },
    { onError: kept.drop }
  )
}

const issueForm = useModalForm()
const staffRoster = useStaffRoster()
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
  if (!faceValue.value && !expiresOn.value) return '请填写面额和有效期'
  if (!expiresOn.value) return '请填写有效期'
  if (!faceValue.value) return '请填写面额'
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
  await issueForm.loadPost(
    () => staffRoster.load({ force: true }),
    (data) => {
      staff.value = data.staff.filter(s => s.active)
    }
  )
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
  await issueForm.post(
    () => api.POST('/api/ops/issue_red_packet', { body }),
    async () => {
      issueOpen.value = false
      await load()
    }
  )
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
  await revokeForm.post(
    () => api.POST('/api/ops/revoke_red_packet', { body }),
    async () => {
      revokeOpen.value = false
      await load()
    }
  )
}

onMounted(load)
defineExpose({ editIssue })
</script>

<template>
  <!-- 顾客档案右栏：有红包才出现，可用的一个一行，用过、过期、撤回的收起。发放红包在页头「更多」里（defineExpose）。 -->
  <section v-if="packets.length" class="facts" data-testid="red-packets" aria-label="红包">
    <template v-for="(group, k) in [usable, spent]" :key="k">
      <button v-if="k && spent.length" type="button" class="unfold" :aria-expanded="showSpent" @click="showSpent = !showSpent">{{ showSpent ? '收起历史红包' : `历史红包 ${spent.length} 个` }}</button>
      <template v-if="!k || showSpent">
        <div v-for="packet in group" :key="packet.id" :data-red-packet="packet.id" class="fact" :class="k ? 'text-muted' : ''">
          <div class="min-w-0 flex-1">
            <p class="text-muted">{{ packet.kind === 'sold' ? '售卖红包' : '赠送红包' }}<template v-if="k">，{{ statusNames[packet.status] }}</template></p>
            <p class="text-meta text-muted tabular-nums">有效期至 {{ packet.expires_on }}</p>
            <p v-if="packet.price" class="text-meta text-muted tabular-nums">售价 {{ yuanFixed(packet.price) }}，业绩归属人：{{ packet.sales_staff.map(s => s.name).join('、') }}</p>
            <p v-if="packet.order_id" class="text-meta wrap-anywhere text-muted tabular-nums">已用单据 {{ packet.order_id }}，抵扣 {{ yuanFixed(packet.used_amount) }}</p>
            <p v-if="packet.revoke_reason" class="text-meta wrap-anywhere text-muted">撤回原因：{{ packet.revoke_reason }}</p>
          </div>
          <span class="tabular-nums" :class="!k && 'text-base font-medium'">{{ yuanFixed(packet.face_value) }}</span>
          <UButton v-if="can('card.adjust') && (packet.status === 'available' || packet.status === 'expired')" size="sm" color="neutral" variant="ghost" @click="editRevoke(packet)">撤回</UButton>
        </div>
      </template>
    </template>
  </section>
  <FormModal v-model:open="issueOpen" title="发放红包" submit-label="发放" :loading="issuing" :blocked="issueBlocked" @submit="issue">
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
  </FormModal>
  <FormModal v-model:open="revokeOpen" title="撤回红包" body-class="" submit-label="撤回" submit-color="error" :loading="revoking" :blocked="reason.trim() ? '' : '请填写撤回原因'" @submit="revoke">
    <UFormField label="撤回原因" required><UTextarea v-model="reason" :maxlength="200" class="w-full" /></UFormField>
  </FormModal>
</template>
