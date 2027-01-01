<script setup lang="ts">
import type { components, paths } from '~/utils/api'
import type { MoreAction } from '~/components/MoreMenu.vue'
import { isImeKey } from '~/utils/ime'

definePageMeta({ permission: 'customer.view', title: '顾客', canvas: true })

type Overview = paths['/api/ops/list_customer_overview']['post']['responses']['200']['content']['application/json']['items'][number]
type Segments = paths['/api/ops/get_customer_segments']['post']['responses']['200']['content']['application/json']
type SegmentKey = 'all' | 'today' | 'due' | 'balance' | 'new' | 'sleeping'
// 散客单不是顾客分组：按单列，在 UnidentifiedOrders 里自己取数。
type TabKey = SegmentKey | 'unidentified'
type SortKey = 'last_visit' | 'overdue' | 'spend' | 'created'
const api = useApi()
const toast = useToast()
const { can, me } = useMe()
const route = useRoute()
const NONE = 'none'
const PAGE = 50

// 看完一位的档案回来：搜索、筛选、第几页、滚到哪都照离开时的，先摆出那时的名单再重读一遍。
// 从别处进来的（没有接着的名字）照常从头开始；换了人登录也不用。
const memo = useRosterMemo()
const returning = takeName()
const kept = returning && memo.value?.path === route.fullPath && memo.value.viewer === me.value?.staff.id ? memo.value : null

// 列表、分组、搜索和筛选
const items = ref<Overview[]>(kept?.items ?? [])
const total = ref(kept?.total ?? 0)
const segments = ref<Segments | null>(kept?.segments ?? null)
const staff = ref<components['schemas']['StaffOption'][]>(kept?.staff ?? [])
const query = ref(kept?.query ?? '')
const segment = useQueryChoice<TabKey>('segment', ['all', 'today', 'due', 'balance', 'new', 'sleeping', 'unidentified'], 'all')
const byOrder = computed(() => segment.value === 'unidentified')
const sort = ref<SortKey>(kept ? kept.sort as SortKey : segment.value === 'due' ? 'overdue' : 'last_visit')
const responsible = ref(kept?.responsible ?? NONE)
const offset = ref(kept?.offset ?? 0)
const list = useTemplateRef<HTMLElement>('list')
const selected = ref<string[]>([])
// 从「更多」点「批量更换负责人」后才显示勾选框，换完或取消就收起。
const selecting = ref(false)
const inSelectionMode = computed(() => selecting.value || selected.value.length > 0)
const listAction = useGuardedAction()
const { busy: loading } = listAction
const segmentAction = useGuardedAction()
let timer: ReturnType<typeof setTimeout> | undefined

const staffRoster = useStaffRoster()
const keptList = useKept('customers', { items, total, staff }, () => [segment.value, sort.value, query.value, responsible.value, offset.value])
const keptSegments = useKept('customer-segments', { segments }, () => [responsible.value])
const compact = useMediaQuery('(width < 40rem)')

const staffItems = computed(() => staffSelectItems(staff.value))
const activeStaffItems = computed(() => staffSelectItems(staff.value, { includeInactive: false }))
const sortItems = [
  { label: '按上次到店', value: 'last_visit' },
  { label: '按逾期天数', value: 'overdue' },
  { label: '按累计消费', value: 'spend' },
  { label: '按建档时间', value: 'created' }
]
const responsibleID = computed(() => responsible.value === NONE ? undefined : responsible.value)

