<script setup lang="ts">
import type { components } from '~/utils/api'
import { isImeKey } from '~/utils/ime'
import { scanIntent, scanQuery } from '~/utils/scanInput'

// 顾客搜索与选择，边输入边列出候选人，点一位选中；按回车马上找，不等停顿：
// - mode="identify"（默认，开单弹窗）：按回车时只找到一位就直接选上，找不到当场建档。
//   边输入时只列出来不替人选，免得名字没打完就认成别人。
//   不认也能开单，所以搜索框平时没有收起按钮；closable（换人、团购开单）才给「收起」。
// 找到几位时上下键挑、回车选中；同名的另写上次到店，不用只靠手机号认。
// - mode="list"（约时间弹窗）：没有这位就点「新顾客」（create，带上刚才找的字）。
type Customer = components['schemas']['Customer']
const props = withDefaults(defineProps<{ mode?: 'identify' | 'list', closable?: boolean }>(), { mode: 'identify' })
const emit = defineEmits<{ picked: [customer: Customer], cancel: [], create: [query: string] }>()

const LIMIT = 8
const api = useApi()
const { can } = useMe()
const query = ref('')
const matches = ref<Customer[]>([])
// 键盘停在第几位；-1 是还在输入框里，没挑。
const at = ref(-1)
const visits = ref<Record<string, string>>({})
const listId = useId()
const searched = ref('')
const searchAction = useGuardedAction()
const { busy: loading } = searchAction
const createOpen = ref(false)
const createPhone = ref('')
let timer: ReturnType<typeof setTimeout> | undefined
// 拼音还没选字时框里是字母，不拿去找。
let composing = false

// 换了词就清掉上一词的结果，免得点到上一个词搜出来的人。
function clear() {
  clearTimeout(timer)
  searchAction.invalidate()
  matches.value = []
  at.value = -1
  visits.value = {}
  searched.value = ''
}

function reset() {
  query.value = ''
  clear()
}

function schedule() {
  clear()
  if (!composing && query.value.trim()) timer = setTimeout(search, 300)
}

function onCompositionEnd() {
  composing = false
  schedule()
}

watch(query, schedule)
onBeforeUnmount(() => clearTimeout(timer))

async function search() {
  clearTimeout(timer)
  const value = query.value.trim()
  if (!value) return
  await searchAction.post(
    () => api.POST('/api/ops/search_customers', { body: { query: scanQuery(value), include_unidentified: false, limit: LIMIT } }),
    (data) => {
      searched.value = value
      matches.value = data.items
      at.value = -1
      void loadVisits(value)
    }
  )
}

// 有同名的才多查一次上次到店；查不到就只看手机号，不打扰。
const namesakes = computed(() => {
  const seen = matches.value.map(c => c.name)
  return new Set(seen.filter((name, i) => name && seen.indexOf(name) !== i))
})

async function loadVisits(value: string) {
  if (!namesakes.value.size || !can('customer.view')) return
  const { data } = await api.POST('/api/ops/list_customer_overview', { body: { query: scanQuery(value), segment: 'all', sort: 'last_visit', limit: 50, offset: 0 } })
  if (!data || searched.value !== value) return
  visits.value = Object.fromEntries(data.items.map(row => [row.customer.id, row.last_visit_date ? `${monthDay(row.last_visit_date)}来过` : '未到过店']))
}

function step(event: KeyboardEvent, offset: number) {
  if (isImeKey(event) || !matches.value.length) return
  event.preventDefault()
  at.value = Math.min(matches.value.length - 1, Math.max(0, at.value + offset))
  void nextTick(() => document.getElementById(`${listId}-${at.value}`)?.scrollIntoView({ block: 'nearest' }))
}

async function onEnter(event: KeyboardEvent) {
  if (isImeKey(event)) return
  event.preventDefault()
  const value = query.value.trim()
  const chosen = searched.value === value ? matches.value[at.value] : undefined
  if (chosen) return emit('picked', chosen)
  await search()
  const only = matches.value.length === 1 ? matches.value[0] : undefined
  if (props.mode === 'identify' && only && searched.value === value) emit('picked', only)
}

const phone = computed(() => scanIntent(searched.value) === 'phone' ? scanQuery(searched.value) : '')

function create() {
  createPhone.value = phone.value
  createOpen.value = true
}

defineExpose({ query, reset })
</script>

<template>
  <div class="space-y-2" data-testid="customer-picker">
    <div class="flex items-center gap-2">
      <UInput
        v-model="query"
        :autofocus="mode === 'identify'"
        :data-first-field="mode === 'identify' ? '' : undefined"
        autocomplete="off"
        icon="i-lucide-search"
        :loading="loading"
        placeholder="姓名、手机号或尾号"
        :aria-label="mode === 'identify' ? '识别顾客' : '搜索顾客'"
        class="min-w-0 flex-1"
        aria-autocomplete="list"
        :aria-controls="matches.length ? listId : undefined"
        :aria-activedescendant="at >= 0 ? `${listId}-${at}` : undefined"
        @compositionstart="composing = true"
        @compositionend="onCompositionEnd"
        @keydown.enter="onEnter"
        @keydown.down="step($event, 1)"
        @keydown.up="step($event, -1)"
      />
      <UButton v-if="closable" color="neutral" variant="ghost" @click="emit('cancel')">收起</UButton>
    </div>
    <!-- 最多露四位半，看得出下面还有；再往下在这一块里滚，不把项目挤出屏幕。 -->
    <div v-if="matches.length" :id="listId" class="-mx-2 max-h-41 overflow-y-auto overscroll-contain" data-customer-results>
      <button v-for="(customer, index) in matches" :id="`${listId}-${index}`" :key="customer.id" type="button" class="flex w-full items-center gap-3 rounded-md px-2 py-2 text-start text-sm hover:bg-hover focus-visible:outline-2 focus-visible:outline-primary" :class="index === at && 'bg-hover'" @click="emit('picked', customer)">
        <span class="min-w-0 flex-1 truncate">{{ customerLabel(customer) }}<span v-if="customer.name && namesakes.has(customer.name) && visits[customer.id]" class="ms-2 text-meta text-muted tabular-nums">{{ visits[customer.id] }}</span></span>
        <span class="shrink-0 text-muted tabular-nums">{{ customer.phone || '无手机号' }}</span>
      </button>
    </div>
    <p v-if="matches.length === LIMIT" class="text-meta text-muted">已列出 {{ LIMIT }} 位，请输入更多字符缩小范围</p>
    <div v-if="mode === 'list' || (searched && !matches.length)" class="flex flex-wrap items-center gap-2">
      <!-- empty-state-exempt: 搜索没对上的一句状态，旁边紧跟新顾客 -->
      <span v-if="searched && !matches.length" class="text-meta text-muted">未找到「{{ searched }}」</span>
      <UButton v-if="mode === 'list'" size="sm" color="neutral" variant="ghost" @click="emit('create', query.trim())">新顾客</UButton>
      <UButton v-else-if="can('customer.edit')" size="sm" color="neutral" variant="ghost" data-testid="customer-picker-create" @click="create">{{ phone ? '用该号码新建顾客' : '新建顾客' }}</UButton>
    </div>
    <NewCustomerModal v-if="mode === 'identify'" v-model:open="createOpen" :phone="createPhone" pick @created="c => emit('picked', c)" />
  </div>
</template>
