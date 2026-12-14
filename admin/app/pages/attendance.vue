<script setup lang="ts">
import type { TableColumn, TableRow } from '@nuxt/ui'
import type { components } from '~/utils/api'

definePageMeta({ permission: 'attendance.manage', title: '考勤', art: 'clock' })
type Schema = components['schemas']

const api = useApi()
const toast = useToast()
const tab = ref('monthly')
const tabs = [
  { label: '月度考勤', value: 'monthly' },
  { label: '班次', value: 'shifts' }
]

// 营业日没读出来时，月份和班次都定不下来：原地给「重试」，别留一片空白。
const { businessDate: today, error: dayError, load: loadDay } = useStoreToday()
const calendarToday = ref(storeCalendarDay())
const currentMonth = ref('')
const month = ref('')
const summary = ref<Schema['AttendanceSummary'][]>([])
const summaryLoading = ref(false)
const summaryGuard = useRequestGuard()
const selected = ref<Schema['AttendanceSummary']>()
const detailOpen = ref(false)
const detail = useTemplateRef('detail')

function monthLabel(value: string) {
  if (!value) return ''
  const [year, monthNumber] = value.split('-')
  return `${year}年${Number(monthNumber)}月`
}

function shortDate(value: string) {
  const [, monthNumber, day] = value.split('-')
  return `${Number(monthNumber)}月${Number(day)}日`
}

function shiftText(shift: Schema['Shift'] | null | undefined) {
  return shift ? `${shift.name} ${shift.start_time}–${shift.end_time}` : '不按班次'
}

const summaryColumns: TableColumn<Schema['AttendanceSummary']>[] = [
  { accessorKey: 'staff', header: '员工' },
  { accessorKey: 'attendance_days', header: '出勤天数', meta: { class: { th: 'text-right', td: 'text-right tabular-nums' } } },
  { accessorKey: 'late_count', header: '迟到', meta: { class: { th: 'text-right', td: 'text-right tabular-nums' } } },
  { accessorKey: 'early_count', header: '早退', meta: { class: { th: 'text-right', td: 'text-right tabular-nums' } } },
  { accessorKey: 'missing_count', header: '缺卡', meta: { class: { th: 'text-right', td: 'text-right tabular-nums' } } },
  { accessorKey: 'approved_count', header: '已核准', meta: { class: { th: 'text-right', td: 'text-right tabular-nums' } } }
]

const shiftColumns: TableColumn<Schema['Shift']>[] = [
  { accessorKey: 'name', header: '名称' },
  { accessorKey: 'start_time', header: '上班' },
  { accessorKey: 'end_time', header: '下班' },
  { accessorKey: 'active', header: '状态' },
  { id: 'actions', header: '' }
]

const staffShiftColumns: TableColumn<Schema['StaffShiftEntry']>[] = [
  { accessorKey: 'staff', header: '员工' },
  { id: 'current', header: '当前班次' },
  { id: 'upcoming', header: '即将生效' },
  { id: 'actions', header: '' }
]

async function reloadSummary() {
  const current = summaryGuard.next()
  if (!month.value) {
    summary.value = []
    summaryLoading.value = false
    return
  }
  summaryLoading.value = true
  try {
    const { data, error } = await api.POST('/api/ops/list_attendance_summary', { body: { month: month.value } })
    if (!current()) return
    if (data) summary.value = data.entries
    else toast.add({ title: errorText(error), color: 'error' })
  } finally {
    if (current()) summaryLoading.value = false
  }
}

function openSummary(summary: Schema['AttendanceSummary']) {
  selected.value = summary
  detailOpen.value = true
}

function selectSummary(_event: Event, row: TableRow<Schema['AttendanceSummary']>) {
  openSummary(row.original)
}

