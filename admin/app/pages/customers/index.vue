<script setup lang="ts">
import type { components, paths } from '~/utils/api'
import { isImeKey } from '~/utils/ime'

definePageMeta({ permission: 'customer.view', title: '顾客' })

type Overview = paths['/api/ops/list_customer_overview']['post']['responses']['200']['content']['application/json']['items'][number]
type Segments = paths['/api/ops/get_customer_segments']['post']['responses']['200']['content']['application/json']
type SegmentKey = 'all' | 'today' | 'due' | 'balance' | 'new' | 'sleeping'
type SortKey = 'last_visit' | 'overdue' | 'spend' | 'created'
const api = useApi()
const toast = useToast()
const { can } = useMe()
const route = useRoute()
const NONE = 'none'
const PAGE = 50

// 列表、分组、搜索和筛选
const items = ref<Overview[]>([])
const total = ref(0)
const segments = ref<Segments | null>(null)
const staff = ref<components['schemas']['StaffOption'][]>([])
const query = ref('')
const segment = useQueryChoice<SegmentKey>('segment', ['all', 'today', 'due', 'balance', 'new', 'sleeping'], 'all')
const sort = ref<SortKey>(segment.value === 'due' ? 'overdue' : 'last_visit')
const responsible = ref(NONE)
const offset = ref(0)
const selected = ref<string[]>([])
// 触屏从 ··· 进入批量选择后才显示勾选框；桌面端勾选框在左侧留白里，移到那一行才显示。
const selecting = ref(false)
const inSelectionMode = computed(() => selecting.value || selected.value.length > 0)
const listAction = useGuardedAction()
const { busy: loading } = listAction
const segmentAction = useGuardedAction()
const searchFocused = ref(false)
let timer: ReturnType<typeof setTimeout> | undefined

// 手机先查人，再切分组。让键盘和读屏走的顺序也和屏幕一致。
const staffRoster = useStaffRoster()
const compact = useMediaQuery('(width < 40rem)')

const staffItems = computed(() => staffSelectItems(staff.value))
const activeStaffItems = computed(() => staffSelectItems(staff.value, { includeInactive: false }))
const sortItems = [
  { label: '按上次结账', value: 'last_visit' },
  { label: '按逾期天数', value: 'overdue' },
  { label: '按累计消费', value: 'spend' },
  { label: '按建档时间', value: 'created' }
]
const labelNames: Record<string, string> = {
  allergy: '过敏',
  scalp_sensitive: '头皮敏感',
  recent_chemical: '近期烫染'
}
const responsibleID = computed(() => responsible.value === NONE ? undefined : responsible.value)

// 六个分组：数字和下面一句说明都来自 get_customer_segments，口径见 backend/README.md。
const tiles = computed(() => {
  const s = segments.value
  return [
    { key: 'all' as const, label: '全部', count: s?.all.count, hint: s ? `本月有结账记录 ${s.all.visited_this_month} 位` : '' },
    { key: 'today' as const, label: '今天要来', count: s?.today.count, hint: s?.today.count ? `${s.today.arrived} 位已开单` : '' },
    { key: 'due' as const, label: '待回访', count: s?.due.count, hint: s?.due.count ? `${s.due.with_balance} 位有储值余额` : '' },
    { key: 'balance' as const, label: '有储值余额', count: s?.balance.count, hint: s?.balance.count ? `合计 ${yuanFixed(s.balance.stored_total)}` : '' },
    { key: 'new' as const, label: '30 天新客', count: s?.new.count, hint: s?.new.count ? `${s.new.single_visit} 位仅结 1 单` : '' },
    { key: 'sleeping' as const, label: '沉睡', count: s?.sleeping.count, hint: '超过 90 天未结新单' }
  ]
})
// 补充数字是整组的，不是搜索命中的子集。
const activeHint = computed(() => query.value.trim() ? '' : tiles.value.find(t => t.key === segment.value)?.hint ?? '')
// 人数分组页签上已经有；搜索或筛了负责人，剩下的人数和页签不一样时才写。
const totalLine = computed(() => [query.value.trim() || responsible.value !== NONE ? `${total.value} 位` : '', activeHint.value].filter(Boolean).join(' · '))

