<script setup lang="ts">
import type { components } from '~/utils/api'

// 单据（设计审查 P1-12）：按营业日查已结和已撤的单。能不能换人、撤单按角色的时间窗口（角色页可改，不写死），
// 和后端 checkEdit 同一条规则（utils/orderGrant.ts）。封了账的营业日不能撤单；换服务人员后端照样允许，
// 冲回和改记都落在今天、不动封了账的那天（set_paid_item_staff），所以这里也不拦。改项目、改价后端还不支持，不出现。
definePageMeta({ permission: 'order.create', title: '单据', art: 'spike' })

type Order = components['schemas']['Order']
type Status = 'all' | 'paid' | 'voided'
const PAGE = 50
const DATE = /^\d{4}-\d{2}-\d{2}$/

const api = useApi()
const route = useRoute()
const router = useRouter()
const { me, can, grant } = useMe()
const { businessDate: today, error: todayError, load: loadToday } = useStoreToday()
const roster = useCustomerRoster()

const statusTabs: { key: Status, label: string }[] = [
  { key: 'all', label: '全部' },
  { key: 'paid', label: '已结' },
  { key: 'voided', label: '已撤' }
]

// 日期、状态、第几页都写在网址里，刷新、返回还在。日期框打到一半会给空值，这时不动网址。
const date = computed({
  get: () => typeof route.query.date === 'string' && DATE.test(route.query.date) ? route.query.date : today.value,
  set: (value) => {
    if (value) setQuery({ date: value === today.value ? undefined : value, page: undefined })
  }
})
const status = computed<Status>({
  get: () => statusTabs.some(t => t.key === route.query.status) ? route.query.status as Status : 'all',
  set: value => setQuery({ status: value === 'all' ? undefined : value, page: undefined })
})
const page = computed(() => {
  const n = Number(route.query.page)
  return Number.isInteger(n) && n > 1 ? n : 1
})
const queryKey = computed(() => `${date.value}|${status.value}|${page.value}`)

function setQuery(patch: Record<string, string | undefined>) {
  router.replace({ query: { ...route.query, ...patch } })
}

const orders = ref<Order[]>([])
const total = ref(0)
const sealedThrough = ref<string | null>(null)
const staffItems = ref<{ label: string, value: string }[]>([])
// 页面上这批单是按哪个日期、状态、页读的：换了条件读失败时，不把上一批留在新条件下面。
const loadedKey = ref('')
const todayFailed = ref('')

// 顾客名和单一起出来，不先写「顾客」再换。
async function fetchOrders() {
  const result = await api.POST('/api/ops/list_orders', { body: { business_date: date.value, status: status.value, limit: PAGE, offset: (page.value - 1) * PAGE } })
  if (result.data) await roster.resolve(result.data.items.map(o => o.customer_id))
  return result
}

// 没有日结权限读不到封账日；这种角色（发型师）的窗口只有当天，当天不会已经封账，撤单后端也会拦。
const pageLoad = usePageLoad({
  fetch: () => [
    fetchOrders(),
    api.POST('/api/ops/list_staff_options', { body: {} }),
    can('closing.daily') ? api.POST('/api/ops/list_day_closes', { body: { date_from: date.value, date_to: date.value } }) : null
  ],
  apply: ([list, staff, closes]) => {
    if (!list?.data || !staff?.data) return
    // 翻到最后一页之后（网址里手写的页码、或别处撤了单）：回第一页。
    if (!list.data.items.length && list.data.total && page.value > 1) {
      setQuery({ page: undefined })
      return
    }
    orders.value = list.data.items
    total.value = list.data.total
    staffItems.value = staff.data.staff.map(s => ({ label: s.name, value: s.id }))
    sealedThrough.value = closes?.data?.sealed_through ?? null
    loadedKey.value = queryKey.value
  },
  hasData: () => loadedKey.value === queryKey.value,
  onFail: () => {
    orders.value = []
    total.value = 0
    loadedKey.value = ''
  },
  refreshOn: ['orders', 'closing']
})

async function start() {
  todayFailed.value = ''
  const before = queryKey.value
  if (!today.value && !await loadToday()) {
    todayFailed.value = todayError.value || '营业日没读出来'
    return
  }
  // 读到营业日后日期变了的话，下面的 watch 已经去读了，这里不再读一遍。
  if (queryKey.value === before) await pageLoad.load()
}

onMounted(start)
watch(queryKey, () => {
  if (today.value) void pageLoad.load()
})