// 六个分组：数字和下面一句说明都来自 get_customer_segments，口径见 backend/README.md。
const tiles = computed(() => {
  const s = segments.value
  return [
    { key: 'all' as const, label: '全部', count: s?.all.count, hint: s ? `本月到店 ${s.all.visited_this_month} 位` : '' },
    { key: 'today' as const, label: '今日预约', count: s?.today.count, hint: s?.today.count ? `${s.today.arrived} 位已开单` : '' },
    { key: 'due' as const, label: '待回访', count: s?.due.count, hint: s?.due.count ? `${s.due.with_balance} 位有储值余额` : '' },
    { key: 'balance' as const, label: '有储值余额', count: s?.balance.count, hint: s?.balance.count ? `合计 ${yuanFixed(s.balance.stored_total)}` : '' },
    { key: 'new' as const, label: '30 天新客', count: s?.new.count, hint: s?.new.count ? `${s.new.single_visit} 位仅结 1 单` : '' },
    { key: 'sleeping' as const, label: '沉睡', count: s?.sleeping.count, hint: '超过 90 天未结新单' },
    { key: 'unidentified' as const, label: '散客单', count: s?.unidentified.orders, hint: '未留手机号的已结单' }
  ]
})
// 补充数字是整组的，不是搜索命中的子集。
const activeHint = computed(() => !byOrder.value && query.value.trim() ? '' : tiles.value.find(t => t.key === segment.value)?.hint ?? '')
// 总数写在页签上；搜索或筛了负责人，命中的人数和页签不一样，才写在标题旁边。
const totalLine = computed(() => byOrder.value || loadError.value || (!query.value.trim() && responsible.value === NONE) ? '' : segments.value || !loading.value ? `${total.value.toLocaleString()} 位` : '')

const emptyTexts: Record<TabKey, { title: string, hint: string }> = {
  all: { title: '暂无顾客', hint: '首次到店开单时自动建档' },
  today: { title: '今日无预约顾客', hint: '' },
  due: { title: '暂无待回访顾客', hint: '按顾客平均消费间隔计算，超期且无预约的列入' },
  balance: { title: '暂无储值余额的顾客', hint: '' },
  new: { title: '近 30 天无新客', hint: '' },
  sleeping: { title: '暂无沉睡顾客', hint: '上次结账超过 90 天的顾客' },
  unidentified: { title: '暂无散客单', hint: '' }
}

// 读失败原地给「重试」，别写成「还没有顾客」让人以为名册空了。
const loadError = ref('')

