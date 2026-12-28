<script setup lang="ts">
import type { components } from '~/utils/api'

type AttendanceDay = components['schemas']['AttendanceDay']

// docked：侧栏左下角的那一行，菜单从这一行原位往上展开；不带时是手机顶条右边的菜单图标。
// extra：底栏放不下的入口（员工、经营、设置），排在手机菜单最上面。
const { docked = false, extra = [] } = defineProps<{ docked?: boolean, extra?: NavItem[] }>()

const api = useApi()
const { me, can } = useMe()

const { punch, clockIn } = usePunch()
const attendance = useModalForm()
const { open: attendanceOpen, loading: attendanceLoading } = attendance
const attendanceMonth = ref('')
const attendanceDays = ref<AttendanceDay[]>([])
const passwordOpen = ref(false)
const helpOpen = useHelpOpen()
defineShortcuts({ '?': openHelp })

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

// 手机顶条只有一个菜单图标，姓名、岗位和门店写在菜单顶上，底栏放不下的入口跟在下面。
const menuOpen = ref(false)
const storeName = useState('store-name', () => '')

const menuItems = computed(() => {
  const main = []
  const who = [me.value?.staff.name, roleLine.value, storeName.value].filter(Boolean).join('，')
  const top = docked
    ? []
    : [[{ label: who, type: 'label' as const }], extra.map(item => ({ label: item.label, icon: item.icon, to: item.to }))]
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
  <!-- 侧栏里：菜单盖在这一行上，底下留着同一行，看着是这一行往上长开；再点一下收起。 -->
  <UDropdownMenu
    v-model:open="menuOpen"
    :items="menuItems"
    :content="docked ? { side: 'top', align: 'start', sideOffset: -44, collisionPadding: 0 } : { align: 'end' }"
    :ui="docked ? { content: 'min-w-46 w-(--reka-dropdown-menu-trigger-width) origin-bottom p-0', viewport: 'p-1' } : undefined"
  >
    <button
      v-if="docked"
      type="button"
      data-testid="personal-menu"
      class="group flex h-11 w-full shrink-0 items-center gap-2 rounded-md px-2 text-start text-sm hover:bg-fill-hover max-[1150px]:justify-center"
      :aria-label="`${me?.staff.name ?? ''}，个人菜单`"
    >
      <StaffFace :name="me?.staff.name ?? ''" data-personal-avatar class="size-7 rounded-full bg-fill-hover text-meta" />
      <span data-personal-name class="min-w-0 flex-1 truncate font-medium max-[1150px]:sr-only">{{ me?.staff.name }}<span class="ms-2 text-xs font-normal text-muted">{{ roleLine }}</span></span>
      <UIcon name="i-lucide-chevron-up" class="size-4 shrink-0 text-dimmed group-hover:text-default max-[1150px]:hidden" aria-hidden="true" />
    </button>
    <button
      v-else
      type="button"
      data-testid="personal-menu"
      class="grid size-11 shrink-0 place-items-center rounded-md hover:bg-hover"
      :aria-label="me?.staff.name || '个人菜单'"
    >
      <UIcon name="i-lucide-menu" class="size-5" aria-hidden="true" />
    </button>
    <template v-if="docked" #content-bottom>
      <div class="flex h-11 cursor-pointer items-center gap-2 px-2 text-sm" aria-hidden="true" @click="menuOpen = false">
        <StaffFace :name="me?.staff.name ?? ''" class="size-7 rounded-full bg-page text-meta" />
        <span class="min-w-0 flex-1 truncate font-medium">{{ me?.staff.name }}<span class="ms-2 text-xs font-normal text-muted">{{ roleLine }}</span></span>
        <UIcon name="i-lucide-chevron-down" class="size-4 shrink-0" />
      </div>
    </template>
  </UDropdownMenu>

  <UModal v-model:open="attendanceOpen" title="我的考勤">
    <template #body>
      <ListSkeleton v-if="attendanceLoading" :rows="3" />
      <EmptyState v-else-if="!attendanceDays.length" title="本月暂无考勤记录。" />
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
