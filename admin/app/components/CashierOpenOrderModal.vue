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
  // 在职的人：预约的发型师停用了就不替他派。
  activeStaffIds: string[]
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
// 预约到店开单（设计审查 P1-9）：项目和发型师从预约带过来，开单和标完成、关联这张单由后端同一个事务完成。
const pendingAppointment = ref<Appointment | null>(null)
// 从「来了一位」或顾客档案开单时，认出的这位今天有约：提示一句，点了才按预约开单（不点，预约会一直挂着没到店）。
const todayAppointment = ref<Appointment | null>(null)
let appointmentSeq = 0
// 照上次预填（设计审查 P1-15）：认出的老顾客，按她最近一张结了的单上的服务项目先填好，做的人照常选；记下是哪天的，写在项目上面。
const lastVisit = ref('')
let prefillSeq = 0
let prefilled = ''

// itemIDs：从顾客档案「照这个开单」带来的上次项目，只预填项目，做的人照常选。
// appointment：从预约详情「到店开单」来，项目和发型师照预约填（fillFromAppointment）。
// staffID：从首页点开空着的员工来，之后选的项目先派给这位，照样能改。
// 每次打开记一个序号，读回来时弹窗已经关了或重开过就不填。
let beginSeq = 0
const assigned = ref('')
// 没开成的原因写在开单按钮旁边，改了内容就收起。
const saveError = ref('')
let floorReady: Promise<void> = Promise.resolve()

// 开好单关框时光标交给收银页：它把当前单滚到眼前（手机宽度）后自己把光标放回扫码框、不滚页面。弹窗自带的还光标
// 在关框动画结束后把光标还给打开前的扫码框，且会把它滚到眼前；要是落在收银页滚动之后，页面就被拉回顶上，
// 刚滚到的当前单又看不见了（e2e 手机宽度那条曾因此时好时坏）。取消、Esc 关框照旧由弹窗还光标。
let handOffFocus = false

function onCloseAutoFocus(event: Event) {
  if (handOffFocus) event.preventDefault()
}

// 打开时光标进第一个要填的（DESIGN.md「焦点」）：散客是找顾客的输入框，认出了人的是选项目；弹窗默认会落在「关闭」上。
function onOpenAutoFocus(event: Event) {
  const field = (event.target as HTMLElement | null)?.querySelector<HTMLElement>('[data-first-field]')
  if (!field) return
  event.preventDefault()
  field.focus()
}

function begin(who: Customer | null, deal: Deal | null = null, redemption: Redemption | null = null, itemIDs: string[] = [], appointment: Appointment | null = null, staffID = '') {
  beginSeq++
  handOffFocus = false
  assigned.value = props.activeStaffIds.includes(staffID) ? staffID : ''
  saveError.value = ''
  form.begin(() => {
    // 「来了一位」先问是谁：直接露出找顾客的输入框，散客不用管它。
    finding.value = !who && !deal && can('customer.view')
    customer.value = who
    gender.value = who?.gender === 'male' ? 'male' : 'female'
    designated.value = false
    backfill.value = false
    paperDate.value = props.businessDate ? addDays(props.businessDate, -1) : ''
    pendingDeal.value = deal
    pendingRedemption.value = redemption
    pendingAppointment.value = appointment
    todayAppointment.value = null
    appointmentSeq++
    lastVisit.value = ''
    // 重开弹窗：上一次还没回来的预填作废。
    prefillSeq++
    const preset = itemIDs.filter(id => props.items.some(item => item.id === id))
    rows.value = deal
      ? [{ item_id: deal.item_id, staff: {} }]
      : preset.map(id => ({ item_id: id, staff: {} }))
  })
  if (who && !deal && !appointment && !itemIDs.length) void prefillLast(who.id)
  if (who && !deal && !appointment) void findTodayAppointment(who.id)
  floorReady = staffFloor.load()
  if (appointment) fillFromAppointment(appointment)
}

