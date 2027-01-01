<script setup lang="ts">
import type { components } from '~/utils/api'
import type { StripItem } from '~/components/FigureStrip.vue'
import { formatAttendanceDateTime, formatAttendanceTime } from '~/utils/attendance'

// 一个人一个月的考勤：月历上只标异常，点一天在下面看打卡、核准、补卡；班次也在这里换。
type Schema = components['schemas']
type Day = Schema['AttendanceDay']
const props = defineProps<{ month: string, today: string, staffId: string, active: boolean }>()
const figures = defineModel<StripItem[]>('figures')
const api = useApi()
const toast = useToast()
const attendance = ref<Schema['StaffAttendance']>()
const shiftEntry = ref<Schema['StaffShiftEntry']>()
const picked = ref('')
const loadError = ref('')
const action = useGuardedAction()
const { busy } = action
const kept = useKept('staff-attendance', { attendance, shiftEntry, picked }, () => [props.month, props.staffId])

async function load() {
  loadError.value = ''
  await action.run(async (current) => {
    const [a, s] = await Promise.all([
      api.POST('/api/ops/get_staff_attendance', { body: { month: props.month, staff_id: props.staffId } }),
      api.POST('/api/ops/list_staff_shifts', { body: { date: props.today } })
    ])
    if (!current()) return
    if (!a.data) {
      kept.drop()
      loadError.value = errorText(a.error)
      return
    }
    attendance.value = a.data
    shiftEntry.value = s.data?.entries.find(e => e.staff.id === props.staffId)
    // 有没核对的异常就先打开第一天，省得在月历上找。
    if (!picked.value) picked.value = a.data.days.find(needsCheck)?.business_date ?? ''
    kept.save()
  })
}

onMounted(load)
onDataChanged(['attendance'], load)
watch(() => [props.month, props.staffId], () => {
  attendance.value = undefined
  shiftEntry.value = undefined
  picked.value = ''
  for (const form of [punchForm, voidForm, approvalForm, revokeForm, assignForm]) form.open.value = false
  void load()
})

const needsCheck = (day: Day) => (day.late || day.early || day.missing) && !day.approval
const byDate = computed(() => new Map(attendance.value?.days.map(day => [day.business_date, day])))
const day = computed(() => byDate.value.get(picked.value))

const odd = computed(() => {
  const s = attendance.value?.summary
  if (!s) return ''
  return [
    s.late_count ? `迟到 ${s.late_count} 次共 ${s.late_minutes} 分钟` : '',
    s.early_count ? `早退 ${s.early_count} 次共 ${s.early_minutes} 分钟` : '',
    s.missing_count ? `缺卡 ${s.missing_count} 次` : '',
    s.approved_count ? `已核准 ${s.approved_count} 次` : ''
  ].filter(Boolean).join('，')
})
watchEffect(() => {
  const days = { key: 'attendance', label: '出勤' }
  if (!attendance.value) figures.value = loadError.value ? [{ ...days, note: '加载失败' }] : undefined
  else figures.value = [{ ...days, text: String(attendance.value.summary.attendance_days), unit: '天', note: odd.value }]
})

function oddText(d: Day) {
  return [d.missing ? '缺卡' : '', d.late ? `迟到 ${d.late_minutes} 分钟` : '', d.early ? `早退 ${d.early_minutes} 分钟` : ''].filter(Boolean).join('，')
}

// 月历格子里的字：一格只放得下两个字，几样都有时写最要紧的。
function mark(d: Day | undefined) {
  if (!d) return ''
  if (d.approval) return '已核准'
  return d.missing ? '缺卡' : d.late ? '迟到' : d.early ? '早退' : ''
}

// 周一开头；前面空出来的格子是 0。
const cells = computed(() => {
  const first = new Date(`${props.month}-01T00:00:00Z`)
  const lead = (first.getUTCDay() + 6) % 7
  const count = new Date(Date.UTC(first.getUTCFullYear(), first.getUTCMonth() + 1, 0)).getUTCDate()
  return [...Array.from({ length: lead }, () => null), ...Array.from({ length: count }, (_, i) => {
    const date = `${props.month}-${String(i + 1).padStart(2, '0')}`
    const value = byDate.value.get(date)
    return { date, number: i + 1, day: value, worked: !!(value?.clock_in || value?.clock_out), mark: mark(value), today: date === props.today, future: date > props.today }
  })]
})

