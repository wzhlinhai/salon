<script setup lang="ts">
import type { components } from '~/utils/api'
import type { MoreAction } from '~/components/MoreMenu.vue'

// 员工详情：和顾客档案同一副骨架。页头名字，左边写「本月」「考勤」「最近服务」，右边是资料表。
// 外壳只在顶栏写「员工 / 名字」。业绩要 performance.view，班次和考勤要 attendance.manage，没权限的那块不出现。
definePageMeta({ permission: 'staff.manage', title: '员工', bare: true })

type Staff = components['schemas']['Staff']
type Entry = components['schemas']['PerformanceEntry']
const route = useRoute()
const api = useApi()
const toast = useToast()
const { can } = useMe()
const crumbTitle = useState('page-crumb-title', () => '')
const id = computed(() => String(route.params.id))
const editors = useTemplateRef('editors')

const staff = ref<Staff | null>(null)
const loadError = ref('')
const { businessDate: today, load: loadToday } = useStoreToday()
const shift = ref<components['schemas']['Shift'] | null | undefined>(undefined)
const report = ref<components['schemas']['StaffReportRow'] | null>(null)
const recent = ref<Entry[]>([])
const attendance = ref<components['schemas']['AttendanceSummary'] | null>(null)
const guard = useRequestGuard()
const factsGuard = useRequestGuard()

// 业绩和考勤都没权限看时只剩资料，不分两栏。
const hasFacts = computed(() => can('performance.view') || can('attendance.manage'))
const monthFrom = computed(() => today.value ? monthStart(today.value) : '')

async function load() {
  const current = guard.next()
  const staffID = id.value
  loadError.value = ''
  const res = await api.POST('/api/ops/list_staff', { body: {} })
  if (!current()) return
  const found = res.data?.staff.find(s => s.id === staffID)
  if (found) {
    staff.value = found
    crumbTitle.value = found.name
    return
  }
  const message = res.data ? '员工不存在' : errorText(res.error)
  // 已经显示着这位员工时（保存后刷新）出错，页面不换成错误，弹一条提示，免得旧状态被当成新的。
  if (staff.value) toast.add({ title: message, color: 'error' })
  else loadError.value = message
}

// 这个月的业绩、最近做的、班次和考勤：各取各的，取不到的那块不写，不挡整页。
async function loadFacts() {
  const current = factsGuard.next()
  const loaded = await loadToday()
  if (!current() || !loaded) return
  const staffID = id.value
  const from = monthFrom.value
  const jobs: Promise<unknown>[] = []
  if (can('performance.view')) {
    jobs.push(api.POST('/api/ops/get_staff_report', { body: { from, to: today.value, staff_id: staffID } }).then((r) => {
      if (current() && r.data) report.value = r.data.rows.find(row => row.staff?.id === staffID) ?? r.data.totals
    }))
    jobs.push(api.POST('/api/ops/list_performance', { body: { date_from: from, date_to: today.value, staff_id: staffID, kind: 'item', limit: 50 } }).then((r) => {
      if (!current() || !r.data) return
      // 冲回的那一笔和被冲回的原记录都不算「做的」。
      const reversed = new Set(r.data.entries.filter(e => e.reversal).map(e => e.reverses_id))
      recent.value = r.data.entries.filter(e => !e.reversal && !reversed.has(e.id)).slice(0, 8)
    }))
  }
  if (can('attendance.manage')) {
    jobs.push(api.POST('/api/ops/list_staff_shifts', { body: { date: today.value } }).then((r) => {
      if (current() && r.data) shift.value = r.data.entries.find(e => e.staff.id === staffID)?.current?.shift ?? null
    }))
    jobs.push(api.POST('/api/ops/get_staff_attendance', { body: { month: today.value.slice(0, 7), staff_id: staffID } }).then((r) => {
      if (current() && r.data) attendance.value = r.data.summary
    }))
  }
  await Promise.all(jobs)
}

function reload() {
  load()
  loadFacts()
}

onMounted(reload)
// 换了一位员工：清掉上一位的东西再取。
watch(id, () => {
  staff.value = null
  report.value = null
  recent.value = []
  attendance.value = null
  shift.value = undefined
  reload()
})
onBeforeUnmount(() => {
  crumbTitle.value = ''
})

const fields = computed(() => {
  const s = staff.value
  if (!s) return []
  return [
    { label: '岗位', value: [s.position?.name ?? '未设岗位', s.level ? `级别 ${s.level.name}` : ''].filter(Boolean).join('，') },
    { label: '编号', value: s.number || '未填写' },
    { label: '角色', value: s.roles.map(r => r.name).join('、') || '未设角色' },
    { label: '登录', value: s.login_account || '未开通账号' },
    { label: '预约', value: s.self_bookable ? '开放小程序预约' : '不开放小程序预约' },
    ...(shift.value !== undefined && s.active ? [{ label: '班次', value: shift.value ? `${shift.value.name} ${shift.value.start_time.slice(0, 5)}–${shift.value.end_time.slice(0, 5)}` : '未排班' }] : [])
  ]
})

const month = computed(() => {
  const r = report.value
  if (!r) return []
  return [
    { label: '服务顾客', value: `${Number(r.guest_total)} 位` },
    { label: '指定', value: `${Number(r.guest_designated)} 位` },
    { label: '预计提成', value: yuan(r.commission_total) }
  ]
})

