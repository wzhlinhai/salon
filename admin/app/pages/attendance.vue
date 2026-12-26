<script setup lang="ts">
import type { components } from '~/utils/api'

definePageMeta({ permission: 'attendance.manage', title: '考勤' })
type Schema = components['schemas']

const api = useApi()
const toast = useToast()
const tab = useQueryChoice('tab', ['monthly', 'shifts'], 'monthly')
const tabs = [
  { key: 'monthly' as const, label: '月度考勤' },
  { key: 'shifts' as const, label: '班次' }
]

// 营业日没读出来时，月份和班次都定不下来：原地给「重试」，别留一片空白。
const { businessDate: today, error: dayError, load: loadDay } = useStoreToday()
const calendarToday = ref(storeCalendarDay())
const currentMonth = ref('')
const month = ref('')
const summary = ref<Schema['AttendanceSummary'][]>([])
const summaryAction = useGuardedAction()
const { busy: summaryLoading } = summaryAction
const selected = ref<Schema['AttendanceSummary']>()
const detailOpen = ref(false)
const detail = useTemplateRef('detail')

const shiftText = (shift: Schema['Shift'] | null | undefined) => shift ? `${shift.name} ${shift.start_time}–${shift.end_time}` : '不按班次'

function saveAttendanceModal<R extends { data?: unknown, error?: unknown }>(
  form: ReturnType<typeof useModalForm>,
  call: () => Promise<R>,
  title: string,
  onSaved: () => void
) {
  return form.post(call, () => {
    form.open.value = false
    toast.add({ title, color: 'success' })
  }, { onSaved })
}

// 有迟到、早退、缺卡的排在前面，其余按原顺序跟在后面。
const odd = (row: Schema['AttendanceSummary']) => row.late_count + row.early_count + row.missing_count > 0
const groups = computed(() => {
  const flagged = summary.value.filter(odd)
  const fine = summary.value.filter(row => !odd(row))
  if (!flagged.length) return [{ title: '', rows: fine }]
  return [{ title: `待核对 ${flagged.length} 人`, rows: flagged }, { title: `正常 ${fine.length} 人`, rows: fine }].filter(group => group.rows.length)
})
const countColumns = [
  { count: 'late_count', minutes: 'late_minutes', label: '迟到' },
  { count: 'early_count', minutes: 'early_minutes', label: '早退' },
  { count: 'missing_count', minutes: null, label: '缺卡' },
  { count: 'approved_count', minutes: null, label: '已核准' }
] as const

async function reloadSummary() {
  if (!month.value) {
    summaryAction.invalidate()
    summary.value = []
    return
  }
  await summaryAction.post(
    () => api.POST('/api/ops/list_attendance_summary', { body: { month: month.value } }),
    (data) => {
      summary.value = data.entries
    }
  )
}

