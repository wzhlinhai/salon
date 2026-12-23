<script setup lang="ts">
import type { components } from '~/utils/api'

type AttendanceDay = components['schemas']['AttendanceDay']

const api = useApi()
const { me, can } = useMe()

const { punch, clockIn } = usePunch()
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
  void attendance.loadPost(
    () => api.POST('/api/ops/list_my_attendance', { body: { month: attendanceMonth.value } }),
    (data) => {
      attendanceDays.value = data.days
    }
  )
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

// 名字后面跟一截小字：岗位，没有岗位就用角色名，老板显示"老板"。
const roleLine = computed(() => {
  const staff = me.value?.staff
  if (!staff) return ''
  return staff.position?.name || staff.roles.map(role => role.name).join('、') || (me.value?.is_owner ? '老板' : '')
})

// 顶条只写名字，岗位和门店写在菜单顶上。手机底栏放不下「规则」，它又偶尔才用，也收在这里，按钮换成菜单图标。
const phone = usePhone()
const storeName = useState('store-name', () => '')

const menuItems = computed(() => {
  const main = []
  const who = [me.value?.staff.name, roleLine.value, storeName.value].filter(Boolean).join(' · ')
  const top = [
    [{ label: who, type: 'label' as const }],
    ...(phone.value ? [[{ label: '规则', icon: AREA_ICONS['规则'], to: RULES_PATH }]] : [])
  ]
  if (can('attendance.clock')) {
    main.push({ label: clockIn.value ? `打卡（${clockTime(clockIn.value)} 已打）` : '打卡', icon: 'i-lucide-clock-3', onSelect: punch })
    main.push({ label: '我的考勤', icon: 'i-lucide-calendar-check', onSelect: openAttendance })
  }
  main.push({ label: '修改密码', icon: 'i-lucide-key-round', onSelect: openPassword })
  main.push({ label: '使用说明与快捷键', icon: 'i-lucide-help-circle', onSelect: openHelp })
  return [...top, main, [{ label: '退出登录', icon: 'i-lucide-log-out', onSelect: logout }]]
})
</script>

<template>
  <UDropdownMenu :items="menuItems" :content="{ align: 'end' }">
    <button
      type="button"
      data-testid="personal-menu"
      class="flex min-h-9 shrink-0 items-center gap-1 rounded-md px-2 text-sm hover:bg-hover max-sm:size-11 max-sm:justify-center"
      :aria-label="me?.staff.name || '个人菜单'"
    >
      <UIcon name="i-lucide-menu" class="size-5 sm:hidden" aria-hidden="true" />
      <span class="max-w-24 truncate font-medium max-sm:hidden">{{ me?.staff.name }}</span>
      <UIcon name="i-lucide-chevron-down" class="size-4 shrink-0 text-muted max-sm:hidden" aria-hidden="true" />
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