const shiftText = (shift: Schema['Shift'] | null | undefined) => shift ? `${shift.name} ${shift.start_time.slice(0, 5)}–${shift.end_time.slice(0, 5)}` : '不按班次'
const punchText = (punch: Schema['Punch']) => punch.source === 'self' ? '本人打卡' : `补卡，${punch.reason}，${punch.created_by.name}`

function submit(form: ReturnType<typeof useModalForm>, call: () => Promise<{ data?: unknown, error?: unknown }>, title: string, then?: () => void) {
  return form.post(call, () => {
    form.open.value = false
    then?.()
    toast.add({ title, color: 'success' })
  }, { onSaved: () => void load() })
}

const punchForm = useModalForm()
const { open: punchOpen, saving: punchSaving } = punchForm
const punch = reactive({ date: '', time: '', reason: '' })
const calendarToday = storeCalendarDay()

function askPunch() {
  punchForm.begin(() => {
    Object.assign(punch, { date: picked.value || (props.month === props.today.slice(0, 7) ? calendarToday : `${props.month}-01`), time: '', reason: '' })
  })
}

function savePunch() {
  if (timeError(punch.time)) return
  // 补完打开那一天，看得到补成了什么样。
  const { date } = punch
  return submit(punchForm, () => api.POST('/api/ops/add_punch', { body: { staff_id: props.staffId, at: storeInstant(date, punch.time), reason: punch.reason } }), '已补卡', () => {
    picked.value = date
  })
}

const voidForm = useModalForm()
const { open: voidOpen, saving: voidSaving } = voidForm
const voidTarget = ref<Schema['Punch']>()
const voidReason = ref('')

function askVoid(target: Schema['Punch']) {
  voidForm.begin(() => {
    voidTarget.value = target
    voidReason.value = ''
  })
}

const saveVoid = () => submit(voidForm, () => api.POST('/api/ops/void_punch', { body: { id: voidTarget.value!.id, reason: voidReason.value } }), '已作废补卡')

const approvalForm = useModalForm()
const { open: approvalOpen, saving: approvalSaving } = approvalForm
const approvalTarget = ref<Day>()
const approvalReason = ref('')

function askApprove(target: Day) {
  approvalForm.begin(() => {
    approvalTarget.value = target
    approvalReason.value = ''
  })
}

const saveApproval = () => submit(approvalForm, () => api.POST('/api/ops/approve_attendance', { body: { staff_id: props.staffId, business_date: approvalTarget.value!.business_date, reason: approvalReason.value } }), '已核准')

const revokeForm = useModalForm()
const { open: revokeOpen, saving: revokeSaving } = revokeForm
const revokeTarget = ref<Day>()

function askRevoke(target: Day) {
  revokeForm.begin(() => {
    revokeTarget.value = target
  })
}

const saveRevoke = () => submit(revokeForm, () => api.POST('/api/ops/revoke_attendance_approval', { body: { id: revokeTarget.value!.approval!.id } }), '已撤销核准')

// 指定班次
const NO_SHIFT = '__none__'
const assignForm = useModalForm()
const { open: assignOpen, saving: assignSaving, loading: assignLoading } = assignForm
const shifts = ref<Schema['Shift'][]>([])
const assign = reactive<{ shift_id?: string, effective_from: string }>({ shift_id: undefined, effective_from: '' })
const shiftItems = computed(() => [{ label: '不按班次', value: NO_SHIFT }, ...shifts.value.filter(s => s.active).map(s => ({ label: shiftText(s), value: s.id }))])

function askAssign() {
  assignForm.begin(() => {
    assign.shift_id = undefined
    assign.effective_from = props.today
  })
  void assignForm.loadPost(() => api.POST('/api/ops/list_shifts', { body: {} }), (data) => {
    shifts.value = data.entries
    const now = shiftEntry.value?.current
    const id = now ? now.shift?.id ?? NO_SHIFT : undefined
    // 正在用的班次停用了就不预选，逼着换一个。
    assign.shift_id = shiftItems.value.some(item => item.value === id) ? id : undefined
  })
}

