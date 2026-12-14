<script setup lang="ts">
import type { components } from '~/utils/api'

const menuOpen = defineModel<boolean>('menuOpen', { default: false })

type AttendanceDay = components['schemas']['AttendanceDay']

const api = useApi()
const toast = useToast()
const { me, can } = useMe()

const { punch } = usePunch()
const attendance = useModalForm()
const { open: attendanceOpen, loading: attendanceLoading } = attendance
const attendanceMonth = ref('')
const attendanceDays = ref<AttendanceDay[]>([])
const passwordOpen = ref(false)
const helpOpen = ref(false)

function currentMonth() {
  return storeMonth()
}

function openAttendance() {
  attendance.begin(() => {
    attendanceMonth.value = currentMonth()
    attendanceDays.value = []
  })
  void attendance.load(async (current) => {
    const { data, error } = await api.POST('/api/ops/list_my_attendance', { body: { month: attendanceMonth.value } })
    if (!current()) return
    if (!data) {
      toast.add({ title: errorText(error), color: 'error' })
      return
    }
    attendanceDays.value = data.days
  })
}

function openPassword() {
  passwordOpen.value = true
}

function openHelp() {
  helpOpen.value = true
}

function logout() {
  setToken(null)
  me.value = null
  navigateTo('/login')
}

// 名字下面一行小字：岗位，没有岗位就用角色名，老板显示"老板"。
const roleLine = computed(() => {
  const staff = me.value?.staff
  if (!staff) return ''
  return staff.position?.name || staff.roles.map(role => role.name).join('、') || (me.value?.is_owner ? '老板' : '')
})

const menuItems = computed(() => {
  const main = []
  if (can('attendance.clock')) {
    main.push({ label: '打卡', icon: 'i-lucide-clock-3', onSelect: punch })
    main.push({ label: '我的考勤', icon: 'i-lucide-calendar-check', onSelect: openAttendance })
  }
  main.push({ label: '修改密码', icon: 'i-lucide-key-round', onSelect: openPassword })
  main.push({ label: '使用说明与快捷键', icon: 'i-lucide-help-circle', onSelect: openHelp })
  return [main, [{ label: '退出登录', icon: 'i-lucide-log-out', onSelect: logout }]]
})
</script>

<template>
  <UDropdownMenu v-model:open="menuOpen" :items="menuItems" :content="{ align: 'start', side: 'top' }">
    <button
      type="button"
      data-testid="personal-menu"
      class="flex min-h-7 w-full min-w-0 items-center gap-2 rounded-md px-2 py-2 text-start text-default hover:bg-hover"
      :aria-label="me?.staff.name || '个人菜单'"
    >
      <span class="grid size-[26px] shrink-0 place-items-center rounded-full bg-tag-gray text-xs font-semibold" aria-hidden="true">{{ me?.staff.name.slice(0, 1) }}</span>
      <span class="min-w-0 leading-tight">
        <span class="block truncate">{{ me?.staff.name }}</span>
        <small v-if="roleLine" class="block truncate text-xs text-muted">{{ roleLine }}</small>
      </span>
      <UIcon name="i-lucide-chevrons-up-down" class="ms-auto size-4 shrink-0 text-dimmed" aria-hidden="true" />
    </button>
  </UDropdownMenu>

  <UModal v-model:open="attendanceOpen" title="我的考勤">
    <template #body>
      <ListSkeleton v-if="attendanceLoading" :rows="3" />
      <EmptyState v-else-if="!attendanceDays.length" title="这个月还没有考勤记录。" />
      <div v-else class="space-y-1">
        <div
          v-for="day in attendanceDays"
          :key="day.business_date"
          class="flex min-h-10 items-center gap-3 border-b border-default py-2 text-sm last:border-b-0"
        >
          <span class="w-24 tabular-nums">{{ day.business_date }}</span>
          <span class="w-32 tabular-nums text-muted">{{ clockTime(day.clock_in) }} – {{ clockTime(day.clock_out) }}</span>
          <span v-if="day.missing" class="tag bg-tag-red">缺卡</span>
          <span v-else-if="day.late" class="tag bg-tag-red">迟到</span>
          <span v-else-if="day.early" class="tag bg-tag-yellow">早退</span>
        </div>
      </div>
    </template>
  </UModal>

  <ChangePassword v-model:open="passwordOpen" />
  <HelpShortcutsModal v-model:open="helpOpen" />
</template>
