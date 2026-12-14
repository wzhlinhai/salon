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
// 照上次预填（设计审查 P1-15）：认出的老顾客，按她最近一张结了的单上的服务项目先填好，做的人照常选；记下是哪天的，写在项目上面。
const lastVisit = ref('')
let prefillSeq = 0
let prefilled = ''

// itemIDs：从顾客档案「照这个开单」带来的上次项目，只预填项目，做的人照常选。
// appointment：从预约详情「到店开单」来，项目按预约的顺序预填；staffID 是预约的发型师（停用了就由调用方给空），
// 等在岗状态读到后填进他那个岗位。每次打开记一个序号，读回来时弹窗已经关了或重开过就不填。
let beginSeq = 0

// 开好单关框时光标交给收银页：它把当前单滚到眼前（手机宽度）后自己把光标放回扫码框、不滚页面。弹窗自带的还光标
// 在关框动画结束后把光标还给打开前的扫码框，且会把它滚到眼前；要是落在收银页滚动之后，页面就被拉回顶上，
// 刚滚到的当前单又看不见了（e2e 手机宽度那条曾因此时好时坏）。取消、Esc 关框照旧由弹窗还光标。
let handOffFocus = false

function onCloseAutoFocus(event: Event) {
  if (handOffFocus) event.preventDefault()
}

function begin(who: Customer | null, deal: Deal | null = null, redemption: Redemption | null = null, itemIDs: string[] = [], appointment: Appointment | null = null, staffID: string | null = null) {
  if (appointment) itemIDs = [...appointment.items].sort((a, b) => a.position - b.position).map(item => item.item_id)
  const seq = ++beginSeq
  handOffFocus = false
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
    lastVisit.value = ''
    // 重开弹窗：上一次还没回来的预填作废。
    prefillSeq++
    const preset = itemIDs.filter(id => props.items.some(item => item.id === id))
    rows.value = deal
      ? [{ item_id: deal.item_id, staff: {} }]
      : preset.map(id => ({ item_id: id, staff: {} }))
  })
  if (who && !deal && !appointment && !itemIDs.length) void prefillLast(who.id)
  // 只填预约带来的那几行；等在岗状态的时候前台自己加的行不动。
  const presetRows = [...rows.value]
  void staffFloor.load().then(() => {
    if (staffID && seq === beginSeq && open.value) placeStaff(staffID, presetRows.filter(row => rows.value.includes(row)))
  })
}

// 预约的发型师放进每个项目里和他岗位一样的那一格；读到了岗位但对不上，放第一个必填岗位，再没有放第一格。
// 读不到他的岗位（没有 queue.view、读失败或他没设岗位）时只给只有一格的项目填，几格的不猜，免得把主剪放进助理格。
// 已经有人选了的项目不动。
function placeStaff(staffID: string, targets: OrderItemRow[]) {
  const positionID = staffFloor.floor.value?.staff.find(person => person.staff.id === staffID)?.position_id
  for (const row of targets) {
    if (Object.values(row.staff).some(Boolean)) continue
    const positions = [...(props.items.find(item => item.id === row.item_id)?.positions ?? [])].sort((a, b) => a.slot - b.slot)
    const slot = positionID
      ? positions.find(p => p.position_id === positionID) ?? positions.find(p => p.required) ?? positions[0]
      : positions.length === 1 ? positions[0] : undefined
    if (slot) row.staff[slot.slot] = staffID
  }
}

// 读这位顾客最近一张结了的单；读回来时弹窗关了、换了人、或者前台已经自己选了项目，就不填。
async function prefillLast(customerID: string) {
  if (!can('customer.view')) return
  const seq = ++prefillSeq
  const { data } = await api.POST('/api/ops/list_service_history', { body: { customer_id: customerID, limit: 20 } })
  if (seq !== prefillSeq || !open.value || customer.value?.id !== customerID || rows.value.length || pendingDeal.value || pendingAppointment.value) return
  const last = data?.items[0]
  if (!last) return
  const ids = data!.items.filter(row => row.order_id === last.order_id).map(row => row.item.id).filter(id => props.items.some(item => item.id === id))
  if (!ids.length) return
  rows.value = ids.map(id => ({ item_id: id, staff: {} }))
  prefilled = ids.join(',')
  lastVisit.value = monthDay(last.business_date)
}

// 预填的项目前台全删了：那句「照上次填好了」不再成立，之后自己挑的不再算照上次。
watch(() => rows.value.length, (count) => {
  if (!count) lastVisit.value = ''
})

function untouchedPrefill() {
  return rows.value.map(row => row.item_id).join(',') === prefilled && rows.value.every(row => !Object.values(row.staff).some(Boolean))
}