function openSummary(summary: Schema['AttendanceSummary']) {
  selected.value = summary
  detailOpen.value = true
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

function savePunch() {
  if (timeError(punchForm.time)) return
  const staffId = punchForm.staff_id
  return saveAttendanceModal(
    addPunchForm,
    () => api.POST('/api/ops/add_punch', { body: { staff_id: staffId, at: storeInstant(punchForm.date, punchForm.time), reason: punchForm.reason } }),
    '已补卡',
    () => {
      void reloadSummary()
      if (selected.value?.staff.id === staffId) void detail.value?.reload()
    }
  )
}

const shifts = ref<Schema['Shift'][]>([])
const shiftsAction = useGuardedAction()
const { busy: shiftsLoading } = shiftsAction
const staffShifts = ref<Schema['StaffShiftEntry'][]>([])
const staffShiftsAction = useGuardedAction()
const { busy: staffShiftsLoading } = staffShiftsAction

async function reloadShifts() {
  await shiftsAction.post(
    () => api.POST('/api/ops/list_shifts', { body: {} }),
    (data) => {
      shifts.value = data.entries
    }
  )
}

async function reloadStaffShifts() {
  if (!today.value) return
  await staffShiftsAction.post(
    () => api.POST('/api/ops/list_staff_shifts', { body: { date: today.value } }),
    (data) => {
      staffShifts.value = data.entries
    }
  )
}

const createShiftForm = useModalForm()
const { open: createShiftOpen, saving: createShiftSaving } = createShiftForm
const newShift = reactive({ name: '', start_time: '', end_time: '' })

function openCreateShift() {
  createShiftForm.begin(() => {
    Object.assign(newShift, { name: '', start_time: '', end_time: '' })
  })
}

function saveShift() {
  if (timeError(newShift.start_time) || timeError(newShift.end_time)) return
  return saveAttendanceModal(
    createShiftForm,
    () => api.POST('/api/ops/create_shift', { body: { ...newShift } }),
    '班次已新建',
    () => void reloadShifts()
  )
}

const deactivateForm = useModalForm()
const { open: deactivateOpen, saving: deactivateSaving } = deactivateForm
const deactivateTarget = ref<Schema['Shift']>()

function askDeactivate(shift: Schema['Shift']) {
  deactivateForm.begin(() => {
    deactivateTarget.value = shift
  })
}

function deactivateShift() {
  return saveAttendanceModal(
    deactivateForm,
    () => api.POST('/api/ops/deactivate_shift', { body: { id: deactivateTarget.value!.id } }),
    '已停用',
    () => {
      void reloadShifts()
      void reloadStaffShifts()
    }
  )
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

function saveAssign() {
  return saveAttendanceModal(
    assignForm,
    () => api.POST('/api/ops/set_staff_shift', {
      body: {
        staff_id: assignTarget.value!.staff.id,
        shift_id: assign.shift_id === '__none__' ? null : assign.shift_id,
        effective_from: assign.effective_from
      }
    }),
    '班次已排好',
    () => {
      void reloadStaffShifts()
      void reloadSummary()
    }
  )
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
  <div class="space-y-6">
    <ViewTabs v-model="tab" :items="tabs" label="考勤视图" />

    <LoadError v-if="dayError && !today" title="考勤加载失败" :hint="dayError" @retry="start()" />
    <section v-else-if="tab === 'monthly'" class="space-y-4">
      <PageActions>
        <MonthPicker v-model="month" label="月份" :max="currentMonth" />
        <PrimaryAction>
          <UButton @click="openAddPunch()">补卡</UButton>
        </PrimaryAction>
      </PageActions>
      <div data-testid="attendance-table" :aria-busy="summaryLoading">
        <ListSkeleton v-if="summaryLoading && !summary.length" />
        <EmptyState v-else-if="!summary.length" title="本月暂无考勤记录" />
        <div v-else class="-mx-3 overflow-x-auto px-3">
          <table class="roster middle">
            <thead>
              <tr>
                <th>员工</th><th class="text-right">出勤</th><th v-for="c in countColumns" :key="c.count" class="text-right">{{ c.label }}</th>
              </tr>
            </thead>
            <template v-for="group in groups" :key="group.title">
              <thead v-if="group.title"><tr class="group-title"><th colspan="6" scope="rowgroup">{{ group.title }}</th></tr></thead>
              <tbody>
                <tr v-for="row in group.rows" :key="row.staff.id" class="person" @click="openSummary(row)">
                  <td>
                    <span class="flex items-center gap-3 whitespace-nowrap">
                      <StaffFace :name="row.staff.name" class="size-9 rounded-photo text-sm" />
                      <span><button type="button" class="font-medium" @click.stop="openSummary(row)">{{ row.staff.name }}</button><span v-if="!row.active" class="text-meta text-dimmed">（离职）</span></span>
                    </span>
                  </td>
                  <td class="text-right whitespace-nowrap" :class="!row.attendance_days && 'text-dimmed'">{{ row.attendance_days ? `${row.attendance_days} 天` : '—' }}</td>
                  <td v-for="c in countColumns" :key="c.count" class="text-right whitespace-nowrap">
                    <template v-if="row[c.count]"><span class="font-medium">{{ row[c.count] }} 次</span><p v-if="c.minutes">{{ row[c.minutes] }} 分钟</p></template>
                    <span v-else class="text-dimmed">—</span>
                  </td>
                </tr>
              </tbody>
            </template>
          </table>
        </div>
      </div>
      <USlideover v-model:open="detailOpen" :modal="false" :title="`${selected?.staff.name ?? ''}，${monthLabel(month)}`">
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

    <!-- 左边给人排班，右边是班次本身。 -->
    <div v-else class="home-two items-start pt-2">
      <section data-testid="staff-shifts-table" :aria-busy="staffShiftsLoading">
        <h2 class="text-lead font-semibold">员工班次</h2>
        <ListSkeleton v-if="staffShiftsLoading && !staffShifts.length" />
        <EmptyState v-else-if="!staffShifts.length" title="暂无员工" />
        <div v-else class="-mx-3 overflow-x-auto px-3">
          <table class="roster middle">
            <thead><tr><th>员工</th><th>当前班次</th><th>即将生效</th><th><span class="sr-only">操作</span></th></tr></thead>
            <tbody>
              <tr v-for="row in staffShifts" :key="row.staff.id">
                <td><span class="flex items-center gap-3"><StaffFace :name="row.staff.name" class="size-9 rounded-photo text-sm" /><span class="font-medium">{{ row.staff.name }}<span v-if="!row.active" class="text-meta font-normal text-dimmed">（离职）</span></span></span></td>
                <td :class="!row.current && 'text-dimmed'">{{ row.current ? shiftText(row.current.shift) : '未指定' }}</td>
                <td>
                  <div v-for="upcoming in row.upcoming" :key="`${upcoming.effective_from}:${upcoming.shift?.id ?? 'none'}`" class="text-sm">{{ shortDate(upcoming.effective_from) }}起 {{ shiftText(upcoming.shift) }}</div>
                  <span v-if="!row.upcoming.length" class="text-dimmed">—</span>
                </td>
                <td class="text-right"><UButton v-if="row.active" size="sm" color="neutral" variant="ghost" class="whitespace-nowrap" @click="askAssign(row)">指定班次</UButton></td>
              </tr>
            </tbody>
          </table>
        </div>
      </section>

      <section data-testid="shifts-table" :aria-busy="shiftsLoading">
        <header class="flex items-center justify-between">
          <h2 class="text-lead font-semibold">班次</h2>
          <UButton size="sm" color="neutral" variant="ghost" @click="openCreateShift">新建班次</UButton>
        </header>
        <ListSkeleton v-if="shiftsLoading && !shifts.length" />
        <EmptyState v-else-if="!shifts.length" title="暂无班次" />
        <ul v-else class="mt-1">
          <li v-for="shift in shifts" :key="shift.id" class="flex min-h-15 items-center gap-3 border-b border-line py-2" :class="!shift.active && 'text-dimmed'" :data-shift="shift.name">
            <span class="min-w-0 flex-1 truncate text-base font-medium">{{ shift.name }}</span>
            <span class="text-base tabular-nums">{{ shift.start_time }}–{{ shift.end_time }}</span>
            <span class="flex w-16 justify-end"><UButton v-if="shift.active" size="sm" color="neutral" variant="ghost" @click="askDeactivate(shift)">停用</UButton><span v-else class="text-meta">已停用</span></span>
          </li>
        </ul>
      </section>
    </div>

    <FormModal v-model:open="addPunchOpen" title="补卡" description="营业日结束时间前的补卡计入前一营业日。" submit-label="补卡" :loading="addPunchSaving" @submit="savePunch">
      <UFormField label="员工"><USelect v-model="punchForm.staff_id" :items="addPunchStaffItems" :disabled="!!addPunchTarget" aria-label="员工" class="w-full" /></UFormField>
      <div class="grid grid-cols-1 gap-4 sm:grid-cols-2">
        <UFormField label="日期"><DateInput v-model="punchForm.date" :max="calendarToday" class="w-full" /></UFormField>
        <UFormField label="时间" :error="timeError(punchForm.time)"><TimeInput v-model="punchForm.time" class="w-full" /></UFormField>
      </div>
      <UFormField label="原因"><UInput v-model="punchForm.reason" :maxlength="100" class="w-full" /></UFormField>
    </FormModal>

    <FormModal v-model:open="createShiftOpen" title="新建班次" description="班次时间创建后不可修改。" submit-label="新建" :loading="createShiftSaving" @submit="saveShift">
      <UFormField label="名称"><UInput v-model="newShift.name" :maxlength="20" class="w-full" /></UFormField>
      <div class="grid grid-cols-1 gap-4 sm:grid-cols-2">
        <UFormField label="上班时间" :error="timeError(newShift.start_time)"><TimeInput v-model="newShift.start_time" class="w-full" /></UFormField>
        <UFormField label="下班时间" :error="timeError(newShift.end_time)"><TimeInput v-model="newShift.end_time" class="w-full" /></UFormField>
      </div>
    </FormModal>

    <FormModal v-model:open="deactivateOpen" :title="`停用班次「${deactivateTarget?.name ?? ''}」？`" body-class="" submit-label="停用" submit-color="error" :loading="deactivateSaving" @submit="deactivateShift">
      <p>已指定的员工继续执行，停用后不可再指定。</p>
    </FormModal>

    <FormModal v-model:open="assignOpen" :title="`指定班次：${assignTarget?.staff.name ?? ''}`" :description="`当前班次：${currentShiftText}`" submit-label="指定" :loading="assignSaving" :blocked="assign.shift_id ? '' : '请选择班次'" @submit="saveAssign">
      <UFormField label="班次"><USelect v-model="assign.shift_id" :items="activeShiftItems" placeholder="选择班次" aria-label="班次" class="w-full" /></UFormField>
      <UFormField label="生效日期" :help="'生效日之前按原班次计算'"><DateInput v-model="assign.effective_from" :min="today" class="w-full" /></UFormField>
    </FormModal>
  </div>
</template>