const saveAssign = () => submit(assignForm, () => api.POST('/api/ops/set_staff_shift', {
  body: { staff_id: props.staffId, shift_id: assign.shift_id === NO_SHIFT ? null : assign.shift_id, effective_from: assign.effective_from }
}), '班次已排好')
</script>

<template>
  <BoxSection title="考勤" data-testid="attendance-detail" :aria-busy="busy">
    <template #aside><UButton size="sm" color="neutral" variant="ghost" @click="askPunch">补卡</UButton></template>
    <LoadError v-if="loadError && !attendance" title="考勤加载失败" :hint="loadError" @retry="load()" />
    <ListSkeleton v-else-if="!attendance" :rows="5" />
    <template v-else>
      <p class="text-sm text-muted tabular-nums" data-testid="attendance-summary-line">出勤 {{ attendance.summary.attendance_days }} 天<template v-if="odd">，{{ odd }}</template></p>

      <div class="days mt-4 tabular-nums" role="group" :aria-label="`${monthLabel(month)}考勤`">
        <span v-for="name in '一二三四五六日'" :key="name" class="pb-1 text-center text-meta text-dimmed" aria-hidden="true">{{ name }}</span>
        <template v-for="(cell, i) in cells" :key="cell?.date ?? `空${i}`">
          <button
            v-if="cell?.day"
            type="button"
            class="day"
            :class="[cell.worked && 'worked', cell.today && 'today', cell.date === picked && 'picked']"
            :aria-current="cell.today ? 'date' : undefined"
            :aria-pressed="cell.date === picked"
            :aria-label="`${dayLabel(cell.date)}${cell.mark ? `，${cell.mark}` : ''}`"
            data-testid="attendance-day"
            :data-date="cell.date"
            @click="picked = picked === cell.date ? '' : cell.date"
          >
            {{ cell.number }}<small v-if="cell.mark" :class="cell.day.approval ? 'text-dimmed' : 'font-medium'">{{ cell.mark }}</small>
          </button>
          <span v-else-if="cell" class="day" :class="cell.today ? 'today' : ['text-dimmed', cell.future && 'opacity-60']" :aria-current="cell.today ? 'date' : undefined">{{ cell.number }}</span>
          <span v-else />
        </template>
      </div>

      <div v-if="day" class="mt-3 rounded-card bg-fill px-4 py-3 text-sm" data-testid="attendance-picked">
        <div class="flex min-h-8 items-center justify-between gap-3">
          <p class="text-base font-medium tabular-nums">{{ dayLabel(day.business_date) }} {{ weekdayOf(day.business_date) }}<span v-if="oddText(day)" class="ms-2">{{ oddText(day) }}</span></p>
          <UButton v-if="needsCheck(day)" size="sm" color="neutral" variant="ghost" class="bg-page" @click="askApprove(day)">核准</UButton>
          <UButton v-else-if="day.approval" size="sm" color="neutral" variant="ghost" class="bg-page" @click="askRevoke(day)">撤销核准</UButton>
        </div>
        <p class="text-muted tabular-nums">{{ day.shift ? shiftText(day.shift) : '无班次' }}，上班 {{ formatAttendanceTime(day.clock_in) }}，下班 {{ formatAttendanceTime(day.clock_out) }}</p>
        <p v-if="day.approval" class="text-muted">已核准，{{ day.approval.reason }}，{{ day.approval.approved_by.name }}，{{ formatAttendanceDateTime(day.approval.approved_at) }}</p>
        <ul v-if="day.punches.length" class="mt-2">
          <li v-for="p in day.punches" :key="p.id" class="flex min-h-9 items-center justify-between gap-3 border-t border-line" data-testid="attendance-punch">
            <span class="tabular-nums" :class="p.voided && 'text-dimmed line-through'">{{ formatAttendanceTime(p.at) }}，{{ punchText(p) }}<template v-if="p.voided">，已作废，{{ p.void_reason }}，{{ p.voided_by?.name }}</template></span>
            <UButton v-if="p.source === 'manual' && !p.voided" size="sm" color="neutral" variant="ghost" class="bg-page" @click="askVoid(p)">作废</UButton>
          </li>
        </ul>
      </div>

      <div v-if="active" class="mt-3 -mb-2 flex min-h-11 items-center justify-between gap-4 border-t border-line pt-2 text-base" data-field="班次">
        <span class="text-muted">班次</span>
        <span class="flex items-center gap-3 tabular-nums">
          <span class="text-right" :class="!shiftEntry?.current && 'text-dimmed'">{{ shiftEntry?.current ? shiftText(shiftEntry.current.shift) : '未指定' }}<span v-for="next in shiftEntry?.upcoming" :key="next.effective_from" class="block text-meta text-dimmed">{{ dayLabel(next.effective_from) }}起 {{ shiftText(next.shift) }}</span></span>
          <UButton size="sm" color="neutral" variant="ghost" @click="askAssign">指定班次</UButton>
        </span>
      </div>
    </template>

    <FormModal v-model:open="punchOpen" title="补卡" description="营业日结束时间前的补卡计入前一营业日。" submit-label="补卡" :loading="punchSaving" @submit="savePunch">
      <div class="grid grid-cols-1 gap-4 sm:grid-cols-2">
        <UFormField label="日期"><DateInput v-model="punch.date" :max="calendarToday" class="w-full" /></UFormField>
        <UFormField label="时间" :error="timeError(punch.time)"><TimeInput v-model="punch.time" class="w-full" /></UFormField>
      </div>
      <UFormField label="原因"><UInput v-model="punch.reason" :maxlength="100" class="w-full" /></UFormField>
    </FormModal>
    <FormModal v-model:open="voidOpen" title="作废补卡" submit-label="作废" submit-color="error" :loading="voidSaving" @submit="saveVoid">
      <p v-if="voidTarget">补卡时间：{{ formatAttendanceDateTime(voidTarget.at) }}，原因：{{ voidTarget.reason }}</p>
      <UFormField label="作废原因"><UInput v-model="voidReason" :maxlength="100" class="w-full" /></UFormField>
    </FormModal>
    <FormModal v-model:open="approvalOpen" title="核准" :description="approvalTarget ? `${dayLabel(approvalTarget.business_date)}的异常：${oddText(approvalTarget)}` : undefined" submit-label="核准" :loading="approvalSaving" @submit="saveApproval">
      <UFormField label="原因"><UInput v-model="approvalReason" :maxlength="100" class="w-full" /></UFormField>
    </FormModal>
    <FormModal v-model:open="revokeOpen" title="撤销核准" body-class="" submit-label="撤销" submit-color="error" :loading="revokeSaving" @submit="saveRevoke">
      <p>撤销 {{ dayLabel(revokeTarget?.business_date ?? '') }} 的核准？撤销后当日异常重新计入统计。</p>
    </FormModal>
    <FormModal v-model:open="assignOpen" title="指定班次" submit-label="指定" :loading="assignSaving" :blocked="assignLoading ? '正在读取班次' : assign.shift_id ? '' : '请选择班次'" @submit="saveAssign">
      <UFormField label="班次"><USelect v-model="assign.shift_id" :items="shiftItems" placeholder="选择班次" aria-label="班次" class="w-full" /></UFormField>
      <UFormField label="生效日期" help="生效日之前按原班次计算"><DateInput v-model="assign.effective_from" :min="today" class="w-full" /></UFormField>
    </FormModal>
  </BoxSection>
</template>

<style scoped>
.days { display: grid; grid-template-columns: repeat(7, minmax(0, 1fr)); gap: 4px; }
.day { display: flex; height: 48px; flex-direction: column; align-items: center; justify-content: center; border-radius: 8px; font-size: 14px; line-height: 18px; }
.day small { font-size: 12px; line-height: 14px; }
.worked { background: var(--color-fill); }
.today { font-weight: 600; box-shadow: inset 0 0 0 1.5px var(--color-ink); }
button.day:hover { background: var(--color-fill-hover); }
button.picked { background: var(--color-ink); color: var(--ui-bg); }
button.picked small { color: inherit; }
</style>
