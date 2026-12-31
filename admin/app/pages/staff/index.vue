<script setup lang="ts">
import type { components } from '~/utils/api'
import type { MoreAction } from '~/components/MoreMenu.vue'

// 员工：一个月一页。上面是这个月要发多少工资、谁的考勤要核对；下面每人一行，班次、业绩、出勤、工资都在这一行里。
// 每一列只在有对应权限时出现。改档案、底薪、补卡都在点进去的员工详情。
definePageMeta({ permission: STAFF_PERMISSIONS, title: '员工' })

type Schema = components['schemas']
const api = useApi()
const { me, can, grant } = useMe()

// 只看得到自己业绩的人没有名册可看，直接去自己那一页。
if (!can(['staff.manage', 'attendance.manage', 'payroll.manage']) && grant('performance.view')?.scope === 'self' && me.value) {
  await navigateTo(`/staff/${me.value.staff.id}`, { replace: true })
}

const { businessDate: today, load: loadToday, error: todayError } = useStoreToday()
const { month, current: currentMonth } = useMonthQuery(today)
const isCurrent = computed(() => month.value === currentMonth.value)

const sources = shallowRef<StaffMonthSources>({})
const months = ref<Schema['PayrollMonth'][]>([])
const previous = shallowRef<Schema['Payroll']>()
const loading = ref(true)
const loadError = ref('')
const loadedMonth = ref('')
// 最近一次开始读的是哪个月：换月时和它比，切走又切回来也会重读，不会让迟到的旧月份占住页面。
const kept = useKept('staff-month', { sources, months, previous, loadedMonth }, () => [month.value])
let asked = loadedMonth.value
const editors = useTemplateRef('editors')
const lockBox = useTemplateRef('lockBox')
const guard = useRequestGuard()

async function load() {
  const current = guard.next()
  loading.value = true
  loadError.value = ''
  try {
    if (!(await loadToday())) {
      if (current()) onFailed(todayError.value)
      return
    }
    if (!current()) return
    const target = month.value
    asked = target
    const [staff, report, attendance, shifts, monthList, payroll] = await Promise.all([
      can('staff.manage') ? api.POST('/api/ops/list_staff', { body: {} }) : null,
      can('performance.view') ? api.POST('/api/ops/get_staff_report', { body: monthRange(target, today.value) }) : null,
      can('attendance.manage') ? api.POST('/api/ops/list_attendance_summary', { body: { month: target } }) : null,
      can('attendance.manage') && isCurrent.value ? api.POST('/api/ops/list_staff_shifts', { body: { date: today.value } }) : null,
      can('payroll.manage') ? api.POST('/api/ops/list_payroll_months', { body: {} }) : null,
      can('payroll.manage') ? api.POST('/api/ops/get_payroll', { body: { month: target } }) : null
    ])
    if (!current()) return
    // 任何一份读不到都不拿半张表充数：工资和考勤对不上会误导人。
    const failed = [staff, report, attendance, shifts, monthList, payroll].find(r => r?.error)
    if (failed) return onFailed(errorText(failed.error))
    sources.value = {
      staff: staff?.data?.staff,
      report: report?.data,
      attendance: attendance?.data?.entries,
      shifts: shifts?.data?.entries,
      payroll: payroll?.data
    }
    months.value = monthList?.data?.entries ?? []
    loadedMonth.value = target
    kept.save()
    void loadPrevious(target, current)
  } finally {
    if (current()) loading.value = false
  }
}

// 上个月的工资表，只为写一句「较 11 月」。
async function loadPrevious(target: string, current: () => boolean) {
  const before = addMonths(target, -1)
  if (previous.value?.month !== before) previous.value = undefined
  if (!months.value.some(m => m.month === before)) return
  const { data } = await api.POST('/api/ops/get_payroll', { body: { month: before } })
  if (!current()) return
  previous.value = data
  kept.save()
}

onMounted(load)
watch(month, (value) => {
  if (value && asked && value !== asked) void load()
})
onDataChanged(['staff', 'attendance', 'payroll', 'orders'], load)

const ready = computed(() => !!loadedMonth.value && loadedMonth.value === month.value)
const payroll = computed(() => sources.value.payroll)
const rows = computed(() => staffMonthRows(sources.value))
const idle = computed(() => (sources.value.staff ?? []).filter(s => !s.active && !rows.value.some(r => r.id === s.id)))
const showIdle = ref(false)
const phone = usePhone()
const unassigned = computed(() => sources.value.report?.rows.find(r => !r.staff && !zeroText(r.item_performance)))