const attendanceRows = computed(() => {
  const a = attendance.value
  if (!a) return []
  return [
    { label: '出勤', value: `${a.attendance_days} 天` },
    ...(a.late_count ? [{ label: '迟到', value: `${a.late_count} 次` }] : []),
    ...(a.early_count ? [{ label: '早退', value: `${a.early_count} 次` }] : []),
    ...(a.missing_count ? [{ label: '缺卡', value: `${a.missing_count} 次` }] : [])
  ]
})

function dayText(date: string) {
  return date === today.value ? '今天' : monthDay(date)
}

const moreItems = computed<MoreAction[]>(() => {
  const s = staff.value
  if (!s) return []
  return [
    { label: '设置角色', run: () => editors.value?.openRoles(s) },
    { label: '登录账号', run: () => editors.value?.openLogin(s) },
    s.active
      ? { label: '停用', danger: true, run: () => editors.value?.setActive(s, false) }
      : { label: '恢复', run: () => editors.value?.setActive(s, true) }
  ]
})
</script>

<template>
  <div>
    <div class="pb-10" data-testid="staff-profile">
      <template v-if="staff">
        <header class="flex flex-wrap items-center gap-x-5 gap-y-4">
          <StaffFace :name="staff.name" class="h-25 w-20 rounded-photo text-item" />
          <div class="min-w-0 flex-1 max-sm:basis-1/2">
            <h1 class="flex items-baseline gap-3 text-name font-semibold">
              <span class="truncate">{{ staff.name }}</span>
              <span v-if="!staff.active" class="text-sm font-normal text-dimmed">已停用</span>
            </h1>
            <p class="mt-1 text-muted">{{ [staff.position?.name ?? '未设岗位', staff.level?.name, shift?.name && `今日${shift.name}`].filter(Boolean).join('，') }}</p>
          </div>
          <div class="flex items-center gap-2 self-start max-sm:w-full">
            <MoreMenu :items="moreItems" label="更多" aria-label="员工操作" :loading="!!editors?.activeSaving[staff.id]" />
            <UButton color="neutral" variant="ghost" @click="editors?.openProfile(staff)">修改档案</UButton>
          </div>
        </header>

        <div class="mt-11" :class="hasFacts ? 'home-two items-start' : 'max-w-150'">
          <div v-if="hasFacts" class="min-w-0 space-y-11">
            <section v-if="report" data-testid="staff-month">
              <header class="flex items-baseline justify-between">
                <h2 class="text-lead font-semibold">本月项目业绩</h2>
                <NuxtLink :to="`/reports/staff?from=${monthFrom}&to=${today}`" class="tap-area text-meta text-dimmed hover:text-default">业绩明细</NuxtLink>
              </header>
              <p class="text-amount font-semibold tracking-tight tabular-nums">{{ yuan(report.item_performance) }}</p>
              <dl class="mt-3 grid grid-cols-3 gap-4 tabular-nums">
                <div v-for="fact in month" :key="fact.label"><dt class="text-meta text-dimmed">{{ fact.label }}</dt><dd class="text-lead font-medium">{{ fact.value }}</dd></div>
              </dl>
            </section>

            <section v-if="can('performance.view')" data-testid="staff-recent">
              <h2 class="text-lead font-semibold">最近服务</h2>
              <EmptyState v-if="!recent.length" title="本月暂无服务记录" />
              <ul v-else class="mt-1 text-base">
                <li v-for="entry in recent" :key="entry.id" class="grid min-h-12 grid-cols-[4.5rem_minmax(0,1fr)_auto] items-center gap-3 border-b border-line">
                  <span class="text-meta text-dimmed tabular-nums">{{ dayText(entry.business_date) }}</span>
                  <span class="truncate font-medium">{{ entry.item_name || '项目' }}</span>
                  <span class="tabular-nums">{{ yuan(entry.amount) }}</span>
                </li>
              </ul>
            </section>
          </div>

          <div class="min-w-0 space-y-11">
            <section>
              <h2 class="text-lead font-semibold">资料</h2>
              <dl class="mt-1" data-testid="staff-fields">
                <div v-for="field in fields" :key="field.label" class="flex min-h-12 items-center justify-between gap-6 border-b border-line text-base">
                  <dt class="shrink-0 text-muted">{{ field.label }}</dt>
                  <dd class="text-right" :data-field="field.label">{{ field.value }}</dd>
                </div>
              </dl>
            </section>

            <section v-if="attendance" data-testid="staff-attendance">
              <header class="flex items-baseline justify-between">
                <h2 class="text-lead font-semibold">本月考勤</h2>
                <NuxtLink to="/attendance" class="tap-area text-meta text-dimmed hover:text-default">考勤明细</NuxtLink>
              </header>
              <dl class="mt-3 flex flex-wrap gap-x-10 gap-y-3 tabular-nums">
                <div v-for="fact in attendanceRows" :key="fact.label"><dt class="text-meta text-dimmed">{{ fact.label }}</dt><dd class="text-lead font-medium">{{ fact.value }}</dd></div>
              </dl>
            </section>
          </div>
        </div>
      </template>
      <LoadError v-else-if="loadError" title="员工档案加载失败" :hint="loadError" @retry="load()" />
      <ListSkeleton v-else :rows="6" />
    </div>

    <StaffEditors ref="editors" @changed="reload" />
  </div>
</template>