const addPunchForm = useModalForm()
const { open: addPunchOpen, saving: addPunchSaving } = addPunchForm
const addPunchTarget = ref<Schema['AttendanceSummary'] | null>(null)
const punchForm = reactive({ staff_id: '', date: '', time: '', reason: '' })
const addPunchStaffItems = computed(() => addPunchTarget.value
  ? [{ label: addPunchTarget.value.staff.name, value: addPunchTarget.value.staff.id }]
  : summary.value.map(entry => ({ label: entry.staff.name + (entry.active ? '' : '（离职）'), value: entry.staff.id })))

function openAddPunch(staff?: Schema['AttendanceSummary']) {
  addPunchForm.begin(() => {
    addPunchTarget.value = staff ?? null
    Object.assign(punchForm, { staff_id: staff?.staff.id ?? '', date: calendarToday.value, time: '', reason: '' })
  })
}

async function savePunch() {
  if (timeError(punchForm.time)) return
  await addPunchForm.save(async (current) => {
    const staffId = punchForm.staff_id
    const { error } = await api.POST('/api/ops/add_punch', {
      body: { staff_id: staffId, at: storeInstant(punchForm.date, punchForm.time), reason: punchForm.reason }
    })
    if (error) {
      if (current()) toast.add({ title: errorText(error), color: 'error' })
      return
    }
    void reloadSummary()
    if (selected.value?.staff.id === staffId) void detail.value?.reload()
    if (!current()) return
    addPunchOpen.value = false
    toast.add({ title: '已补卡', color: 'success' })
  })
}

const shifts = ref<Schema['Shift'][]>([])
const shiftsLoading = ref(false)
const shiftsGuard = useRequestGuard()
const staffShifts = ref<Schema['StaffShiftEntry'][]>([])
const staffShiftsLoading = ref(false)
const staffShiftsGuard = useRequestGuard()

async function reloadShifts() {
  const current = shiftsGuard.next()
  shiftsLoading.value = true
  try {
    const { data, error } = await api.POST('/api/ops/list_shifts', { body: {} })
    if (!current()) return
    if (data) shifts.value = data.entries
    else toast.add({ title: errorText(error), color: 'error' })
  } finally {
    if (current()) shiftsLoading.value = false
  }
}

async function reloadStaffShifts() {
  if (!today.value) return
  const current = staffShiftsGuard.next()
  staffShiftsLoading.value = true
  try {
    const { data, error } = await api.POST('/api/ops/list_staff_shifts', { body: { date: today.value } })
    if (!current()) return
    if (data) staffShifts.value = data.entries
    else toast.add({ title: errorText(error), color: 'error' })
  } finally {
    if (current()) staffShiftsLoading.value = false
  }
}

const createShiftForm = useModalForm()
const { open: createShiftOpen, saving: createShiftSaving } = createShiftForm
const newShift = reactive({ name: '', start_time: '', end_time: '' })

function openCreateShift() {
  createShiftForm.begin(() => {
    Object.assign(newShift, { name: '', start_time: '', end_time: '' })
  })
}

async function saveShift() {
  if (timeError(newShift.start_time) || timeError(newShift.end_time)) return
  await createShiftForm.save(async (current) => {
    const { error } = await api.POST('/api/ops/create_shift', { body: { ...newShift } })
    if (error) {
      if (current()) toast.add({ title: errorText(error), color: 'error' })
      return
    }
    void reloadShifts()
    if (!current()) return
    createShiftOpen.value = false
    toast.add({ title: '已新建班次，可以给员工排上了', color: 'success' })
  })
}

const deactivateForm = useModalForm()
const { open: deactivateOpen, saving: deactivateSaving } = deactivateForm
const deactivateTarget = ref<Schema['Shift']>()

function askDeactivate(shift: Schema['Shift']) {
  deactivateForm.begin(() => {
    deactivateTarget.value = shift
  })
}

async function deactivateShift() {
  await deactivateForm.save(async (current) => {
    const { error } = await api.POST('/api/ops/deactivate_shift', { body: { id: deactivateTarget.value!.id } })
    if (error) {
      if (current()) toast.add({ title: errorText(error), color: 'error' })
      return
    }
    void reloadShifts()
    void reloadStaffShifts()
    if (!current()) return
    deactivateOpen.value = false
    toast.add({ title: '已停用', color: 'success' })
  })
}