// 有业绩而每个人的工资仍是零，就是底薪和提成都没设：不写成 ¥0.00，改看业绩，另说一句还没设。月初还没业绩时照常写工资。
const payUnset = computed(() => !!payroll.value && !zeroText(sources.value.report?.totals.item_performance ?? '0') && !payroll.value.locked && zeroText(payroll.value.totals.total) && payroll.value.lines.every(line => zeroText(line.total)))

const has = computed(() => ({
  // 全店都没排班、没打过卡时整列都是空的，不占地方。
  shift: rows.value.some(r => r.shift),
  performance: !!sources.value.report,
  attendance: rows.value.some(r => r.attendance?.attendance_days || attendanceOdds(r.attendance)),
  pay: !!payroll.value && !payUnset.value
}))
const top = computed(() => Math.max(0, ...rows.value.map(r => Number(r.performance ?? 0))))
const share = (r: StaffMonthRow) => top.value ? Math.max(0, Number(r.performance ?? 0)) / top.value * 100 : 0

const odd = computed(() => rows.value.filter(r => attendanceOdds(r.attendance)))
const allOdd = ref(false)
const missing = computed(() => rows.value.filter(r => r.attendance?.missing_count).map(r => `${r.name}缺卡 ${r.attendance!.missing_count} 次`))
const monthName = computed(() => `${Number(month.value.slice(5))}月`)
const warmRow = useWarm((id: string) => warmStaff(id, month.value))
const link = (id: string) => ({ path: `/staff/${id}`, query: isCurrent.value ? {} : { month: month.value } })

// 没设底薪的人工资里只有提成：写在合计下面，免得当成全部应发。
const noBase = computed(() => {
  if (!payroll.value || payUnset.value || payroll.value.locked) return ''
  const lines = payroll.value.lines
  const count = lines.filter(line => line.active && zeroText(line.applied_amount)).length
  return count ? count === lines.length ? '均未设底薪' : `${count} 人未设底薪` : ''
})

// 大数字：管工资的看工资合计，只看业绩的、或工资还没设的看业绩合计。
const headline = computed(() => {
  if (payroll.value && !payUnset.value) return { title: `${monthName.value}工资`, amount: payroll.value.totals.total }
  if (sources.value.report) return { title: `${monthName.value}项目业绩`, amount: sources.value.report.totals.item_performance }
  return null
})
// 右边几个数：没有考勤要核对时，说清这些业绩是怎么来的。
const facts = computed(() => {
  const t = sources.value.report?.totals
  // 两个人同做一单时各记各的业绩，人均按每人名下的数算，不能拿全店合计去除。
  const earned = rows.value.filter(r => Number(r.performance ?? 0) > 0)
  if (!t || !earned.length) return []
  const average = earned.reduce((sum, r) => sum + cents(r.performance ?? '0'), 0) / 100 / earned.length
  return [
    ...(headline.value?.amount === t.item_performance ? [] : [{ label: '项目业绩', value: yuanFixed(t.item_performance) }]),
    { label: earned.length === rows.value.length ? '人均业绩' : `人均业绩（${earned.length} 人有业绩）`, value: yuanFixed(average) },
    { label: '服务顾客', value: `${formatGuest(t.guest_total)} 位` },
    ...(zeroText(t.guest_designated) ? [] : [{ label: '指定', value: `${formatGuest(t.guest_designated)} 位` }])
  ]
})

// 当月才过一部分，和上个月整月比没有意义，所以只有过完的月份才写。
const against = computed(() => {
  const now = payroll.value
  const before = previous.value
  if (!now || !before?.lines.length || isCurrent.value) return ''
  const diff = (cents(now.totals.total) - cents(before.totals.total)) / 100
  const name = `${Number(before.month.slice(5))}月`
  return diff ? `较 ${name}${diff > 0 ? '增加' : '减少'} ${yuan(Math.abs(diff))}` : `与 ${name}持平`
})

const status = computed(() => months.value.find(m => m.month === month.value))
const lockText = computed(() => {
  const p = payroll.value
  if (!p) return ''
  if (p.locked) {
    const at = p.locked_at ? formatStamp(p.locked_at) : ''
    return p.auto_locked ? `${at} 自动锁定` : `${p.locked_by?.name ?? ''} ${at} 锁定`
  }
  if (status.value?.has_open_backfill) return '补录单未结账，结清后才能锁定工资'
  return p.auto_lock_date ? `${dayLabel(p.auto_lock_date)}自动锁定` : '未锁定'
})
const canLock = computed(() => ready.value && !loading.value && !!status.value?.lockable && !status.value.locked && !payroll.value?.locked)
const moreItems = computed<MoreAction[]>(() => canLock.value ? [{ label: '提前锁定工资', run: () => lockBox.value?.ask() }] : [])