async function load() {
  const group = segment.value
  if (group === 'unidentified') return
  await listAction.run(async (current) => {
    const res = await api.POST('/api/ops/list_customer_overview', {
      body: {
        query: query.value,
        segment: group,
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
      keptList.save()
    } else {
      keptList.drop()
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
      keptSegments.save()
    },
    { onError: keptSegments.drop }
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
  // 去看散客单：还没回来的名单作废，勾选收起。
  if (byOrder.value) {
    clearTimeout(timer)
    listAction.invalidate()
    clearSelection()
    return
  }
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
  await Promise.all([load(), loadSegments(), loadOptions()])
})

const warmRow = useWarm(warmCustomer)
const displayName = (c: Overview['customer']) => c.name || UNNAMED_CUSTOMER

function lastVisitText(row: Overview) {
  const days = row.days_since_last_visit
  if (days === null) return ''
  return days === 0 ? '今天' : days === 1 ? '昨天' : `${days} 天前`
}

const nextStaff = (row: Overview) => row.next_appointment?.staff.name ?? ''
const countsText = (row: Overview) => row.count_remaining ? `次卡剩 ${row.count_remaining} 次` : ''

// 该回来了按晚了几天排时分两段：晚了一周以上的先打。其余情况不分段。
const groups = computed(() => segment.value === 'due' && sort.value === 'overdue'
  ? [
      { title: '逾期 1 周以上', rows: items.value.filter(r => (r.overdue_days ?? 0) >= 7) },
      { title: '逾期不足 1 周', rows: items.value.filter(r => (r.overdue_days ?? 0) < 7) }
    ].filter(g => g.rows.length)
  : [{ title: '', rows: items.value }])

// 这一批里一位都没有的列收起来，不排一整列横线。
const has = computed(() => ({
  next: items.value.some(row => row.next_appointment),
  responsible: items.value.some(row => row.customer.responsible)
}))
// 收掉两列后按比例分宽，不让「上次项目」独占空出来的地方。
const sparse = computed(() => !has.value.next && !has.value.responsible)
const columns = computed(() => 5 + Number(inSelectionMode.value) + Number(has.value.next) + Number(has.value.responsible))

// 只按负责人筛、一位都没有时写明是谁名下没有。
const nobody = computed(() => responsible.value === NONE || query.value.trim() || segment.value !== 'all' ? '未找到顾客' : `${responsibleItems.value.find(item => item.value === responsible.value)?.label ?? '该员工'}名下暂无顾客`)
const responsibleItems = computed(() => [{ label: '全部负责人', value: NONE }, ...staffItems.value])

const moreItems = computed<MoreAction[]>(() => [
  ...byOrder.value ? [] : [{ label: inSelectionMode.value ? '退出批量选择' : '批量更换负责人', run: toggleSelecting }],
  { label: '负责人交接', run: () => {
    handoverOpen.value = true
  } }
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
const nameOf = (id: string) => list.value?.querySelector<HTMLElement>(`[data-name="${id}"]`)

function openDetail(id: string) {
  const row = items.value.find(row => row.customer.id === id)
  const el = nameOf(id)
  if (row && el) handOffName(id, displayName(row.customer), row.customer.phone ?? '', el)
  navigateTo(`/customers/${id}`)
}

onBeforeRouteLeave((to) => {
  if (!to.path.startsWith('/customers/') || !me.value) return
  memo.value = {
    path: route.fullPath, viewer: me.value.staff.id, items: items.value, total: total.value, segments: segments.value, staff: staff.value,
    query: query.value, sort: sort.value, responsible: responsible.value, offset: offset.value, scroll: pageScroller()?.scrollTop ?? 0
  }
})

onMounted(() => {
  if (!kept || !returning) return
  pageScroller()?.scrollTo({ top: kept.scroll })
  flyName(nameOf(returning.id), returning)
})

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
      clearSelection()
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
  <div class="w-full">
    <div class="px-(--gutter) pt-4 pb-16 sm:pt-6">
      <header class="flex min-h-8 flex-wrap items-center gap-2">
        <div class="me-auto flex items-baseline gap-2.5"><h1 class="text-title font-semibold">顾客</h1><span class="text-sm text-dimmed tabular-nums" data-testid="customer-total">{{ totalLine }}</span></div>
        <MoreMenu v-if="can('customer.assign')" label="更多" :items="moreItems" />
        <PrimaryAction>
          <UButton v-if="can('customer.edit')" @click="createOpen = true">新建顾客</UButton>
        </PrimaryAction>
      </header>

      <ViewTabs v-model="segment" track :items="tiles" label="顾客分组" testid="segment" class="mt-4" />

      <!-- 搜索、筛选、名单和翻页在同一个框里。 -->
      <div class="table-box mt-4">
        <div class="flex min-h-14 flex-wrap items-center gap-2 border-b border-line px-5 py-3 max-sm:px-4" :data-testid="inSelectionMode ? 'bulk-bar' : undefined" :role="inSelectionMode ? 'toolbar' : undefined" :aria-label="inSelectionMode ? '批量操作' : undefined">
          <template v-if="inSelectionMode">
            <p class="me-2 text-sm tabular-nums">已选 {{ selected.length }} 位</p>
            <UButton color="neutral" variant="ghost" :disabled="!selected.length" @click="openAssign">更换负责人</UButton>
            <UButton color="neutral" variant="ghost" @click="clearSelection">取消</UButton>
          </template>
          <template v-else>
            <UInput
              v-if="!byOrder"
              v-model="query"
              icon="i-lucide-search"
              aria-label="搜索顾客"
              placeholder="姓名、手机号或后四位"
              class="w-full sm:w-62"
              :ui="{ base: 'rounded-full' }"
              @keydown.enter="!isImeKey($event) && search()"
            />
            <USelect v-model="responsible" :items="responsibleItems" aria-label="负责人" class="w-40 rounded-full max-sm:flex-1" />
            <USelect v-if="!byOrder" v-model="sort" :items="sortItems" aria-label="排序" class="w-40 rounded-full max-sm:flex-1" />
            <p v-if="activeHint" class="ms-auto text-sm text-dimmed tabular-nums max-sm:hidden">{{ activeHint }}</p>
          </template>
        </div>
        <span class="sr-only" aria-live="polite" aria-atomic="true">{{ selected.length ? `已选 ${selected.length} 位顾客` : '' }}</span>

        <UnidentifiedOrders v-if="byOrder" :responsible-id="responsibleID" @identified="loadSegments" />
        <LoadError v-else-if="loadError && !loading" class="p-5" title="顾客名册加载失败" :hint="loadError" @retry="load()" />
        <template v-else-if="!items.length && !loading">
          <EmptyState v-if="query || responsible !== NONE" :title="nobody" class="px-5 py-4">
            <UButton color="neutral" variant="ghost" @click="clearFilters">清除筛选</UButton>
          </EmptyState>
          <EmptyState v-else v-bind="emptyTexts[segment]" class="px-5 py-4" />
        </template>
        <ListSkeleton v-else-if="!items.length" class="px-2" />

        <div v-else ref="list" data-testid="customer-list" :aria-busy="loading" class="tabular-nums max-sm:px-4">
          <table v-if="!compact" class="roster">
            <thead>
              <tr>
                <th v-if="inSelectionMode"><span class="sr-only">选择</span></th>
                <th :class="sparse && 'w-1/4'">顾客</th><th :class="sparse && 'w-3/10'">上次项目</th><th :class="sparse && 'w-3/20'">平均间隔</th><th v-if="has.next">下次预约</th><th v-if="has.responsible">负责人</th><th class="text-right">累计消费</th><th class="text-right">卡余额</th>
              </tr>
            </thead>
            <tbody v-for="group in groups" :key="group.title">
              <tr v-if="group.title" class="group-title"><th :colspan="columns" scope="rowgroup">{{ group.title }}</th></tr>
              <tr v-for="row in group.rows" :key="row.customer.id" class="person" :class="selected.includes(row.customer.id) && 'picked'" data-testid="customer-row" v-bind="warmRow(row.customer.id)" @click="inSelectionMode ? toggle(row.customer.id, !selected.includes(row.customer.id)) : openDetail(row.customer.id)">
                <td v-if="inSelectionMode" @click.stop>
                  <UCheckbox :aria-label="`选择顾客 ${displayName(row.customer)}`" :model-value="selected.includes(row.customer.id)" @update:model-value="v => toggle(row.customer.id, v)" />
                </td>
                <td>
                  <button type="button" :data-name="row.customer.id" class="block text-start font-medium wrap-anywhere" @click.stop="openDetail(row.customer.id)">{{ displayName(row.customer) }}</button>
                  <p><span data-testid="customer-phone">{{ row.customer.phone || '未留手机号' }}</span><span v-for="label in row.customer.active_safety_labels" :key="label.id" class="ms-2" :class="label.kind === 'allergy' && 'text-error'">{{ safetyLabelNames[label.kind] }}</span></p>
                </td>
                <!-- empty-state-exempt: 表格里的一格，不是列表空了 -->
                <td>{{ row.last_visit_items.join('、') }}<span v-if="!row.last_visit_date" class="text-dimmed">暂无已结订单</span><p v-if="row.last_visit_date" :title="row.last_visit_date">{{ lastVisitText(row) }}</p></td>
                <td><template v-if="row.cycle_days">{{ row.cycle_days }} 天</template><span v-else-if="!row.overdue_days" class="text-dimmed">—</span><p v-if="row.overdue_days" :class="!row.next_appointment && 'text-default!'">逾期 {{ row.overdue_days }} 天</p></td>
                <td v-if="has.next"><template v-if="row.next_appointment">{{ nextText(row.next_appointment.starts_at) }}<p>{{ nextStaff(row) }}</p></template><span v-else class="text-dimmed">—</span></td>
                <td v-if="has.responsible">
                  <span v-if="row.customer.responsible" class="flex items-center gap-2.5"><StaffFace :name="row.customer.responsible.name" class="face -my-1 size-7.5 rounded-full text-meta" />{{ row.customer.responsible.name }}</span>
                  <span v-else class="text-dimmed">—</span>
                </td>
                <td class="text-right whitespace-nowrap">{{ yuanFixed(row.total_spend) }}<p>已结 {{ row.visit_count }} 单</p></td>
                <td class="text-right whitespace-nowrap"><span :class="dimZero(row.stored_balance)">{{ yuanCell(row.stored_balance) }}</span><p v-if="countsText(row)">{{ countsText(row) }}</p></td>
              </tr>
            </tbody>
          </table>

          <!-- 手机：一人三行，左边认人，右边看钱和下次。 -->
          <section v-for="group in groups" v-else :key="group.title">
            <h2 v-if="group.title" class="mt-4 mb-1 text-meta text-dimmed">{{ group.title }}</h2>
            <div v-for="row in group.rows" :key="row.customer.id" class="flex items-start gap-3 border-b border-line last:border-0 py-3" data-testid="customer-row" @click="openDetail(row.customer.id)">
              <span v-if="selecting" class="grid min-h-6 place-items-center" @click.stop>
                <UCheckbox :aria-label="`选择顾客 ${displayName(row.customer)}`" :model-value="selected.includes(row.customer.id)" @update:model-value="v => toggle(row.customer.id, v)" />
              </span>
              <div class="min-w-0 flex-1 text-meta text-dimmed">
                <button type="button" :data-name="row.customer.id" class="tap-area block min-h-0! text-start text-base font-medium break-all text-default" @click.stop="openDetail(row.customer.id)">{{ displayName(row.customer) }}</button>
                <p><span data-testid="customer-phone">{{ row.customer.phone || '未留手机号' }}</span><span v-for="label in row.customer.active_safety_labels" :key="label.id" class="ms-2" :class="label.kind === 'allergy' && 'text-error'">{{ safetyLabelNames[label.kind] }}</span></p>
                <p class="truncate">{{ [lastVisitText(row), row.last_visit_items.join('、')].filter(Boolean).join('，') || '暂无已结订单' }}</p>
              </div>
              <div class="max-w-1/2 min-w-0 shrink-0 text-right text-meta text-dimmed">
                <p v-if="row.next_appointment" class="text-sm text-default wrap-anywhere">{{ nextText(row.next_appointment.starts_at) }} {{ nextStaff(row) }}</p>
                <p v-if="row.overdue_days" :class="!row.next_appointment && 'text-default'">逾期 {{ row.overdue_days }} 天</p>
                <p v-if="sort === 'spend'">累计 {{ yuan(row.total_spend) }}</p>
                <p v-if="Number(row.stored_balance) > 0">卡余额 {{ yuan(row.stored_balance) }}</p>
                <p v-if="countsText(row)">{{ countsText(row) }}</p>
              </div>
            </div>
          </section>
        </div>

        <div v-if="!byOrder && total > PAGE" class="pager flex items-center justify-end gap-2 text-meta text-dimmed">
          <UButton size="sm" color="neutral" variant="ghost" :disabled="offset === 0 || loading" @click="changePage(-1)">上一页</UButton>
          <span class="tabular-nums">第 {{ offset / PAGE + 1 }} 页，共 {{ Math.ceil(total / PAGE) }} 页</span>
          <UButton size="sm" color="neutral" variant="ghost" :disabled="offset + PAGE >= total || loading" @click="changePage(1)">下一页</UButton>
        </div>
      </div>
    </div>

    <NewCustomerModal v-model:open="createOpen" />
    <FormModal v-if="can('customer.assign')" v-model:open="assignOpen" title="更换负责人" :description="`为选中的 ${selected.length} 位顾客指定新负责人。`" body-class="" submit-label="更换负责人" :loading="assigning" @submit="assign">
      <UFormField label="负责人">
        <USelect v-model="assignStaff" :items="[{ label: '不设负责人', value: NONE }, ...activeStaffItems]" class="w-full" />
      </UFormField>
    </FormModal>
    <FormModal
      v-if="can('customer.assign')"
      v-model:open="handoverOpen"
      title="负责人交接"
      description="原负责人名下全部顾客移交给新负责人。"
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

<style scoped>
.roster td:first-child:has(button[role="checkbox"]) { width: 40px; padding-top: 15px; }
.roster td p .text-error { color: var(--ui-error); }
.picked td { background: var(--color-row-hover); }
@media (width < 1150px) { .face { display: none; } }
</style>