function monthDay(date: string) {
  const [, month, day] = date.split('-').map(Number)
  return `${month}/${day}`
}

function pickCustomer(who: Customer) {
  const changed = customer.value?.id !== who.id
  customer.value = who
  if (who.gender === 'male' || who.gender === 'female') gender.value = who.gender
  finding.value = false
  // 散客开着认出了人：还没选项目就照她上次的填。换了别人时，上一位的预填前台没动过就作废；动过的留着。
  if (changed && lastVisit.value) {
    if (untouchedPrefill()) rows.value = []
    lastVisit.value = ''
  }
  if (changed && !rows.value.length && !pendingDeal.value && !pendingAppointment.value) void prefillLast(who.id)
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
      handOffFocus = true
      open.value = false
      emit('opened', data.order, true)
      return
    }
    const appointment = pendingAppointment.value
    const { data, error } = await api.POST('/api/ops/open_order', {
      body: {
        customer_id: customer.value?.id,
        gender: gender.value,
        designated: designated.value,
        paper_date: backfill.value && !appointment ? paperDate.value : undefined,
        items: inputItems
      }
    })
    // 来自预约时单一开好就要挂回去：保存中途关了弹窗也照样挂、照样说一声，不然单开了预约没挂上没人知道。
    if (!current() && !(appointment && data)) return
    if (!data) {
      toast.add({ title: errorText(error), color: 'error' })
      return
    }
    if (appointment) {
      const linked = await api.POST('/api/ops/complete_appointment', { body: { id: appointment.id, order_id: data.id } })
      if (linked.error) {
        // 单已经开好了，只是没挂上预约：说清楚，让人去预约页手动完成。
        toast.add({ title: '已开单，但没能挂回预约', description: `${errorText(linked.error)}。可以在预约页点「完成」选这张单。`, color: 'warning' })
      } else {
        toast.add({ title: '已开单，预约已挂上这张单', color: 'success' })
      }
    } else {
      toast.add({ title: '已开单', color: 'success' })
    }
    // 中途关了又打开了别的开单，不把新开的那个关掉。
    if (current()) {
      handOffFocus = true
      open.value = false
    }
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

// 来自预约时标题下写一句：几点约的谁，开好单这条预约就记为完成。
const appointmentLine = computed(() => {
  const appointment = pendingAppointment.value
  return appointment ? `${storeTime(appointment.starts_at)} 约了${appointment.staff.name}，开好单这条预约记为完成` : undefined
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
  <UModal v-model:open="open" :title="pendingDeal ? '团购立即开单' : '开单'" :description="appointmentLine" :ui="{ content: 'sm:max-w-[600px]' }" :content="{ onCloseAutoFocus }">
    <template #body>
      <div class="space-y-4">
        <div>
          <p class="mb-2 text-meta text-muted">顾客</p>
          <!-- 手机宽度（设计审查 P2-20）放不下一行时，「认出顾客」和女客 / 男客折到第二行靠右，名字不被挤成一个字。 -->
          <div class="flex flex-wrap items-center gap-x-3 gap-y-2 rounded-card bg-side px-4 py-3" data-testid="open-order-customer">
            <PersonAvatar :name="customer ? customerLabel(customer) : '未'" />
            <div class="min-w-0 grow basis-32">
              <p class="truncate font-medium" :class="customer ? '' : 'text-muted'">{{ customer ? customerLabel(customer) : UNIDENTIFIED_CUSTOMER }}</p>
              <p v-if="customerLine" class="truncate text-meta text-muted">{{ customerLine }}</p>
            </div>
            <span v-if="customer?.active_safety_labels.length" class="tag shrink-0 bg-tag-red">有安全提醒</span>
            <div class="ms-auto flex shrink-0 items-center gap-3">
              <UButton v-if="can('customer.view') && !finding && !pendingAppointment" size="sm" color="neutral" variant="ghost" data-testid="open-order-find-customer" @click="finding = true">{{ customer ? '换人' : '认出顾客' }}</UButton>
              <MethodPicker v-model="gender" label="顾客性别" :items="[{ label: '女客', value: 'female' }, { label: '男客', value: 'male' }]" />
            </div>
          </div>
          <CustomerPicker v-if="finding" class="mt-2" @picked="pickCustomer" @cancel="finding = false" />
        </div>
        <p v-if="lastVisit && rows.length" class="-mb-2 text-meta text-muted" data-testid="open-order-last">照上次（{{ lastVisit }}）的项目填好了，可以改</p>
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
        <UButton :disabled="!picked.length" :loading="saving" @click="save">开单</UButton>
      </ModalActions>
    </template>
  </UModal>
</template>