const emptyTexts: Record<SegmentKey, { title: string, hint: string }> = {
  all: { title: '还没有顾客', hint: '顾客第一次到店开单时会自动建档，也可以点「新建顾客」' },
  today: { title: '今天没有预约的顾客', hint: '' },
  due: { title: '没有待回访的顾客', hint: '按每位顾客的平均消费间隔算，过了间隔还没约的会出现在这里' },
  balance: { title: '没有储值余额的顾客', hint: '' },
  new: { title: '最近 30 天没有新客', hint: '' },
  sleeping: { title: '没有沉睡顾客', hint: '上次结账超过 90 天的顾客会出现在这里' }
}

// 读失败原地给「重试」，别写成「还没有顾客」让人以为名册空了。
const loadError = ref('')

async function load() {
  await listAction.run(async (current) => {
    const res = await api.POST('/api/ops/list_customer_overview', {
      body: {
        query: query.value,
        segment: segment.value,
        sort: sort.value,
        responsible_staff_id: responsibleID.value,
        limit: PAGE,
        offset: offset.value
      }
    })
    if (!current()) return
    if (res.data) {
      // 合并、交接后人数变少，当前页可能已经超过最后一页：退回最后一页重新取
      const last = Math.floor(Math.max(res.data.total - 1, 0) / PAGE) * PAGE
      if (!res.data.items.length && offset.value > last) {
        offset.value = last
        void load()
        return
      }
      loadError.value = ''
      items.value = res.data.items
      total.value = res.data.total
      clearSelection()
    } else {
      items.value = []
      total.value = 0
      loadError.value = errorText(res.error)
    }
  })
}

async function loadSegments() {
  await segmentAction.post(
    () => api.POST('/api/ops/get_customer_segments', { body: { responsible_staff_id: responsibleID.value } }),
    (data) => {
      segments.value = data
    }
  )
}

async function loadOptions() {
  const s = await staffRoster.load({ force: true })
  if (s.data) {
    staff.value = s.data.staff
  } else {
    toast.add({ title: errorText(s.error), color: 'error' })
  }
}

function search() {
  clearTimeout(timer)
  offset.value = 0
  load()
}

function reload() {
  load()
  loadSegments()
}

function clearFilters() {
  query.value = ''
  responsible.value = NONE
}

// 排序跟着分组：该回来了默认按晚了几天，其余按上次结账；换分组就回到那个分组的默认。
const defaultSort = computed<SortKey>(() => segment.value === 'due' ? 'overdue' : 'last_visit')
const sortName = computed(() => sortItems.find(s => s.value === sort.value)?.label.replace(/^按/, '') ?? '')

function changePage(change: number) {
  offset.value += change * PAGE
  load()
}

function toggle(id: string, value: boolean | 'indeterminate') {
  selected.value = value === true ? [...selected.value, id] : selected.value.filter(v => v !== id)
}

function clearSelection() {
  selected.value = []
  selecting.value = false
}

function toggleSelecting() {
  if (inSelectionMode.value) clearSelection()
  else selecting.value = true
}

watch(query, () => {
  listAction.invalidate()
  clearTimeout(timer)
  timer = setTimeout(search, 300)
})

watch(segment, () => {
  if (sort.value === defaultSort.value) search()
  else sort.value = defaultSort.value
})
watch(sort, search)
watch(responsible, () => {
  search()
  loadSegments()
})

onBeforeUnmount(() => clearTimeout(timer))

onMounted(async () => {
  await Promise.all([load(), loadSegments(), loadOptions(), loadItemIds()])
})

// 行内显示：名字下面一句话写平时多久一次、上次做了什么、谁负责；右边大字写下次预约或已结订单数，小字写卡里还有什么，没有就不写。
function displayName(c: Overview['customer']) {
  return c.name || '未填写姓名'
}

function span(days: number, round = Math.floor) {
  return days >= 14 ? `${round(days / 7)} 周` : `${days} 天`
}

function rowSecondaryMeta(row: Overview) {
  return [
    row.next_appointment ? settledOrderCount(row) : '',
    row.cycle_days ? `平均间隔 ${span(row.cycle_days, Math.round)}` : '',
    row.customer.responsible ? `${row.customer.responsible.name}负责` : ''
  ].filter(Boolean).join(' · ')
}

