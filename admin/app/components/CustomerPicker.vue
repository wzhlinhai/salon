<script setup lang="ts">
import type { components } from '~/utils/api'
import { isImeKey } from '~/utils/ime'
import { scanIntent, scanQuery } from '~/utils/scanInput'

// 顾客搜索与选择，边输入边列出候选人，点一位选中；按回车马上找，不等停顿：
// - mode="identify"（默认，开单弹窗）：按回车时只找到一位就直接选上，找不到当场建档。
//   边输入时只列出来不替人选，免得名字没打完就认成别人。
//   不认也能开单，所以搜索框平时没有收起按钮；closable（换人、团购开单）才给「收起」。
// - mode="list"（约时间弹窗）：没有这位就点「新顾客」（create，带上刚才找的字）。
type Customer = components['schemas']['Customer']
const props = withDefaults(defineProps<{ mode?: 'identify' | 'list', closable?: boolean }>(), { mode: 'identify' })
const emit = defineEmits<{ picked: [customer: Customer], cancel: [], create: [query: string] }>()

const LIMIT = 8
const api = useApi()
const { can } = useMe()
const query = ref('')
const matches = ref<Customer[]>([])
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
    }
  )
}

async function onEnter(event: KeyboardEvent) {
  if (isImeKey(event)) return
  event.preventDefault()
  const value = query.value.trim()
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
        :aria-label="mode === 'identify' ? '认出顾客' : '搜索顾客'"
        class="min-w-0 flex-1"
        @compositionstart="composing = true"
        @compositionend="onCompositionEnd"
        @keydown.enter="onEnter"
      />
      <UButton v-if="closable" color="neutral" variant="ghost" @click="emit('cancel')">收起</UButton>
    </div>
    <div v-if="matches.length" class="-mx-2" data-customer-results>
      <button v-for="customer in matches" :key="customer.id" type="button" class="flex w-full items-center gap-3 rounded-md px-2 py-2 text-start text-sm hover:bg-hover focus-visible:outline-2 focus-visible:outline-primary" @click="emit('picked', customer)">
        <span class="min-w-0 flex-1 truncate">{{ customerLabel(customer) }}</span>
        <span class="shrink-0 text-muted tabular-nums">{{ customer.phone || '无手机号' }}</span>
      </button>
      <p v-if="matches.length === LIMIT" class="px-2 pt-1 text-meta text-muted">先列出 {{ LIMIT }} 位，没有要找的就多输几个字</p>
    </div>
    <div v-if="mode === 'list' || (searched && !matches.length)" class="flex flex-wrap items-center gap-2">
      <!-- empty-state-exempt: 搜索没对上的一句状态，旁边紧跟新顾客 -->
      <span v-if="searched && !matches.length" class="text-meta text-muted">没有找到「{{ searched }}」</span>
      <UButton v-if="mode === 'list'" size="sm" color="neutral" variant="ghost" icon="i-lucide-plus" @click="emit('create', query.trim())">新顾客</UButton>
      <UButton v-else-if="can('customer.edit')" size="sm" color="neutral" variant="ghost" icon="i-lucide-user-plus" data-testid="customer-picker-create" @click="create">{{ phone ? '用这个号新建顾客' : '新建顾客' }}</UButton>
    </div>
    <NewCustomerModal v-if="mode === 'identify'" v-model:open="createOpen" :phone="createPhone" pick @created="c => emit('picked', c)" />
  </div>
</template>
