<script setup lang="ts">
import type { components } from '~/utils/api'
import { formatAttendanceDateTime, formatAttendanceTime } from '~/utils/attendance'

type Schema = components['schemas']
const props = defineProps<{ month: string, staffId: string }>()
const emit = defineEmits<{ 'changed': [], 'add-punch': [staff: Schema['AttendanceSummary']] }>()
const api = useApi()
const toast = useToast()
const attendance = ref<Schema['StaffAttendance']>()
const loadAction = useGuardedAction()
const { busy: loading } = loadAction

const days = computed(() => [...(attendance.value?.days ?? [])].reverse())

function summaryText(summary: Schema['AttendanceSummary']) {
  return `出勤 ${summary.attendance_days} 天 · 迟到 ${summary.late_count} 次/${summary.late_minutes} 分钟 · 早退 ${summary.early_count} 次/${summary.early_minutes} 分钟 · 缺卡 ${summary.missing_count} 次 · 已核准 ${summary.approved_count} 次`
}

function punchText(punch: Schema['Punch']) {
  return punch.source === 'self' ? '本人打卡' : `补卡 · ${punch.reason} · ${punch.created_by.name}`
}

async function reload() {
  await loadAction.post(
    () => api.POST('/api/ops/get_staff_attendance', {
      body: { month: props.month, staff_id: props.staffId }
    }),
    (data) => {
      attendance.value = data
    }
  )
}

onMounted(reload)
defineExpose({ reload })

async function submitDetailModal(form: ReturnType<typeof useModalForm>, call: () => Promise<{ data?: unknown, error?: unknown }>, message: string) {
  await form.post(
    call,
    () => {
      form.open.value = false
      toast.add({ title: message, color: 'success' })
    },
    {
      onSaved: () => {
        emit('changed')
        void reload()
      }
    }
  )
}

const voidForm = useModalForm()
const { open: voidOpen, saving: voidSaving } = voidForm
const voidTarget = ref<Schema['Punch']>()
const voidReason = ref('')

function askVoid(punch: Schema['Punch']) {
  voidForm.begin(() => {
    voidTarget.value = punch
    voidReason.value = ''
  })
}

const saveVoid = () => submitDetailModal(voidForm, () => api.POST('/api/ops/void_punch', { body: { id: voidTarget.value!.id, reason: voidReason.value } }), '已作废补卡')

const approvalForm = useModalForm()
const { open: approvalOpen, saving: approvalSaving } = approvalForm
const approvalTarget = ref<Schema['AttendanceDay']>()
const approvalReason = ref('')

function askApprove(day: Schema['AttendanceDay']) {
  approvalForm.begin(() => {
    approvalTarget.value = day
    approvalReason.value = ''
  })
}

const saveApproval = () => submitDetailModal(
  approvalForm,
  () => api.POST('/api/ops/approve_attendance', {
    body: { staff_id: props.staffId, business_date: approvalTarget.value!.business_date, reason: approvalReason.value }
  }),
  '已核准'
)

const revokeForm = useModalForm()
const { open: revokeOpen, saving: revokeSaving } = revokeForm
const revokeTarget = ref<Schema['AttendanceDay']>()

function askRevoke(day: Schema['AttendanceDay']) {
  revokeForm.begin(() => {
    revokeTarget.value = day
  })
}

const saveRevoke = () => submitDetailModal(
  revokeForm,
  () => api.POST('/api/ops/revoke_attendance_approval', { body: { id: revokeTarget.value!.approval!.id } }),
  '已撤销核准'
)
</script>

