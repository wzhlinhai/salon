<script setup lang="ts">
import type { components } from '~/utils/api'
import type { MoreAction } from '~/components/MoreMenu.vue'
import type { StripItem } from '~/components/FigureStrip.vue'

// 员工详情：名字、岗位，选月份，一条这个月的关键数字；下面左边工资和业绩明细，右边考勤月历和资料；最后是做过的项目和常来找他的顾客，不分月份。
// 每块只在有对应权限时出现。发型师自己进来只看得到本人业绩。
definePageMeta({ permission: STAFF_PERMISSIONS, title: '员工', bare: true })

type Staff = components['schemas']['Staff']
const route = useRoute()
const api = useApi()
const toast = useToast()
const { me, can } = useMe()
const roster = useStaffRoster()
const crumbTitle = useState('page-crumb-title', () => '')
const id = computed(() => String(route.params.id))
const editors = useTemplateRef('editors')

// 有员工管理权限才读得到完整档案，其余的人只要一个名字。
const staff = ref<Staff | null>(null)
const name = ref('')
const active = ref(true)
const loadError = ref('')
const { businessDate: today, error: todayError, load: loadToday } = useStoreToday()
const { month, current: currentMonth } = useMonthQuery(today)
const guard = useRequestGuard()
const kept = useKept('staff', { staff, name, active }, () => [id.value])

function fail(message: string) {
  kept.drop()
  // 已经显示着这位员工时（保存后刷新）出错，页面不换成错误，弹一条提示，免得旧状态被当成新的。
  if (name.value) toast.add({ title: message, color: 'error' })
  else loadError.value = message
}

async function load() {
  const current = guard.next()
  const staffID = id.value
  loadError.value = ''
  if (name.value) crumbTitle.value = name.value
  if (!(await loadToday())) {
    if (current()) fail(todayError.value)
    return
  }
  if (!current()) return
  if (can('staff.manage')) {
    const res = await api.POST('/api/ops/list_staff', { body: {} })
    if (!current()) return
    const found = res.data?.staff.find(s => s.id === staffID)
    if (!found) return fail(res.data ? '员工不存在' : errorText(res.error))
    staff.value = found
    name.value = found.name
    active.value = found.active
  } else if (me.value?.staff.id === staffID) {
    name.value = me.value.staff.name
  } else {
    const res = await roster.load()
    if (!current()) return
    const found = roster.list.value.find(s => s.id === staffID)
    if (!found) return fail(res.error ? errorText(res.error) : '员工不存在')
    name.value = found.name
    active.value = found.active
  }
  crumbTitle.value = name.value
  kept.save()
}

onMounted(load)
// 换了一位员工：清掉上一位的东西再取。
watch(id, () => {
  staff.value = null
  name.value = ''
  active.value = true
  void load()
})
onDataChanged(['staff'], load)
onBeforeUnmount(() => {
  crumbTitle.value = ''
})

const fields = computed<{ label: string, value: string, edit?: () => void }[]>(() => {
  const s = staff.value
  if (!s) return []
  return [
    { label: '主要岗位', value: s.position?.name ?? '未设置' },
    { label: '编号', value: s.number || '未填写' },
    { label: '角色', value: s.roles.map(r => r.name).join('、') || '未设角色', edit: () => editors.value?.openRoles(s) },
    { label: '登录账号', value: s.login_account || '未开通账号', edit: () => editors.value?.openLogin(s) },
    { label: '小程序预约', value: s.self_bookable ? '开放' : '不开放' }
  ]
})

const moreItems = computed<MoreAction[]>(() => {
  const s = staff.value
  if (!s) return []
  return [
    s.active
      ? { label: '停用', danger: true, run: () => editors.value?.setActive(s, false) }
      : { label: '恢复', run: () => editors.value?.setActive(s, true) }
  ]
})
const right = computed(() => can('attendance.manage') || !!staff.value)

// 数字条上的数由下面各块读到后交上来，不另外读一遍；有一块还没读到就先画占位。
const payFigures = ref<StripItem[]>()
const workFigures = ref<StripItem[]>()
const dayFigures = ref<StripItem[]>()
const strip = computed(() => {
  const parts = [workFigures.value]
  if (can('payroll.manage')) parts.unshift(payFigures.value)
  if (can('attendance.manage')) parts.push(dayFigures.value)
  return parts.every(part => !!part) ? parts.flat() as StripItem[] : undefined
})
</script>

<template>
  <div>
    <div class="pb-10" data-testid="staff-profile">
      <template v-if="name && today">
        <header class="flex flex-wrap items-center gap-x-5 gap-y-4">
          <StaffFace :name="name" class="h-25 w-20 rounded-photo text-item" />
          <div class="min-w-0 flex-1 max-sm:basis-1/2">
            <h1 class="flex items-baseline gap-3 text-name font-semibold">
              <span class="truncate">{{ name }}</span>
              <span v-if="!active" class="text-sm font-normal text-dimmed">已停用</span>
            </h1>
            <p v-if="staff" class="mt-1 text-muted">{{ staffJobs(staff).join('，') || '未设岗位和角色' }}</p>
          </div>
          <div v-if="staff" class="flex items-center gap-2 self-start max-sm:w-full">
            <MoreMenu :items="moreItems" label="更多" :loading="!!editors?.activeSaving[staff.id]" />
            <UButton color="neutral" variant="ghost" @click="editors?.openProfile(staff)">修改档案</UButton>
          </div>
        </header>

        <MonthPicker v-model="month" label="月份" :max="currentMonth" class="-ms-2 mt-6" />
        <FigureStrip v-if="can('performance.view')" class="mt-3" :items="strip" data-testid="staff-summary" />

        <!-- 两列各排各的，框跟着内容高。 -->
        <div class="mt-6 grid items-start gap-6" :class="right && 'lg:grid-cols-[minmax(0,1.3fr)_minmax(0,1fr)]'">
          <div class="min-w-0 space-y-6 empty:hidden">
            <StaffPay v-if="can('payroll.manage')" v-model:figures="payFigures" :month="month" :staff-id="id" />
            <StaffPerformance v-if="can('performance.view')" v-model:figures="workFigures" :month="month" :today="today" :staff-id="id" :commission="!can('payroll.manage')" :lines="!can('attendance.manage')" :wide="!right" />
            <StaffHistory v-if="can('performance.view')" :staff-id="id" :today="today" :customers-to="right ? '#staff-customers' : undefined" />
          </div>
          <div v-if="right" class="min-w-0 space-y-6">
            <StaffAttendance v-if="can('attendance.manage')" v-model:figures="dayFigures" :month="month" :today="today" :staff-id="id" :active="active" />
            <BoxSection v-if="staff" title="资料">
              <dl class="-my-2" data-testid="staff-fields">
                <div v-for="field in fields" :key="field.label" class="flex min-h-11 items-center justify-between gap-6 border-b border-line last:border-0 text-base">
                  <dt class="shrink-0 text-muted">{{ field.label }}</dt>
                  <dd class="flex items-center gap-3 text-right"><span :data-field="field.label">{{ field.value }}</span><UButton v-if="field.edit" size="sm" color="neutral" variant="ghost" :aria-label="`修改${field.label}`" @click="field.edit">修改</UButton></dd>
                </div>
              </dl>
            </BoxSection>
            <div id="staff-customers" class="empty:hidden" />
          </div>
        </div>
      </template>
      <LoadError v-else-if="loadError" title="员工档案加载失败" :hint="loadError" @retry="load()" />
      <StaffSkeleton v-else />
    </div>

    <StaffEditors v-if="can('staff.manage')" ref="editors" @changed="load" />
  </div>
</template>