const assignForm = useModalForm()
const { open: assignOpen, saving: assignSaving } = assignForm
const assignTarget = ref<Schema['StaffShiftEntry']>()
const assign = reactive<{ shift_id?: string, effective_from: string }>({ shift_id: undefined, effective_from: '' })
const activeShiftItems = computed(() => [
  { label: '不按班次', value: '__none__' },
  ...shifts.value.filter(shift => shift.active).map(shift => ({
    label: `${shift.name} ${shift.start_time}–${shift.end_time}`,
    value: shift.id
  }))
])
const activeShiftIds = computed(() => new Set(activeShiftItems.value.map(item => item.value)))
const currentShiftText = computed(() => {
  if (!assignTarget.value?.current) return '未指定'
  return shiftText(assignTarget.value.current.shift)
})

function askAssign(entry: Schema['StaffShiftEntry']) {
  assignForm.begin(() => {
    assignTarget.value = entry
    const currentShiftID = entry.current?.shift?.id
    if (!entry.current) assign.shift_id = undefined
    else if (!currentShiftID) assign.shift_id = '__none__'
    else assign.shift_id = activeShiftIds.value.has(currentShiftID) ? currentShiftID : undefined
    assign.effective_from = today.value
  })
}

async function saveAssign() {
  await assignForm.save(async (current) => {
    const { error } = await api.POST('/api/ops/set_staff_shift', {
      body: {
        staff_id: assignTarget.value!.staff.id,
        shift_id: assign.shift_id === '__none__' ? null : assign.shift_id,
        effective_from: assign.effective_from
      }
    })
    if (error) {
      if (current()) toast.add({ title: errorText(error), color: 'error' })
      return
    }
    void reloadStaffShifts()
    void reloadSummary()
    if (!current()) return
    assignOpen.value = false
    toast.add({ title: '班次已排好', color: 'success' })
  })
}

watch(month, () => {
  summary.value = []
  detailOpen.value = false
  selected.value = undefined
  addPunchOpen.value = false
  void reloadSummary()
})

async function start() {
  const data = await loadDay()
  if (!data) return
  currentMonth.value = data.business_date.slice(0, 7)
  month.value = currentMonth.value
  await Promise.all([reloadShifts(), reloadStaffShifts()])
}

onMounted(start)
</script>