// 读失败就撤下整页旧数，不能照着旧工资去锁月。
function onFailed(message: string) {
  kept.drop()
  loadError.value = message
  loadedMonth.value = ''
}

function onReread(fresh: Schema['Payroll']) {
  sources.value = { ...sources.value, payroll: fresh }
  if (fresh.locked) void load()
}
</script>

<template>
  <div>
    <PageActions>
      <MonthPicker v-if="month" v-model="month" label="月份" :min="months.at(-1)?.month" :max="currentMonth" />
      <MoreMenu v-if="moreItems.length" :items="moreItems" label="更多" />
      <PrimaryAction v-if="can('staff.manage')">
        <UButton @click="editors?.openProfile(null)">新建员工</UButton>
      </PrimaryAction>
    </PageActions>

    <LoadError v-if="loadError && !ready" title="员工加载失败" :hint="loadError" @retry="load()" />
    <StaffListSkeleton v-else-if="!ready" />
    <div v-else :aria-busy="loading">
      <div v-if="headline || odd.length" class="home-two items-start pt-2" data-testid="staff-overview">
        <section v-if="headline" class="ruled" :data-testid="payroll ? 'payroll-brief' : undefined">
          <h2 class="text-lead font-semibold">{{ headline.title }}</h2>
          <p class="mt-3 text-amount font-semibold tracking-tight tabular-nums"><MoneyText :value="headline.amount" /></p>
          <p class="text-sm text-dimmed tabular-nums">{{ [`${payroll?.lines.length || rows.length} 人`, noBase, against, payUnset ? '' : lockText].filter(Boolean).join('，') }}</p>
          <p v-if="payUnset" class="mt-3 flex items-center gap-3 text-base" data-testid="pay-unset">未设置底薪和提成，工资暂不计算<UButton v-if="can('settings.manage')" to="/settings/commission" size="sm" color="neutral" variant="ghost">设置提成</UButton></p>
        </section>
        <section v-if="odd.length" class="ruled" data-testid="attendance-odd">
          <h2 class="text-lead font-semibold">考勤待核对 {{ odd.length }} 人</h2>
          <ul class="mt-1">
            <li v-for="r in allOdd ? odd : odd.slice(0, 4)" :key="r.id" class="border-b border-line last:border-0">
              <NuxtLink :to="link(r.id)" class="-mx-3 flex min-h-11 items-center gap-3 rounded-md px-3 text-base hover:bg-row-hover">
                <StaffFace :name="r.name" class="size-7.5 rounded-full text-meta" />
                <span class="font-medium">{{ r.name }}</span>
                <span class="ms-auto text-muted tabular-nums">{{ attendanceOdds(r.attendance) }}</span>
              </NuxtLink>
            </li>
          </ul>
          <ShowAll v-model="allOdd" :total="odd.length" :short="4" unit="人" />
        </section>
        <dl v-else-if="facts.length" class="ruled pt-2! tabular-nums" data-testid="staff-facts">
          <div v-for="fact in facts" :key="fact.label" class="flex min-h-11 items-center justify-between border-b border-line text-base last:border-0"><dt class="text-muted">{{ fact.label }}</dt><dd class="font-medium">{{ fact.value }}</dd></div>
        </dl>
      </div>

      <EmptyState v-if="!rows.length" title="暂无员工" />
      <div v-else class="mt-12 tabular-nums" data-testid="staff-list">
        <table v-if="!phone" class="roster middle" :class="has.performance && !has.shift && !has.attendance && !has.pay && 'lean'">
          <thead>
            <tr>
              <th scope="col">员工</th>
              <th v-if="has.shift" scope="col">今日班次</th>
              <th v-if="has.attendance" scope="col">出勤</th>
              <th v-if="has.performance" scope="col" class="bar"><span class="sr-only">业绩占比</span></th>
              <th v-if="has.performance" scope="col" class="text-right">项目业绩</th>
              <th v-if="has.pay" scope="col" class="text-right">工资</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="r in rows" :key="r.id" class="person" data-testid="staff-row" v-bind="warmRow(r.id)" @click="navigateTo(link(r.id))">
              <td>
                <span class="flex min-w-0 items-center gap-3">
                  <StaffFace :name="r.name" class="size-13 rounded-photo text-figure" />
                  <span class="min-w-0">
                    <NuxtLink :to="link(r.id)" class="block truncate font-medium" data-staff-name @click.stop>{{ r.name }}</NuxtLink>
                    <span v-if="r.jobs.length || !r.active" class="block text-meta text-dimmed" data-testid="staff-jobs">{{ [...(r.active ? [] : ['已停用']), ...r.jobs].join('，') }}</span>
                  </span>
                </span>
              </td>
              <td v-if="has.shift" :class="!r.shift && 'text-dimmed'">{{ r.shift || (r.active ? '未排班' : '') }}</td>
              <td v-if="has.attendance" data-col="attendance">
                <span :class="!r.attendance?.attendance_days && 'text-dimmed'">{{ r.attendance?.attendance_days ? `${r.attendance.attendance_days} 天` : '—' }}</span>
              </td>
              <td v-if="has.performance" class="bar" aria-hidden="true"><i v-if="share(r) > 0" class="block h-2.5 min-w-1 rounded-tick bg-bar" :style="{ width: `${share(r)}%` }" /></td>
              <td v-if="has.performance" class="text-right whitespace-nowrap" :class="dimZero(r.performance)" data-testid="staff-performance">{{ yuanCell(r.performance ?? 0) }}</td>
              <td v-if="has.pay" class="text-right font-semibold whitespace-nowrap" :class="dimZero(r.pay)" data-col="total">{{ yuanCell(r.pay ?? 0) }}</td>
            </tr>
          </tbody>
          <tbody>
            <tr v-if="unassigned">
              <td class="text-muted">未分配到员工</td>
              <td v-if="has.shift" />
              <td v-if="has.attendance" />
              <td class="bar" />
              <td class="text-right">{{ yuanCell(unassigned.item_performance) }}</td>
              <td v-if="has.pay" />
            </tr>
            <tr v-if="has.performance || has.pay" class="font-semibold" data-testid="payroll-totals">
              <td>合计</td>
              <td v-if="has.shift" />
              <td v-if="has.attendance" />
              <td v-if="has.performance" class="bar" />
              <td v-if="has.performance" class="text-right whitespace-nowrap" data-col="performance">{{ yuanCell(sources.report?.totals.item_performance) }}</td>
              <td v-if="has.pay" class="text-right whitespace-nowrap" data-col="total">{{ yuanCell(payroll?.totals.total) }}</td>
            </tr>
          </tbody>
        </table>

        <!-- 手机：左边认人，右边看工资和业绩。 -->
        <div v-else>
          <NuxtLink v-for="r in rows" :key="r.id" :to="link(r.id)" class="flex items-center gap-3 border-b border-line last:border-0 py-3" data-testid="staff-row">
            <StaffFace :name="r.name" class="size-13 rounded-photo text-figure" />
            <span class="min-w-0 flex-1">
              <span class="block truncate text-base font-medium" data-staff-name>{{ r.name }}</span>
              <span class="block truncate text-meta text-dimmed">{{ [r.active ? '' : '已停用', ...r.jobs, attendanceOdds(r.attendance)].filter(Boolean).join('，') }}</span>
            </span>
            <span class="shrink-0 text-right">
              <span v-if="has.pay" class="block text-base font-semibold" :class="dimZero(r.pay)" data-col="total">{{ yuanCell(r.pay ?? 0) }}</span>
              <span v-if="has.performance" class="block text-meta text-dimmed" data-testid="staff-performance">业绩 {{ yuan(r.performance ?? 0) }}</span>
            </span>
          </NuxtLink>
        </div>

        <div v-if="idle.length" class="mt-6" data-testid="staff-idle">
          <button type="button" class="unfold" :aria-expanded="showIdle" @click="showIdle = !showIdle">{{ showIdle ? '收起已停用员工' : `已停用 ${idle.length} 人` }}</button>
          <FoldBox>
            <ul v-if="showIdle" class="row-list -mx-3 [--row-inset:12px]">
              <li v-for="s in idle" :key="s.id">
                <NuxtLink :to="link(s.id)" class="flex min-h-11 items-center gap-3 px-3 text-base hover:bg-row-hover" data-testid="staff-row"><span data-staff-name>{{ s.name }}</span><span class="text-meta text-dimmed">{{ staffJobs(s).join('，') }}</span></NuxtLink>
              </li>
            </ul>
          </FoldBox>
        </div>
      </div>
    </div>

    <StaffEditors v-if="can('staff.manage')" ref="editors" @changed="load" />
    <PayrollLock ref="lockBox" :payroll="payroll" :lockable="canLock" :missing="missing" @reread="onReread" @locked="load" @failed="onFailed" />
  </div>
</template>

<style scoped>
.bar { width: 32%; }
/* 只剩业绩一列时，姓名和金额定宽，条形占满中间：不定宽的话空着的条形列会被压窄。 */
.lean { table-layout: fixed; }
.lean th:first-child { width: 252px; }
.lean th:last-child { width: 160px; }
.lean .bar { width: auto; }
@media (width < 1000px) {
  .bar { display: none; }
}
</style>