// 照预约填项目，等在岗状态读到后把预约的发型师放进他那个岗位（停用了就不派）。
// 只填预约带来的那几行；等在岗状态的时候前台自己加的行不动。
function fillFromAppointment(appointment: Appointment) {
  const seq = beginSeq
  rows.value = [...appointment.items].sort((a, b) => a.position - b.position)
    .filter(({ item_id }) => props.items.some(item => item.id === item_id))
    .map(({ item_id }) => ({ item_id, staff: {} }))
  const presetRows = [...rows.value]
  const staffID = appointment.staff.id
  if (!props.activeStaffIds.includes(staffID)) return
  void floorReady.then(() => {
    if (seq === beginSeq && open.value && pendingAppointment.value?.id === appointment.id) placeStaff(staffID, presetRows.filter(row => rows.value.includes(row)))
  })
}

// 这位今天还没到店的预约；有几条时取离现在最近的。读失败不打断开单，照普通开单走。
async function findTodayAppointment(customerID: string) {
  const seq = ++appointmentSeq
  todayAppointment.value = null
  if (!can('booking.manage') || !props.businessDate) return
  const { data } = await api.POST('/api/ops/list_appointments', { body: { from: props.businessDate, to: props.businessDate } })
  if (seq !== appointmentSeq || !data || customer.value?.id !== customerID) return
  const away = (entry: Appointment) => Math.abs(Date.parse(entry.starts_at) - Date.now())
  todayAppointment.value = data.entries
    .filter(entry => entry.kind === 'appointment' && entry.status === 'confirmed' && !entry.order_id && entry.customer?.id === customerID)
    .sort((a, b) => away(a) - away(b))[0] ?? null
}

// 按预约开单：前台还没自己挑项目时换成预约的项目和发型师，挑过的不动，只把这张单挂到预约上。
function acceptAppointment(appointment: Appointment) {
  pendingAppointment.value = appointment
  assigned.value = ''
  finding.value = false
  backfill.value = false
  const replace = !rows.value.length || (!!lastVisit.value && untouchedPrefill())
  lastVisit.value = ''
  if (replace) fillFromAppointment(appointment)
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

// 从某位员工来的：新添的项目派给他，改过、清掉的不再填回去。
const placed = new WeakSet<OrderItemRow>()
watch(() => rows.value.length, async () => {
  const staffID = assigned.value
  const seq = beginSeq
  if (!staffID) return
  await floorReady
  if (seq !== beginSeq || !open.value) return
  const fresh = rows.value.filter(row => !placed.has(toRaw(row)))
  fresh.forEach(row => placed.add(toRaw(row)))
  placeStaff(staffID, fresh)
})
watch([rows, customer, gender, designated, backfill, paperDate, pendingAppointment], () => {
  saveError.value = ''
}, { deep: true })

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
  if (!pendingDeal.value && !pendingAppointment.value) void findTodayAppointment(who.id)
}

async function save() {
  const inputItems = orderItemsInput(rows.value, props.items)
  if (!inputItems.length) {
    toast.add({ title: '请选择项目', color: 'warning' })
    return
  }
  saveError.value = ''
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
        saveError.value = errorText(error)
        return
      }
      toast.add({ title: '已开单并关联团购券', color: 'success' })
      handOffFocus = true
      open.value = false
      emit('opened', data.order, true)
      return
    }
    const appointment = pendingAppointment.value
    // 预约到店开单：开单、完成预约和挂单在同一个事务里，不会出现单开了预约没挂上。
    const { data, error } = appointment
      ? await api.POST('/api/ops/open_appointment_order', {
          body: {
            appointment_id: appointment.id,
            customer_id: customer.value!.id,
            gender: gender.value,
            designated: designated.value,
            items: inputItems
          }
        })
      : await api.POST('/api/ops/open_order', {
          body: {
            customer_id: customer.value?.id,
            gender: gender.value,
            designated: designated.value,
            paper_date: backfill.value ? paperDate.value : undefined,
            items: inputItems
          }
        })
    // 预约到店开单已经成功后，即使保存中途关了弹窗也要通知页面重读；但不把刚开的另一个开单弹窗关掉。
    if (!current() && !(appointment && data)) return
    if (!data) {
      saveError.value = errorText(error)
      return
    }
    toast.add({ title: appointment ? '已开单并关联预约' : '已开单', color: 'success' })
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
  return `${list.length} 项，约 ${hours}，到 ${storeTime(end)}`
})

