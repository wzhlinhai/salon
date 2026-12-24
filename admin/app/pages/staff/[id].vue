<script setup lang="ts">
import type { components } from '~/utils/api'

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
  const message = res.data ? '没有这位员工' : errorText(res.error)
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
    { label: '岗位', value: [s.position?.name ?? '未设岗位', s.level ? `级别 ${s.level.name}` : ''].filter(Boolean).join(' · ') },
    { label: '编号', value: s.number || '未填写' },
    { label: '角色', value: s.roles.map(r => r.name).join('、') || '未设角色' },
    { label: '登录', value: s.login_account || '未开通账号' },
    { label: '预约', value: s.self_bookable ? '开放小程序预约' : '不开放小程序预约' },
    ...(shift.value !== undefined && s.active ? [{ label: '班次', value: shift.value ? `${shift.value.name} ${shift.value.start_time.slice(0, 5)}–${shift.value.end_time.slice(0, 5)}` : '未排班' }] : [])
  ]
})

const monthSentence = computed(() => {
  const r = report.value
  if (!r) return ''
  const guests = Number(r.guest_total)
  const designated = Number(r.guest_designated)
  return [
    `项目业绩 ${yuan(r.item_performance)}`,
    guests ? `，服务 ${guests} 位` : '，本月还没有服务',
    designated ? `，其中指定 ${designated} 位` : '',
    '。',
    Number(r.commission_total) ? `提成预计 ${yuan(r.commission_total)}。` : ''
  ].join('')
})

const attendanceSentence = computed(() => {
  const a = attendance.value
  if (!a) return ''
  const parts = [`本月出勤 ${a.attendance_days} 天`]
  if (a.late_count) parts.push(`迟到 ${a.late_count} 次`)
  if (a.early_count) parts.push(`早退 ${a.early_count} 次`)
  if (a.missing_count) parts.push(`缺卡 ${a.missing_count} 次`)
  return parts.join('，')
})

function dayText(date: string) {
  return date === today.value ? '今天' : monthDay(date)
}

const moreItems = computed(() => {
  const s = staff.value
  if (!s) return []
  return [
    [
      { label: '设置角色', icon: 'i-lucide-shield', onSelect: () => editors.value?.openRoles(s) },
      { label: '登录账号', icon: 'i-lucide-key-round', onSelect: () => editors.value?.openLogin(s) }
    ],
    [s.active
      ? { label: '停用', icon: 'i-lucide-user-x', color: 'error' as const, onSelect: () => editors.value?.setActive(s, false) }
      : { label: '恢复', icon: 'i-lucide-user-check', onSelect: () => editors.value?.setActive(s, true) }]
  ]
})
</script>

<template>
  <div>
    <div class="pb-10" data-testid="staff-profile">
      <template v-if="staff">
        <header class="flex flex-wrap items-center gap-4">
          <div class="min-w-0 flex-1">
            <h1 class="flex items-center gap-2 truncate text-title">
              {{ staff.name }}
              <span v-if="!staff.active" class="tag bg-tag-gray text-sm font-normal">已停用</span>
            </h1>
          </div>
          <div class="flex items-center gap-2">
            <UButton color="neutral" variant="ghost" icon="i-lucide-pencil" @click="editors?.openProfile(staff)">修改档案</UButton>
            <UDropdownMenu :items="moreItems" :content="{ align: 'end' }">
              <UButton color="neutral" variant="ghost" icon="i-lucide-ellipsis" aria-label="员工操作" :loading="editors?.activeSaving[staff.id]" />
            </UDropdownMenu>
          </div>
        </header>

        <div class="mt-8 grid gap-10" :class="hasFacts && 'lg:grid-cols-[minmax(0,1fr)_20rem]'">
          <!-- 折成一列时资料在上面，宽屏挪到右边。 -->
          <aside :class="hasFacts && 'lg:order-last'">
            <h2 class="sec mt-0!">资料</h2>
            <dl class="grid grid-cols-[4rem_minmax(0,1fr)] gap-y-3 text-sm" data-testid="staff-fields">
              <template v-for="field in fields" :key="field.label">
                <dt class="text-muted">{{ field.label }}</dt>
                <dd :data-field="field.label">{{ field.value }}</dd>
              </template>
            </dl>
          </aside>

          <div v-if="hasFacts" class="min-w-0 space-y-8">
            <section v-if="report" data-testid="staff-month">
              <div class="flex items-center">
                <h2 class="sec mt-0!">本月</h2>
                <NuxtLink :to="`/reports/staff?from=${monthFrom}&to=${today}`" class="tap-area ms-auto inline-flex items-center text-meta text-muted hover:underline">业绩明细<UIcon name="i-lucide-chevron-right" class="size-4" aria-hidden="true" /></NuxtLink>
              </div>
              <p class="text-base tabular-nums">{{ monthSentence }}</p>
            </section>

            <section v-if="attendance" data-testid="staff-attendance">
              <div class="flex items-center">
                <h2 class="sec mt-0!">考勤</h2>
                <NuxtLink to="/attendance" class="tap-area ms-auto inline-flex items-center text-meta text-muted hover:underline">考勤明细<UIcon name="i-lucide-chevron-right" class="size-4" aria-hidden="true" /></NuxtLink>
              </div>
              <p class="text-base tabular-nums">{{ attendanceSentence }}</p>
            </section>

            <section v-if="can('performance.view')" data-testid="staff-recent">
              <h2 class="sec mt-0!">最近服务</h2>
              <EmptyState v-if="!recent.length" title="本月还没有服务记录" />
              <div v-else class="divide-y divide-default text-sm">
                <div v-for="entry in recent" :key="entry.id" class="grid grid-cols-[4rem_minmax(0,1fr)_auto] gap-3 py-2">
                  <span class="text-meta text-muted tabular-nums">{{ dayText(entry.business_date) }}</span>
                  <span class="truncate">{{ entry.item_name || '项目' }}</span>
                  <span class="tabular-nums">{{ yuan(entry.amount) }}</span>
                </div>
              </div>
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
