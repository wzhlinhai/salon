<script setup lang="ts">
import type { components } from '~/utils/api'
import type { OrderItemRow } from '~/components/OrderItemRows.vue'

// 收银开单弹窗：普通开单（可补录纸单），或核销团购券后立即开单（开单和关联券同一事务）。
type Order = components['schemas']['Order']
type Customer = components['schemas']['Customer']
type Item = components['schemas']['Item']
type Deal = components['schemas']['Deal']
type Redemption = components['schemas']['Redemption']
type Appointment = components['schemas']['Appointment']

const props = defineProps<{
  items: Item[]
  staffItems: { label: string, value: string }[]
  businessDate: string
  backfillMaxDays: number
}>()
const emit = defineEmits<{ opened: [order: Order, viaCoupon: boolean] }>()
const api = useApi()
const toast = useToast()
const { can } = useMe()
// 派人下拉要的在岗状态：每次打开弹窗读一次，谁在做、几点有约是此刻的（设计审查 P0-4）。
const staffFloor = useStaffFloor()
// 顶上顾客条里「认出顾客」：散客开着开着认出来了，或扫券开单时顾客报了手机号（设计审查 P0-2）。
const finding = ref(false)

const form = useModalForm()
const { open, saving } = form
const customer = ref<Customer | null>(null)
const gender = ref<'male' | 'female'>('female')
const designated = ref(false)
const backfill = ref(false)
const paperDate = ref('')
const rows = ref<OrderItemRow[]>([])
const pendingRedemption = ref<Redemption | null>(null)
const pendingDeal = ref<Deal | null>(null)
// 预约到店开单（设计审查 P1-9）：项目和发型师从预约带过来，开好单接着把预约标完成并关联这张单（两次请求，挂不上会提示去预约页手动完成）。
const pendingAppointment = ref<Appointment | null>(null)

// itemIDs：从顾客档案「照这个开单」带来的上次项目，只预填项目，做的人照常选。
// appointment：从预约详情「到店开单」来，项目按预约的顺序预填，发型师等在岗状态读到后填进他那个岗位。
function begin(who: Customer | null, deal: Deal | null = null, redemption: Redemption | null = null, itemIDs: string[] = [], appointment: Appointment | null = null) {
  if (appointment) itemIDs = [...appointment.items].sort((a, b) => a.position - b.position).map(item => item.item_id)
  form.begin(() => {
    finding.value = false
    customer.value = who
    gender.value = who?.gender === 'male' ? 'male' : 'female'
    designated.value = false
    backfill.value = false
    paperDate.value = props.businessDate ? addDays(props.businessDate, -1) : ''
    pendingDeal.value = deal
    pendingRedemption.value = redemption
    pendingAppointment.value = appointment
    const preset = itemIDs.filter(id => props.items.some(item => item.id === id))
    rows.value = deal
      ? [{ item_id: deal.item_id, staff: {} }]
      : preset.map(id => ({ item_id: id, staff: {} }))
  })
  void staffFloor.load().then(() => {
    if (appointment && open.value && pendingAppointment.value?.id === appointment.id) placeStaff(appointment.staff.id)
  })
}

// 预约的发型师放进每个项目里和他岗位一样的那一格；对不上就放第一个必填岗位，再没有就放第一格。
// 没有 queue.view 读不到岗位时也按必填、第一格放。已经有人选了的项目不动；停用了的发型师不填。
function placeStaff(staffID: string) {
  if (!props.staffItems.some(option => option.value === staffID)) return
  const positionID = staffFloor.floor.value?.staff.find(person => person.staff.id === staffID)?.position_id
  for (const row of rows.value) {
    if (Object.values(row.staff).some(Boolean)) continue
    const positions = [...(props.items.find(item => item.id === row.item_id)?.positions ?? [])].sort((a, b) => a.slot - b.slot)
    const slot = positions.find(p => p.position_id === positionID) ?? positions.find(p => p.required) ?? positions[0]
    if (slot) row.staff[slot.slot] = staffID
  }
}

function pickCustomer(who: Customer) {
  customer.value = who
  if (who.gender === 'male' || who.gender === 'female') gender.value = who.gender
  finding.value = false
}

async function save() {
  const inputItems = orderItemsInput(rows.value, props.items)
  if (!inputItems.length) {
    toast.add({ title: '请选择项目', color: 'warning' })
    return
  }
  await form.save(async (current) => {
    const redemption = pendingRedemption.value
    const deal = pendingDeal.value
    if (redemption && deal) {
      // 开单和关联团购券在同一个事务里，不会出现单开了券没关上。团购开单不支持补录。
      const { data, error } = await api.POST('/api/ops/open_groupbuy_order', {
        body: {
          customer_id: customer.value?.id,
          gender: gender.value,
          designated: designated.value,
          redemption_id: redemption.id,
          deal_id: deal.id,
          items: inputItems
        }
      })
      if (!current()) return
      if (!data) {
        toast.add({ title: errorText(error), color: 'error' })
        return
      }
      toast.add({ title: '已开单并关联团购券', color: 'success' })
      open.value = false
      emit('opened', data.order, true)
      return
    }
    const { data, error } = await api.POST('/api/ops/open_order', {
      body: {
        customer_id: customer.value?.id,
        gender: gender.value,
        designated: designated.value,
        paper_date: backfill.value && !pendingAppointment.value ? paperDate.value : undefined,
        items: inputItems
      }
    })
    if (!current()) return
    if (!data) {
      toast.add({ title: errorText(error), color: 'error' })
      return
    }
    const appointment = pendingAppointment.value
    if (appointment) {
      const linked = await api.POST('/api/ops/complete_appointment', { body: { id: appointment.id, order_id: data.id } })
      if (!current()) return
      if (linked.error) {
        // 单已经开好了，只是没挂上预约：说清楚，让人去预约页手动完成。
        toast.add({ title: '已开单，但没能挂回预约', description: `${errorText(linked.error)}。可以在预约页点「完成」选这张单。`, color: 'warning' })
      } else {
        toast.add({ title: '已开单，预约已挂上这张单', color: 'success' })
      }
    } else {
      toast.add({ title: '已开单', color: 'success' })
    }
    open.value = false
    emit('opened', data, false)
  })
}

