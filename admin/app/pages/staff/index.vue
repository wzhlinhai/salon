<script setup lang="ts">
import type { components } from '~/utils/api'

// 员工名册：和首页「员工业绩」同一种排法，头像、姓名、长条、金额，按岗位分组。
// 点一行进员工详情 /staff/<id>，改档案、角色、登录账号、停用都在详情页。
definePageMeta({ permission: 'staff.manage', title: '员工' })

type Staff = components['schemas']['Staff']
const api = useApi()
const { can } = useMe()

const staff = ref<Staff[]>([])
const positions = ref<components['schemas']['Position'][]>([])
const performance = ref<Map<string, string> | null>(null)
const shifts = ref(new Map<string, components['schemas']['Shift'] | null>())
const editors = useTemplateRef('editors')

// 名册还没读到过时原地给一块「重试」，别只弹提示留一片空白；已经有名册时（刷新失败）弹提示就够（usePageLoad）。
const { loading, error: loadError, load } = usePageLoad({
  refreshOn: ['staff'],
  fetch: () => [
    api.POST('/api/ops/list_staff', { body: {} }),
    api.POST('/api/ops/list_positions', { body: {} })
  ],
  apply: ([s, p]) => {
    staff.value = s.data!.staff
    positions.value = p.data!.items
  },
  hasData: () => staff.value.length > 0
})

// 本月业绩和今天的班次是补充信息：没权限或取不到就不写，不挡名册。
const storeToday = useStoreToday()

async function loadFacts() {
  const today = (await storeToday.load())?.business_date
  if (!today) return
  await Promise.all([
    can('performance.view') && api.POST('/api/ops/get_staff_report', { body: { from: monthStart(today), to: today } }).then((r) => {
      if (r.data) performance.value = new Map(r.data.rows.filter(row => row.staff).map(row => [row.staff!.id, row.item_performance]))
    }),
    can('attendance.manage') && api.POST('/api/ops/list_staff_shifts', { body: { date: today } }).then((r) => {
      if (r.data) shifts.value = new Map(r.data.entries.map(e => [e.staff.id, e.current?.shift ?? null]))
    })
  ])
}

onMounted(() => {
  load()
  loadFacts()
})

// 视图页签：在职（默认）、已停用。
const filterKey = useQueryChoice('status', ['active', 'inactive'], 'active')
const search = ref('')
const filterTabs = computed(() => [
  { key: 'active' as const, label: '在职', count: loading.value && !staff.value.length ? undefined : staff.value.filter(s => s.active).length },
  { key: 'inactive' as const, label: '已停用', count: loading.value && !staff.value.length ? undefined : staff.value.filter(s => !s.active).length }
])

const shown = computed(() => {
  const term = search.value.trim()
  return staff.value.filter(s => s.active === (filterKey.value === 'active') && (!term || s.name.includes(term) || s.number.includes(term) || s.aliases.some(a => a.includes(term))))
})

// 按岗位分组，岗位按设置里的顺序，没设岗位的放最后。
const groups = computed(() => {
  const order = new Map(positions.value.map((p, index) => [p.id, index]))
  const map = new Map<string, { key: string, title: string, rank: number, rows: Staff[] }>()
  for (const s of shown.value) {
    const key = s.position?.id ?? 'none'
    if (!map.has(key)) map.set(key, { key, title: s.position?.name ?? '未设岗位', rank: order.get(key) ?? Number.MAX_SAFE_INTEGER, rows: [] })
    map.get(key)!.rows.push(s)
  }
  return [...map.values()].sort((a, b) => a.rank - b.rank)
})

function rowMeta(s: Staff) {
  return [
    s.level?.name,
    s.roles.map(r => r.name).join('、'),
    s.number ? `编号 ${s.number}` : '',
    s.login_account ? '' : '未开通账号',
    s.self_bookable ? '小程序可约' : ''
  ].filter(Boolean).join('，')
}