function rowTitle(row: Overview) {
  return [lastOrderMeta(row), row.customer.phone, rowSecondaryMeta(row)].filter(Boolean).join(' · ')
}

function rowStatus(row: Overview) {
  if (row.next_appointment) return [`下次 ${nextText(row.next_appointment.starts_at)}`, row.next_appointment.staff.name].filter(Boolean).join(' ')
  return settledOrderCount(row)
}

function rowCards(row: Overview) {
  const parts = [
    sort.value === 'spend' ? `累计 ${yuan(row.total_spend)}` : '',
    Number(row.stored_balance) > 0 ? `卡余 ${yuan(row.stored_balance)}` : '',
    row.count_remaining ? `次卡剩 ${row.count_remaining} 次` : ''
  ]
  return parts.filter(Boolean).join(' · ')
}

// 行首的色块：上次做了什么。名册只给项目名，拿项目表按全名对出 id；对不上的（改过名）不画，这一页都没有就不留位置。
const itemIds = ref<Record<string, string>>({})
const marks = computed(() => Object.fromEntries(items.value.map(row => [
  row.customer.id,
  row.last_visit_items.map(name => itemIds.value[name]).filter(id => id !== undefined)
])))
const hasMarks = computed(() => Object.values(marks.value).some(ids => ids.length))

// 读不到就不画色块，项目名照样写在名字下面。
async function loadItemIds() {
  const { data } = await api.POST('/api/ops/list_items', { body: {} })
  if (data) itemIds.value = Object.fromEntries(data.items.map(item => [item.name, item.id]))
}

// 该回来了按晚了几天排时分两段：晚了一周以上的先打。其余情况不分段。
const groups = computed(() => segment.value === 'due' && sort.value === 'overdue'
  ? [
      { title: '逾期 1 周以上', rows: items.value.filter(r => (r.overdue_days ?? 0) >= 7) },
      { title: '逾期不足 1 周', rows: items.value.filter(r => (r.overdue_days ?? 0) < 7) }
    ].filter(g => g.rows.length)
  : [{ title: '', rows: items.value }])

// 右边三个字：搜索（平时收窄）、筛选（用了写成小签）、···（排序、负责人交接）。
const responsibleName = computed(() => staff.value.find(s => s.id === responsible.value)?.name ?? '')
const filterItems = computed(() => [[{
  label: '负责人',
  icon: 'i-lucide-user-round',
  // 停用的人收进末尾一个子菜单，不跟在职的排一长串。
  children: [
    staff.value.filter(s => s.active).map(responsibleOption),
    ...(stoppedStaff.value.length
      ? [[{ label: '已停用', icon: 'i-lucide-user-round-x', children: [stoppedStaff.value.map(responsibleOption)] }]]
      : [])
  ]
}]])
const stoppedStaff = computed(() => staff.value.filter(s => !s.active))

function responsibleOption(s: { id: string, name: string }) {
  return {
    label: s.name,
    type: 'checkbox' as const,
    checked: responsible.value === s.id,
    onUpdateChecked: (checked: boolean) => {
      responsible.value = checked ? s.id : NONE
    }
  }
}

const moreItems = computed(() => [
  [
    { type: 'label' as const, label: '排序' },
    ...sortItems.map(s => ({
      label: s.label,
      type: 'checkbox' as const,
      checked: sort.value === s.value,
      onUpdateChecked: () => {
        sort.value = s.value as SortKey
      }
    }))
  ],
  ...(can('customer.assign')
    ? [[
        { label: inSelectionMode.value ? '退出批量选择' : '批量选择', icon: 'i-lucide-list-checks', onSelect: toggleSelecting },
        { label: '负责人交接', icon: 'i-lucide-arrow-left-right', onSelect: () => {
          handoverOpen.value = true
        } }
      ]]
    : [])
])

// Esc 取消批量选择；弹窗开着时 Esc 只关弹窗。不用 defineShortcuts：它命中就 preventDefault，下拉菜单就收不起来了。
function clearSelectionOnEscape(event: KeyboardEvent) {
  if (event.key === 'Escape' && !event.defaultPrevented && inSelectionMode.value && !assignOpen.value && !handoverOpen.value) clearSelection()
}