// 必填岗位可以先空着开单，结账前要补：开单时就写出来。
const unstaffed = computed(() => rows.value.some(row => props.items.find(item => item.id === row.item_id)?.positions.some(p => p.required && !row.staff[p.slot])))

// 来自预约时标题下写一句：几点约的谁，开好单这条预约就记为完成。在弹窗里认出来的写在顾客下面那一条，不重复写。
const appointmentLine = computed(() => {
  const appointment = pendingAppointment.value
  return appointment && !todayAppointment.value ? `${storeTime(appointment.starts_at)} 预约${appointment.staff.name}，开单后预约自动完成` : undefined
})

const customerLine = computed(() => {
  const c = customer.value
  if (!c) return ''
  return [c.phone, c.preferences].filter(Boolean).join('，')
})

defineExpose({ begin, open })
</script>

<!-- 大表单弹窗：顶上浅底一条写顾客，中间挑项目、选做的人，底栏左边几项多久、右边合计和开单。 -->
<template>
  <UModal v-model:open="open" :title="pendingDeal ? '团购立即开单' : '开单'" :description="appointmentLine" :ui="{ content: 'sm:max-w-[600px]' }" :content="{ onOpenAutoFocus, onCloseAutoFocus }">
    <template #body>
      <div class="space-y-4">
        <div>
          <p class="mb-2 text-meta text-muted">顾客</p>
          <!-- 手机宽度（设计审查 P2-20）放不下一行时，「认出顾客」和女客 / 男客折到第二行靠右，名字不被挤成一个字。 -->
          <div class="flex flex-wrap items-center gap-x-3 gap-y-2" data-testid="open-order-customer">
            <div class="min-w-0 grow basis-32">
              <p class="truncate text-base font-medium" :class="customer ? '' : 'text-muted'">{{ customer ? customerLabel(customer) : UNIDENTIFIED_CUSTOMER }}</p>
              <p v-if="customerLine" class="truncate text-meta text-muted">{{ customerLine }}</p>
            </div>
            <div class="ms-auto flex shrink-0 items-center gap-3">
              <UButton v-if="can('customer.view') && !finding && !pendingAppointment" size="sm" color="neutral" variant="ghost" data-testid="open-order-find-customer" @click="finding = true">{{ customer ? '换人' : '识别顾客' }}</UButton>
              <MethodPicker v-model="gender" label="顾客性别" :items="[{ label: '女客', value: 'female' }, { label: '男客', value: 'male' }]" />
            </div>
          </div>
          <SafetyNote :labels="customer?.active_safety_labels" class="mt-2" />
          <CustomerPicker v-if="finding" class="mt-2" :closable="!!customer || !!pendingDeal" @picked="pickCustomer" @cancel="finding = false" />
          <div v-if="todayAppointment && !backfill" class="mt-2 flex items-center gap-2 text-sm" role="status" data-testid="open-order-appointment">
            <span class="min-w-0 flex-1">{{ storeTime(todayAppointment.starts_at) }} 预约{{ todayAppointment.staff.name }}{{ pendingAppointment ? '，开单后预约自动完成' : '' }}</span>
            <UButton v-if="pendingAppointment" size="sm" color="neutral" variant="ghost" @click="pendingAppointment = null">不按预约</UButton>
            <UButton v-else size="sm" color="neutral" variant="ghost" @click="acceptAppointment(todayAppointment)">按预约开单</UButton>
          </div>
        </div>
        <p v-if="lastVisit && rows.length" class="mb-2 text-meta text-muted" data-testid="open-order-last">已按上次（{{ lastVisit }}）的项目预填</p>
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
          <span v-if="saveError" class="block text-meta text-pretty text-error" role="alert" data-testid="open-order-error">{{ saveError }}</span>
          <span v-else class="text-meta text-muted tabular-nums" data-testid="open-order-summary">{{ summary }}</span>
          <span v-if="unstaffed && !saveError" class="block text-meta text-muted" data-testid="open-order-unstaffed">必填岗位未选员工，结账前须补上</span>
        </template>
        <UButton :disabled="!picked.length" :loading="saving" @click="save">开单</UButton>
      </ModalActions>
    </template>
  </UModal>
</template>