<template>
  <div class="space-y-4">
    <UTabs v-model="tab" :items="tabs" :content="false" variant="link" color="neutral" class="w-fit" />

    <LoadError v-if="dayError && !today" title="考勤加载失败" :hint="dayError" @retry="start()" />
    <section v-else-if="tab === 'monthly'" class="space-y-4">
      <p class="text-sm text-muted">点一行看这个人每天的打卡</p>
      <PageActions>
        <DateInput v-model="month" month :max="currentMonth" aria-label="月份" class="w-36" />
        <UButton @click="openAddPunch()">补卡</UButton>
      </PageActions>
      <div class="overflow-x-auto">
        <UTable
          :data="summary"
          :columns="summaryColumns"
          :loading="summaryLoading"
          :aria-busy="summaryLoading"
          data-testid="attendance-table"
          @select="selectSummary"
        >
          <!-- 整行可点；名字做成按钮，键盘也能打开这个人的打卡明细。 -->
          <template #staff-cell="{ row }">
            <span class="inline-flex items-center gap-2">
              <PersonAvatar :name="row.original.staff.name" size="sm" />
              <button type="button" class="inline-flex min-h-6 items-center font-medium hover:underline" @click.stop="openSummary(row.original)">{{ row.original.staff.name }}</button>
              <span v-if="!row.original.active" class="text-muted">（离职）</span>
            </span>
          </template>
          <!-- 0 次留空，照 Notion 空属性；外层 span 要一直在，插槽空了表格会改显示原始数字。 -->
          <template #attendance_days-cell="{ row }"><span><template v-if="row.original.attendance_days">{{ row.original.attendance_days }}</template></span></template>
          <template #late_count-cell="{ row }"><span class="text-ink-red"><template v-if="row.original.late_count">{{ row.original.late_count }} 次 / {{ row.original.late_minutes }} 分钟</template></span></template>
          <template #early_count-cell="{ row }"><span class="text-ink-orange"><template v-if="row.original.early_count">{{ row.original.early_count }} 次 / {{ row.original.early_minutes }} 分钟</template></span></template>
          <template #missing_count-cell="{ row }"><span class="text-ink-red"><template v-if="row.original.missing_count">{{ row.original.missing_count }} 次</template></span></template>
          <template #approved_count-cell="{ row }"><span><template v-if="row.original.approved_count">{{ row.original.approved_count }} 次</template></span></template>
          <template #empty><EmptyState v-if="!summaryLoading" art="calendar" title="本月还没有考勤记录" /></template>
          <template #loading>
            <ListSkeleton />
          </template>
        </UTable>
      </div>
      <USlideover v-model:open="detailOpen" :modal="false" :title="`${selected?.staff.name ?? ''} · ${monthLabel(month)}`">
        <template #title>
          <span class="flex items-center gap-3"><PersonAvatar v-if="selected" :name="selected.staff.name" />{{ selected?.staff.name ?? '' }} · {{ monthLabel(month) }}</span>
        </template>
        <template #body>
          <AttendanceDetail
            v-if="selected"
            :key="`${month}:${selected.staff.id}`"
            ref="detail"
            :month="month"
            :staff-id="selected.staff.id"
            @changed="reloadSummary"
            @add-punch="openAddPunch"
          />
        </template>
      </USlideover>
    </section>

    <section v-else class="space-y-8">
      <div class="space-y-3">
        <div class="sec">
          <h2>班次</h2>
          <UButton size="xs" color="neutral" variant="ghost" class="ms-auto" @click="openCreateShift">新建班次</UButton>
        </div>
        <div class="overflow-x-auto">
          <UTable :data="shifts" :columns="shiftColumns" :loading="shiftsLoading" :aria-busy="shiftsLoading" :ui="{ tr: 'group/row' }" data-testid="shifts-table">
            <template #active-cell="{ row }"><span v-if="row.original.active" class="text-muted">在用</span><span v-else class="tag bg-tag-gray">已停用</span></template>
            <template #actions-cell="{ row }">
              <UButton v-if="row.original.active" size="sm" color="error" variant="ghost" class="opacity-0 group-hover/row:opacity-100 focus-visible:opacity-100 any-pointer-coarse:opacity-100" @click="askDeactivate(row.original)">停用</UButton>
            </template>
            <template #empty><EmptyState title="还没有班次" /></template>
            <template #loading>
              <ListSkeleton />
            </template>
          </UTable>
        </div>
      </div>

      <div class="space-y-3">
        <h2 class="sec">员工班次</h2>
        <div class="overflow-x-auto">
          <UTable :data="staffShifts" :columns="staffShiftColumns" :loading="staffShiftsLoading" :aria-busy="staffShiftsLoading" data-testid="staff-shifts-table">
            <template #staff-cell="{ row }">
              <span class="inline-flex items-center gap-2">
                <PersonAvatar :name="row.original.staff.name" size="sm" />
                <span>{{ row.original.staff.name }}{{ row.original.active ? '' : '（离职）' }}</span>
              </span>
            </template>
            <template #current-cell="{ row }">{{ row.original.current ? shiftText(row.original.current.shift) : '未指定' }}</template>
            <template #upcoming-cell="{ row }">
              <div v-for="upcoming in row.original.upcoming" :key="`${upcoming.effective_from}:${upcoming.shift?.id ?? 'none'}`" class="text-sm">
                {{ shortDate(upcoming.effective_from) }}起 {{ shiftText(upcoming.shift) }}
              </div>
            </template>
            <template #actions-cell="{ row }">
              <UButton v-if="row.original.active" size="sm" color="neutral" variant="ghost" @click="askAssign(row.original)">指定班次</UButton>
            </template>
            <template #empty><EmptyState title="还没有员工" /></template>
            <template #loading>
              <ListSkeleton />
            </template>
          </UTable>
        </div>
      </div>
    </section>

    <UModal v-model:open="addPunchOpen" title="补卡" description="在营业日结束时间前补卡，会算到前一个营业日。">
      <template #body>
        <div class="space-y-5">
          <UFormField label="员工"><USelect v-model="punchForm.staff_id" :items="addPunchStaffItems" :disabled="!!addPunchTarget" aria-label="员工" class="w-full" /></UFormField>
          <div class="grid grid-cols-1 gap-4 sm:grid-cols-2">
            <UFormField label="日期"><DateInput v-model="punchForm.date" :max="calendarToday" class="w-full" /></UFormField>
            <UFormField label="时间" :error="timeError(punchForm.time)"><TimeInput v-model="punchForm.time" class="w-full" /></UFormField>
          </div>
          <UFormField label="原因"><UInput v-model="punchForm.reason" :maxlength="100" class="w-full" /></UFormField>
        </div>
      </template>
      <template #footer>
        <ModalActions @cancel="addPunchOpen = false">
          <UButton :loading="addPunchSaving" @click="savePunch">补卡</UButton>
        </ModalActions>
      </template>
    </UModal>

    <UModal v-model:open="createShiftOpen" title="新建班次" description="班次建好后不能改时间，要改就新建一个再改指定。">
      <template #body>
        <div class="space-y-5">
          <UFormField label="名称"><UInput v-model="newShift.name" :maxlength="20" class="w-full" /></UFormField>
          <div class="grid grid-cols-1 gap-4 sm:grid-cols-2">
            <UFormField label="上班时间" :error="timeError(newShift.start_time)"><TimeInput v-model="newShift.start_time" class="w-full" /></UFormField>
            <UFormField label="下班时间" :error="timeError(newShift.end_time)"><TimeInput v-model="newShift.end_time" class="w-full" /></UFormField>
          </div>
        </div>
      </template>
      <template #footer>
        <ModalActions @cancel="createShiftOpen = false">
          <UButton :loading="createShiftSaving" @click="saveShift">新建</UButton>
        </ModalActions>
      </template>
    </UModal>

    <UModal v-model:open="deactivateOpen" :title="`停用班次「${deactivateTarget?.name ?? ''}」？`">
      <template #body>
        <p>已经指定的员工照常执行，直到改指定；停用后不能再指定给员工。</p>
      </template>
      <template #footer>
        <ModalActions cancel-label="取消" @cancel="deactivateOpen = false">
          <UButton color="error" :loading="deactivateSaving" @click="deactivateShift">停用</UButton>
        </ModalActions>
      </template>
    </UModal>

    <UModal v-model:open="assignOpen" :title="`指定班次：${assignTarget?.staff.name ?? ''}`" :description="`当前班次：${currentShiftText}`">
      <template #body>
        <div class="space-y-5">
          <UFormField label="班次"><USelect v-model="assign.shift_id" :items="activeShiftItems" placeholder="选择班次" aria-label="班次" class="w-full" /></UFormField>
          <UFormField label="生效日期" :help="'之前的日子仍按原来的班次计算'"><DateInput v-model="assign.effective_from" :min="today" class="w-full" /></UFormField>
        </div>
      </template>
      <template #footer>
        <ModalActions @cancel="assignOpen = false">
          <template v-if="!assign.shift_id" #leading><span class="text-meta text-muted">先选班次</span></template>
          <UButton :loading="assignSaving" :disabled="!assign.shift_id" :title="assign.shift_id ? undefined : '先选班次'" @click="saveAssign">指定</UButton>
        </ModalActions>
      </template>
    </UModal>
  </div>
</template>