onMounted(() => document.addEventListener('keydown', clearSelectionOnEscape))
onBeforeUnmount(() => document.removeEventListener('keydown', clearSelectionOnEscape))

// 新建顾客：只问手机号、怎么称呼、怎么来的，在 NewCustomerModal 里。
const createOpen = ref(false)

// 顾客档案是整页 /customers/<id>；旧网址 /customers?id=<id> 转过去，修改记录分页保留。
function openDetail(id: string) {
  navigateTo(`/customers/${id}`)
}

if (typeof route.query.id === 'string') {
  await navigateTo({ path: `/customers/${route.query.id}`, query: route.query.tab === 'logs' ? { tab: 'logs' } : {} }, { replace: true })
}

// 分配负责人
const assignForm = useModalForm()
const { open: assignOpen, saving: assigning } = assignForm
const assignStaff = ref(NONE)

function openAssign() {
  assignForm.begin(() => {
    assignStaff.value = NONE
  })
}

async function assign() {
  await assignForm.post(
    () => api.POST('/api/ops/assign_customer_responsible', {
      body: { customer_ids: selected.value, staff_id: assignStaff.value === NONE ? undefined : assignStaff.value }
    }),
    () => {
      assignOpen.value = false
      toast.add({ title: '负责人已分配', color: 'success' })
    },
    { onSaved: () => reload() }
  )
}

// 负责人交接
const handoverForm = useModalForm()
const { open: handoverOpen, saving: handingOver } = handoverForm
const fromStaff = ref('')
const toStaff = ref('')

async function handover() {
  await handoverForm.post(
    () => api.POST('/api/ops/hand_over_customers', { body: { from_staff_id: fromStaff.value, to_staff_id: toStaff.value } }),
    (data) => {
      handoverOpen.value = false
      toast.add({ title: `已移交 ${data.count} 位顾客`, color: 'success' })
    },
    { onSaved: () => reload() }
  )
}
</script>