// 长条按本月业绩最高的那位算比例。
const top = computed(() => Math.max(0, ...shown.value.map(s => Number(performance.value?.get(s.id) ?? 0))))
const share = (s: Staff) => top.value ? Math.max(0, Number(performance.value?.get(s.id) ?? 0)) / top.value * 100 : 0

function shiftText(s: Staff) {
  if (!s.active || !shifts.value.has(s.id)) return ''
  const shift = shifts.value.get(s.id)
  return shift ? shift.name : '未排班'
}
</script>

<template>
  <div class="space-y-6">
    <PageActions>
      <PrimaryAction>
        <UButton @click="editors?.openProfile(null)">新建员工</UButton>
      </PrimaryAction>
    </PageActions>

    <div class="flex flex-wrap items-center gap-x-3 gap-y-3">
      <ViewTabs v-model="filterKey" :items="filterTabs" label="筛选员工" />
      <UInput v-model="search" icon="i-lucide-search" placeholder="姓名或编号" aria-label="搜索姓名或编号" class="ms-auto w-56 max-sm:ms-0 max-sm:w-full" :ui="{ base: 'rounded-full' }" />
    </div>

    <div data-testid="staff-list" :aria-busy="loading">
      <ListView :loading="loading" :error="loadError" :empty="!staff.length" error-title="员工名册加载失败" empty-title="暂无员工" @retry="load()">
        <EmptyState v-if="!shown.length" :title="search.trim() ? '未找到员工' : filterKey === 'active' ? '暂无在职员工' : '暂无停用的员工'" />
        <div v-else class="staff">
          <div class="line head" aria-hidden="true">
            <span>员工</span><span>今日班次</span><span class="bar" /><span class="text-right">{{ performance && filterKey === 'active' ? '本月业绩' : '' }}</span>
          </div>
          <section v-for="group in groups" :key="group.key" :data-position="group.title">
            <h2 class="pt-5 pb-1 text-meta text-dimmed">{{ group.title }} {{ group.rows.length }} 人</h2>
            <NuxtLink v-for="s in group.rows" :key="s.id" :to="`/staff/${s.id}`" data-testid="staff-row" class="line person">
              <span class="flex min-w-0 items-center gap-3.5">
                <StaffFace :name="s.name" class="size-13 rounded-photo text-lead" />
                <span class="min-w-0">
                  <span class="block truncate font-medium" data-staff-name>{{ s.name }}</span>
                  <span class="block truncate text-meta text-dimmed">{{ rowMeta(s) || '未设级别和角色' }}</span>
                </span>
              </span>
              <span :class="shiftText(s) === '未排班' && 'text-dimmed'">{{ s.active ? shiftText(s) : '已停用' }}</span>
              <span class="bar" aria-hidden="true"><i v-if="share(s) > 0" class="block h-2.5 min-w-1 rounded-tick bg-bar" :style="{ width: `${share(s)}%` }" /></span>
              <span class="text-right font-semibold tabular-nums" :class="zeroText(performance?.get(s.id) ?? 0) && 'text-dimmed'" data-testid="staff-performance">{{ performance && s.active ? yuan(performance.get(s.id) ?? 0) : '' }}</span>
            </NuxtLink>
          </section>
        </div>
      </ListView>
    </div>

    <StaffEditors ref="editors" @changed="load" />
  </div>
</template>

<style scoped>
.staff { margin: 0 -12px; }
.staff h2 { padding-inline: 12px; }
.line { display: grid; grid-template-columns: minmax(0, 1.2fr) 110px minmax(0, 1fr) 110px; align-items: center; gap: 20px; padding: 10px 12px; font-size: 15px; }
.head { padding-block: 0; font-size: 13px; color: var(--ui-text-dimmed); }
.person { border-bottom: 1px solid var(--color-line); }
.person:hover { background: var(--color-row-hover); }
@media (width < 1000px) {
  .line { grid-template-columns: minmax(0, 1fr) auto 84px; gap: 12px; }
  .bar { display: none; }
}
</style>