<template>
  <div class="space-y-6" data-testid="attendance-detail" :aria-busy="loading">
    <section v-if="attendance">
      <div class="mb-3 flex flex-wrap items-center justify-between gap-2">
        <p data-testid="attendance-summary-line" class="text-sm">{{ summaryText(attendance.summary) }}</p>
        <UButton size="sm" color="neutral" variant="ghost" icon="i-lucide-clock" @click="emit('add-punch', attendance.summary)">给该员工补卡</UButton>
      </div>
      <EmptyState v-if="!days.length && !loading" title="本月还没有考勤明细" />
      <div v-else class="box overflow-hidden p-0">
        <div v-for="day in days" :key="day.business_date" data-testid="attendance-day" :data-date="day.business_date" class="space-y-1 border-t border-default px-3 py-2 text-sm first:border-t-0">
          <div class="flex flex-wrap items-center justify-between gap-2">
            <div class="flex flex-wrap items-center gap-2">
              <span class="font-medium tabular-nums">{{ day.business_date }}</span>
              <span v-if="day.late" class="tag bg-tag-red">迟到 {{ day.late_minutes }} 分钟</span>
              <span v-if="day.early" class="tag bg-tag-yellow">早退 {{ day.early_minutes }} 分钟</span>
              <span v-if="day.missing" class="tag bg-tag-red">缺卡</span>
            </div>
            <UButton v-if="(day.late || day.early || day.missing) && !day.approval" size="sm" color="neutral" variant="ghost" icon="i-lucide-check" @click="askApprove(day)">核准</UButton>
            <UButton v-if="day.approval" size="sm" color="neutral" variant="ghost" icon="i-lucide-undo-2" @click="askRevoke(day)">撤销核准</UButton>
          </div>
          <p class="text-muted">班次：{{ day.shift ? `${day.shift.name} ${day.shift.start_time}–${day.shift.end_time}` : '无班次' }} · 上班：{{ formatAttendanceTime(day.clock_in) }} · 下班：{{ formatAttendanceTime(day.clock_out) }}</p>
          <p v-if="day.approval" class="text-meta text-muted">
            已核准 · {{ day.approval.reason }} · {{ day.approval.approved_by.name }} · {{ formatAttendanceDateTime(day.approval.approved_at) }}
          </p>
          <div v-if="day.punches.length" class="space-y-0.5 border-s-2 border-default ps-3">
            <div v-for="punch in day.punches" :key="punch.id" data-testid="attendance-punch" class="group/row flex min-h-8 items-center justify-between gap-2 text-meta">
              <span :class="punch.voided ? 'text-muted line-through' : ''">
                {{ formatAttendanceTime(punch.at) }} · {{ punchText(punch) }}
                <template v-if="punch.voided">
                  · 已作废 · {{ punch.void_reason }} · {{ punch.voided_by?.name }}
                </template>
              </span>
              <UButton v-if="punch.source === 'manual' && !punch.voided" size="xs" color="error" variant="ghost" icon="i-lucide-ban" class="opacity-0 group-hover/row:opacity-100 focus-visible:opacity-100 any-pointer-coarse:opacity-100" @click="askVoid(punch)">作废</UButton>
            </div>
          </div>
        </div>
      </div>
    </section>

    <FormModal v-model:open="voidOpen" title="作废补卡" submit-label="作废" submit-color="error" :loading="voidSaving" @submit="saveVoid">
      <p v-if="voidTarget">补卡时间：{{ formatAttendanceDateTime(voidTarget.at) }}，原因：{{ voidTarget.reason }}</p>
      <UFormField label="作废原因"><UInput v-model="voidReason" :maxlength="100" class="w-full" /></UFormField>
    </FormModal>

    <FormModal
      v-model:open="approvalOpen"
      title="核准"
      :description="approvalTarget ? `${approvalTarget.business_date} 的异常：${[approvalTarget.late ? `迟到 ${approvalTarget.late_minutes} 分钟` : '', approvalTarget.early ? `早退 ${approvalTarget.early_minutes} 分钟` : '', approvalTarget.missing ? '缺卡' : ''].filter(Boolean).join(' · ')}` : undefined"
      submit-label="核准"
      :loading="approvalSaving"
      @submit="saveApproval"
    >
      <UFormField label="原因"><UInput v-model="approvalReason" :maxlength="100" class="w-full" /></UFormField>
    </FormModal>

    <FormModal v-model:open="revokeOpen" title="撤销核准" body-class="" submit-label="撤销" submit-color="error" :loading="revokeSaving" @submit="saveRevoke">
      <p>撤销 {{ revokeTarget?.business_date }} 的核准？撤销后这一天的异常重新计入统计。</p>
    </FormModal>
  </div>
</template>