<template>
  <div class="space-y-4">
    <PageActions>
      <PrimaryAction>
        <UButton v-if="can('customer.edit')" @click="createOpen = true">新建顾客</UButton>
      </PrimaryAction>
    </PageActions>

    <!-- 桌面两行（上行分组页签，下行左人数+筛选小签、右搜索/筛选/更多）；手机先搜人再切分组。 -->
    <div class="space-y-2">
      <ViewTabs v-if="!compact" v-model="segment" :items="tiles" label="顾客分组" testid="segment" />
      <div class="flex flex-wrap items-center gap-x-3 gap-y-2">
        <div v-if="!compact" class="flex min-h-7 flex-wrap items-center gap-2">
          <span class="text-meta text-muted tabular-nums" data-testid="customer-total">{{ totalLine }}</span>
          <FilterChip v-if="responsibleName" label="负责人 是" :value="responsibleName" clear-label="清除负责人筛选" data-testid="filter-chip" @clear="responsible = NONE" />
          <FilterChip v-if="sort !== defaultSort" label="排序" :value="sortName" clear-label="恢复默认排序" data-testid="sort-chip" @clear="sort = defaultSort" />
        </div>
        <div class="ms-auto flex items-center gap-1 max-sm:w-full max-sm:gap-0.5">
          <UInput
            v-model="query"
            variant="ghost"
            :size="compact ? undefined : 'sm'"
            icon="i-lucide-search"
            aria-label="搜索顾客"
            aria-description="可输入姓名、手机号或后四位"
            :placeholder="compact ? '姓名或手机尾号' : query || searchFocused ? '手机号、后四位或姓名' : '搜索顾客'"
            :class="compact ? 'min-w-0 flex-1' : 'w-56'"
            @focus="searchFocused = true"
            @blur="searchFocused = false"
            @keydown.enter="!isImeKey($event) && search()"
          />
          <UDropdownMenu :items="filterItems" :content="{ align: 'end' }">
            <UButton :size="compact ? undefined : 'sm'" color="neutral" variant="ghost" class="text-muted max-sm:px-2" icon="i-lucide-list-filter">筛选</UButton>
          </UDropdownMenu>
          <UDropdownMenu :items="moreItems" :content="{ align: 'end' }">
            <UButton :size="compact ? undefined : 'sm'" color="neutral" variant="ghost" icon="i-lucide-ellipsis" class="text-muted" aria-label="更多操作" />
          </UDropdownMenu>
        </div>
        <ViewTabs v-if="compact" v-model="segment" :items="tiles" label="顾客分组" testid="segment" />
      </div>
      <div v-if="compact" class="flex min-h-7 flex-wrap items-center gap-2">
        <FilterChip v-if="responsibleName" label="负责人 是" :value="responsibleName" clear-label="清除负责人筛选" data-testid="filter-chip" @clear="responsible = NONE" />
        <FilterChip v-if="sort !== defaultSort" label="排序" :value="sortName" clear-label="恢复默认排序" data-testid="sort-chip" @clear="sort = defaultSort" />
        <span class="text-meta text-muted tabular-nums" :class="(responsibleName || sort !== defaultSort) && 'ms-auto'" data-testid="customer-total">{{ totalLine }}</span>
      </div>
    </div>

    <div data-testid="customer-list" :aria-busy="loading" :class="{ 'pb-20': inSelectionMode }">
      <section v-for="group in groups" :key="group.title" class="mb-4">
        <h2 v-if="group.title" class="mb-1 text-meta text-muted">{{ group.title }}</h2>
        <div class="row-list">
          <div
            v-for="row in group.rows"
            :key="row.customer.id"
            data-testid="customer-row"
            class="group/row -mx-3 flex cursor-pointer items-center gap-3 rounded-card px-3 py-3 hover:bg-hover sm:pointer-fine:-ms-7 sm:pointer-fine:ps-7 sm:pointer-fine:[--row-inset:28px]"
            :class="selected.includes(row.customer.id) && 'bg-hover'"
            @click="openDetail(row.customer.id)"
          >
            <!-- 桌面端放在名字左边的留白里，不挤名字；触屏和窄窗口进了多选才占位置。 -->
            <span
              v-if="can('customer.assign')"
              class="grid min-h-8 shrink-0 place-items-center transition-opacity sm:pointer-fine:absolute sm:pointer-fine:inset-y-0 sm:pointer-fine:start-0 sm:pointer-fine:w-7"
              :class="!inSelectionMode && 'opacity-0 group-hover/row:opacity-100 focus-within:opacity-100 max-sm:hidden pointer-coarse:hidden'"
              @click.stop
            >
              <UCheckbox
                :aria-label="`选择顾客 ${displayName(row.customer)}`"
                :model-value="selected.includes(row.customer.id)"
                @update:model-value="v => toggle(row.customer.id, v)"
              />
            </span>
            <span v-if="hasMarks" class="flex w-7 shrink-0 justify-center">
              <ItemMark v-if="marks[row.customer.id]?.length" :ids="marks[row.customer.id]!" :scale="1.5" data-testid="customer-mark" />
            </span>
            <div class="min-w-0 flex-1">
              <p class="flex flex-wrap items-center gap-2">
                <button type="button" class="tap-area min-w-0 text-start font-medium break-all hover:underline" @click.stop="openDetail(row.customer.id)">{{ displayName(row.customer) }}</button>
                <span v-for="label in row.customer.active_safety_labels" :key="label.id" class="tag bg-tag-red">{{ labelNames[label.kind] || '安全标签' }}</span>
              </p>
              <div class="mt-0.5 flex flex-col gap-0.5 text-meta text-muted sm:block sm:truncate" :title="rowTitle(row)">
                <span v-if="lastOrderMeta(row)" class="truncate sm:inline">{{ lastOrderMeta(row) }}</span>
                <span class="truncate sm:inline">
                  <span v-if="lastOrderMeta(row)" class="hidden sm:inline" aria-hidden="true"> · </span>
                  <span class="tabular-nums" data-testid="customer-phone">{{ row.customer.phone }}</span><template v-if="rowSecondaryMeta(row)"><template v-if="row.customer.phone"> · </template>{{ rowSecondaryMeta(row) }}</template>
                </span>
              </div>
            </div>
            <!-- 长预约在右边换行，不能挤掉左侧用来认人的姓名和手机号。 -->
            <div class="max-w-1/2 min-w-0 shrink-0 text-right">
              <p class="flex flex-wrap items-center justify-end gap-2 tabular-nums">
                <span v-if="row.overdue_days" class="tag bg-tag-yellow">逾期 {{ span(row.overdue_days) }}</span>
                <span class="min-w-0 wrap-anywhere">{{ rowStatus(row) }}</span>
              </p>
              <p v-if="rowCards(row)" class="text-meta text-muted tabular-nums wrap-anywhere">{{ rowCards(row) }}</p>
            </div>
          </div>
        </div>
      </section>
      <LoadError v-if="loadError && !loading" title="顾客名册加载失败" :hint="loadError" @retry="load()" />
      <template v-else-if="!items.length && !loading">
        <EmptyState v-if="query || responsible !== NONE" title="没有找到顾客">
          <UButton color="neutral" variant="ghost" icon="i-lucide-filter-x" class="-ms-3" @click="clearFilters">清除筛选</UButton>
        </EmptyState>
        <EmptyState v-else v-bind="emptyTexts[segment]" />
      </template>
      <ListSkeleton v-if="!items.length && loading" />
    </div>
    <div v-if="total > PAGE" class="flex items-center justify-end gap-2 text-meta text-muted">
      <UButton color="neutral" variant="ghost" icon="i-lucide-chevron-left" :disabled="offset === 0 || loading" @click="changePage(-1)">上一页</UButton>
      <span class="tabular-nums">第 {{ offset / PAGE + 1 }} 页，共 {{ Math.ceil(total / PAGE) }} 页</span>
      <UButton color="neutral" variant="ghost" trailing-icon="i-lucide-chevron-right" :disabled="offset + PAGE >= total || loading" @click="changePage(1)">下一页</UButton>
    </div>

    <!-- 批量：勾了或从 ··· 进入批量选择后从底下浮出一条深色操作栏，平时不放「批量」按钮。 -->
    <span class="sr-only" aria-live="polite" aria-atomic="true">{{ selected.length ? `已选 ${selected.length} 位顾客` : '' }}</span>
    <div v-if="can('customer.assign') && inSelectionMode" class="pointer-events-none fixed inset-x-0 bottom-20 sm:bottom-24 z-40 flex justify-center">
      <div class="pointer-events-auto flex items-center gap-1 rounded-card bg-inverted p-2 ps-4 text-sm text-white shadow-lift" role="toolbar" aria-label="批量操作" data-testid="bulk-bar">
        <span class="me-2 tabular-nums">选了 {{ selected.length }} 位</span>
        <button type="button" class="min-h-8 rounded-md bg-white/10 px-3 hover:bg-white/20 disabled:cursor-not-allowed disabled:opacity-50" :disabled="!selected.length" @click="openAssign">更换负责人</button>
        <button type="button" class="grid min-h-8 min-w-8 place-items-center rounded-md text-white/70 hover:bg-white/10 hover:text-white" aria-label="取消选择" @click="clearSelection">
          <UIcon name="i-lucide-x" class="size-4" aria-hidden="true" />
        </button>
      </div>
    </div>
    <NewCustomerModal v-model:open="createOpen" />
    <FormModal v-if="can('customer.assign')" v-model:open="assignOpen" title="更换负责人" :description="`为选中的 ${selected.length} 位顾客指定新负责人。`" body-class="" submit-label="确认" :loading="assigning" @submit="assign">
      <UFormField label="负责人">
        <USelect v-model="assignStaff" :items="[{ label: '不设负责人', value: NONE }, ...activeStaffItems]" class="w-full" />
      </UFormField>
    </FormModal>
    <FormModal
      v-if="can('customer.assign')"
      v-model:open="handoverOpen"
      title="负责人交接"
      description="确认后，将交出员工负责的全部顾客移交给接手员工。"
      submit-label="交接"
      :loading="handingOver"
      :blocked="!fromStaff || !toStaff ? '请选择原负责人和新负责人' : fromStaff === toStaff ? '原负责人和新负责人不能相同' : ''"
      @submit="handover"
    >
      <div class="grid grid-cols-2 gap-4">
        <UFormField label="原负责人">
          <USelect v-model="fromStaff" :items="staffItems" class="w-full" />
        </UFormField>
        <UFormField label="新负责人">
          <USelect v-model="toStaff" :items="activeStaffItems" class="w-full" />
        </UFormField>
      </div>
    </FormModal>
  </div>
</template>