const ready = computed(() => loadedKey.value === queryKey.value)
const sealed = computed(() => ready.value && !!sealedThrough.value && date.value <= sealedThrough.value)

function mayChange(permission: string, order: Order) {
  return mayChangeOrder(grant(permission), order, today.value, me.value?.staff.id)
}

function mayVoid(order: Order) {
  if (sealedThrough.value && order.business_date <= sealedThrough.value) return false
  return mayChange('order.void', order)
}

function customerName(id: string) {
  return roster.label(id, '顾客')
}

function staffName(id: string | null | undefined) {
  return staffItems.value.find(s => s.value === id)?.label || '未填'
}

function dayTitle(value: string) {
  const [, m, d] = value.split('-')
  return `${Number(m)}月${Number(d)}日 ${weekdayOf(value)}`
}

function moveDay(delta: number) {
  date.value = addDays(date.value, delta)
}

const summary = computed(() => {
  if (!ready.value || !total.value) return ''
  const what = status.value === 'paid' ? '已结 ' : status.value === 'voided' ? '撤了 ' : ''
  return `${what}${total.value} 张单`
})

const first = computed(() => (page.value - 1) * PAGE + 1)
const last = computed(() => Math.min(page.value * PAGE, total.value))

function goPage(n: number) {
  setQuery({ page: n === 1 ? undefined : String(n) })
}

const emptyTitle = computed(() => {
  if (status.value === 'voided') return '这天没有撤掉的单'
  if (status.value === 'paid') return '这天没有结账的单'
  return date.value === today.value ? '今天还没有结账的单' : '这天没有单'
})
</script>

<template>
  <div class="space-y-4">
    <LoadError v-if="todayFailed" title="营业日没读出来" :hint="todayFailed" @retry="start" />
    <template v-else-if="date">
      <!-- 换日子照预约页（DESIGN.md「换日子、换月份」）：今天、‹ ›、宋体大日期，后面日期框；再后面是看哪种单。 -->
      <div class="flex flex-wrap items-center gap-2">
        <div class="flex items-center gap-1">
          <UButton color="neutral" variant="outline" size="sm" :disabled="date === today" @click="date = today">今天</UButton>
          <UButton size="sm" icon="i-lucide-chevron-left" color="neutral" variant="ghost" aria-label="前一天" @click="moveDay(-1)" />
          <UButton size="sm" icon="i-lucide-chevron-right" color="neutral" variant="ghost" aria-label="后一天" :disabled="date >= today" @click="moveDay(1)" />
        </div>
        <h2 class="figure" data-testid="orders-day">{{ dayTitle(date) }}</h2>
        <span v-if="summary" class="ms-1 text-meta text-muted tabular-nums" data-testid="orders-summary">{{ summary }}</span>
        <DateInput v-model="date" :max="today" size="sm" aria-label="营业日" class="ms-2 w-36" />
        <ViewTabs v-model="status" :items="statusTabs" label="单据状态" class="ms-auto" />
      </div>
      <p v-if="sealed" class="text-sm text-muted" data-testid="orders-sealed">这天已封账，不能撤单；换服务人员的话，业绩改动记在今天。</p>

      <LoadError v-if="pageLoad.error.value" title="单据没读出来" :hint="pageLoad.error.value" @retry="pageLoad.load" />
      <ListSkeleton v-else-if="!ready" :rows="5" />
      <EmptyState v-else-if="!orders.length" :title="emptyTitle" />
      <div v-else class="border-y border-default" :class="pageLoad.loading.value && 'opacity-60'">
        <SettledOrders
          :orders="orders"
          :customer-name="customerName"
          :can-void="mayVoid"
          :can-change-staff="o => mayChange('order.edit', o)"
          :staff-items="staffItems"
          :staff-name="staffName"
          @changed="pageLoad.load"
          @voided="pageLoad.load"
        />
      </div>

      <div v-if="ready && total > PAGE" class="flex items-center gap-2 text-sm text-muted" data-testid="orders-pager">
        <span class="tabular-nums">第 {{ first }} – {{ last }} 张，共 {{ total }} 张</span>
        <UButton color="neutral" variant="outline" class="ms-auto" :disabled="page <= 1" @click="goPage(page - 1)">上一页</UButton>
        <UButton color="neutral" variant="outline" :disabled="last >= total" @click="goPage(page + 1)">下一页</UButton>
      </div>
    </template>
    <ListSkeleton v-else :rows="5" />
  </div>
</template>
