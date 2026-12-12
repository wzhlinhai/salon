<script setup lang="ts">
import type { components } from '~/utils/api'

// 单据（设计审查 P1-12）：按营业日查已结和已撤的单。能不能换人、撤单按角色的时间窗口（角色页可改，不写死），
// 和后端 checkEdit 同一条规则；封了账的营业日谁都不能动。改项目、改价后端还不支持，不在这里出现。
definePageMeta({ permission: 'order.create', title: '单据', art: 'spike' })

type Order = components['schemas']['Order']
type Status = 'all' | 'paid' | 'voided'
const PAGE = 50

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
const DATE = /^\d{4}-\d{2}-\d{2}$/

// 日期、状态、第几页都写在网址里，刷新、返回还在。
const date = computed({
  get: () => typeof route.query.date === 'string' && DATE.test(route.query.date) ? route.query.date : today.value,
  set: value => setQuery({ date: value === today.value ? undefined : value, page: undefined })
})
const status = computed<Status>({
  get: () => statusTabs.some(t => t.key === route.query.status) ? route.query.status as Status : 'all',
  set: value => setQuery({ status: value === 'all' ? undefined : value, page: undefined })
})
const page = computed(() => Math.max(1, Number(route.query.page) || 1))

function setQuery(patch: Record<string, string | undefined>) {
  router.replace({ query: { ...route.query, ...patch } })
}

const orders = ref<Order[]>([])
const total = ref(0)
const sealedThrough = ref<string | null>(null)
const staffItems = ref<{ label: string, value: string }[]>([])
const loading = ref(false)
const failed = ref('')
const guard = useRequestGuard()

const sealed = computed(() => !!sealedThrough.value && !!date.value && date.value <= sealedThrough.value)

// 和收银页 mayChange 同一条规则：本人范围只能改自己开的或自己在岗位上的单；时间窗口按营业日算。
function mayChange(permission: string, order: Order) {
  if (sealed.value) return false
  const g = grant(permission)
  if (!g) return false
  if (g.windowDays !== null && today.value && order.business_date < addDays(today.value, -g.windowDays)) return false
  if (g.scope === 'self') {
    const id = me.value?.staff.id
    return order.opened_by === id || order.items.some(item => item.positions.some(p => p.staff_id === id))
  }
  return true
}

function customerName(id: string) {
  return roster.label(id, '顾客')
}

function staffName(id: string | null | undefined) {
  return staffItems.value.find(s => s.value === id)?.label || '未填'
}

async function loadStaff() {
  const { data } = await api.POST('/api/ops/list_staff_options', { body: {} })
  if (data) staffItems.value = data.staff.map(s => ({ label: s.name, value: s.id }))
}

async function load() {
  const day = date.value
  if (!day) return
  const current = guard.next()
  loading.value = true
  try {
    // 没有日结权限读不到封账日；这种角色（发型师）的窗口只有当天，当天不会已经封账。
    const [list, closes] = await Promise.all([
      api.POST('/api/ops/list_orders', { body: { business_date: day, status: status.value, limit: PAGE, offset: (page.value - 1) * PAGE } }),
      can('closing.daily') ? api.POST('/api/ops/list_day_closes', { body: { date_from: day, date_to: day } }) : Promise.resolve(null)
    ])
    if (!current()) return
    if (!list.data) {
      failed.value = errorText(list.error)
      return
    }
    failed.value = ''
    sealedThrough.value = closes?.data?.sealed_through ?? null
    orders.value = list.data.items
    total.value = list.data.total
    await roster.resolve(list.data.items.map(o => o.customer_id))
  } finally {
    if (current()) loading.value = false
  }
}

onMounted(async () => {
  if (!await loadToday()) {
    failed.value = todayError.value || '营业日读取失败'
    return
  }
  loadStaff()
  await load()
})
watch(() => [route.query.date, route.query.status, route.query.page], load)

const summary = computed(() => {
  if (!total.value) return ''
  const day = date.value === today.value ? '今天' : `${formatDate(date.value)} ${weekdayOf(date.value)}`
  const what = status.value === 'paid' ? '已结' : status.value === 'voided' ? '撤了' : ''
  return `${day}${what} ${total.value} 张单`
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
    <div class="flex flex-wrap items-center gap-3">
      <DateInput v-model="date" :max="today" aria-label="营业日" class="w-36" />
      <ViewTabs v-model="status" :items="statusTabs" label="单据状态" />
      <span v-if="summary" class="ms-auto text-sm text-muted tabular-nums">{{ summary }}</span>
    </div>
    <p v-if="sealed" class="text-sm text-muted" data-testid="orders-sealed">这天已封账，单据只能看，不能换人或撤单。</p>

    <LoadError v-if="failed && !orders.length" title="单据没读出来" :hint="failed" @retry="load" />
    <ListSkeleton v-else-if="loading && !orders.length" :rows="5" />
    <EmptyState v-else-if="!orders.length" :title="emptyTitle" />
    <div v-else class="border-y border-default" :class="loading && 'opacity-60'">
      <SettledOrders
        :orders="orders"
        :customer-name="customerName"
        :can-void="o => mayChange('order.void', o)"
        :can-change-staff="o => mayChange('order.edit', o)"
        :staff-items="staffItems"
        :staff-name="staffName"
        @changed="load"
        @voided="load"
      />
    </div>

    <div v-if="total > PAGE" class="flex items-center gap-2 text-sm text-muted" data-testid="orders-pager">
      <span class="tabular-nums">第 {{ first }} – {{ last }} 张，共 {{ total }} 张</span>
      <UButton color="neutral" variant="outline" class="ms-auto" :disabled="page <= 1" @click="goPage(page - 1)">上一页</UButton>
      <UButton color="neutral" variant="outline" :disabled="last >= total" @click="goPage(page + 1)">下一页</UButton>
    </div>
  </div>
</template>