// 底栏左边一句：几项、大约多久、做到几点（按项目服务时长相加，没设时长的不算）；右边按标价合计，实收以结账为准。
const picked = computed(() => rows.value.flatMap(r => props.items.find(i => i.id === r.item_id) ?? []))
const listTotal = computed(() => picked.value.reduce((sum, i) => sum + Number(i.price), 0))
const summary = computed(() => {
  const list = picked.value
  if (!list.length) return '未选择项目'
  const minutes = list.reduce((sum, i) => sum + i.duration_minutes, 0)
  if (!minutes || backfill.value) return `${list.length} 项`
  const end = new Date(Date.now() + minutes * 60_000)
  const hours = minutes >= 60 ? `${Math.round(minutes / 30) / 2} 小时` : `${minutes} 分钟`
  return `${list.length} 项 · 约 ${hours} · 到 ${storeTime(end)}`
})

const customerLine = computed(() => {
  const c = customer.value
  if (!c) return ''
  return [c.phone, c.preferences].filter(Boolean).join(' · ')
})

defineExpose({ begin, open })
</script>

<!-- 大表单弹窗（样稿 18）：顶上浅底一条写顾客，中间挑项目、选做的人，底栏左边几项多久、右边合计和开单。 -->
<template>
  <UModal v-model:open="open" :title="pendingDeal ? '团购立即开单' : '开单'" :ui="{ content: 'sm:max-w-[600px]' }">
    <template #body>
      <div class="space-y-4">
        <div>
          <p class="mb-2 text-meta text-muted">顾客</p>
          <div class="flex items-center gap-3 rounded-card bg-side px-4 py-3" data-testid="open-order-customer">
            <PersonAvatar :name="customer ? customerLabel(customer) : '未'" />
            <div class="min-w-0 flex-1">
              <p class="truncate font-medium" :class="customer ? '' : 'text-muted'">{{ customer ? customerLabel(customer) : UNIDENTIFIED_CUSTOMER }}</p>
              <p v-if="customerLine" class="truncate text-meta text-muted">{{ customerLine }}</p>
            </div>
            <span v-if="customer?.active_safety_labels.length" class="tag shrink-0 bg-tag-red">有安全提醒</span>
            <UButton v-if="can('customer.view') && !finding" size="sm" color="neutral" variant="ghost" class="shrink-0" data-testid="open-order-find-customer" @click="finding = true">{{ customer ? '换人' : '认出顾客' }}</UButton>
            <MethodPicker v-model="gender" label="顾客性别" :items="[{ label: '女客', value: 'female' }, { label: '男客', value: 'male' }]" />
          </div>
          <CustomerPicker v-if="finding" class="mt-2" @picked="pickCustomer" @cancel="finding = false" />
        </div>
        <p v-if="pendingAppointment" class="text-meta text-muted" data-testid="open-order-appointment">按 {{ storeTime(pendingAppointment.starts_at) }} 找{{ pendingAppointment.staff.name }}的预约开单，开好后这条预约就算到店。</p>
        <OrderItemRows v-model="rows" :items="items" :staff-items="staffItems" :floor="staffFloor.floor.value" :status-of="staffFloor.statusOf" />
        <div class="flex flex-wrap items-center gap-x-6 gap-y-2">
          <UCheckbox v-model="designated" label="顾客指定" />
          <UCheckbox v-if="!pendingDeal && !pendingAppointment" v-model="backfill" label="补录手工单" />
        </div>
        <UFormField v-if="backfill && !pendingDeal && !pendingAppointment" label="原单营业日" :help="`最多补录最近 ${backfillMaxDays} 个营业日`">
          <DateInput v-model="paperDate" :max="businessDate" :aria-label="'原单营业日'" />
        </UFormField>
      </div>
    </template>
    <template #footer>
      <ModalActions @cancel="open = false">
        <template #before>
          <span v-if="listTotal" class="me-2 font-semibold tabular-nums" data-testid="open-order-total">{{ yuan(listTotal) }}</span>
        </template>
        <template #leading>
          <span class="text-meta text-muted tabular-nums" data-testid="open-order-summary">{{ summary }}</span>
        </template>
        <UButton :loading="saving" @click="save">开单</UButton>
      </ModalActions>
    </template>
  </UModal>
</template>
