<script setup lang="ts">
import type { components } from '~/utils/api'
import { isImeKey } from '~/utils/ime'
import { scanIntent, scanQuery } from '~/utils/scanInput'

// 顾客搜索与选择：
// - mode="identify"（默认，开单弹窗）：搜名字、手机号或尾号，只找到一位直接选上，找不到当场建档。
//   不认也能开单，所以搜索框平时没有收起按钮；closable（换人、团购开单）才给「收起」。
// - mode="list"（约时间弹窗）：按姓名/手机号列出候选人，点击选中；没有这位就点「新顾客」（create，带上刚才找的字）。
type Customer = components['schemas']['Customer']
const props = withDefaults(defineProps<{ mode?: 'identify' | 'list', closable?: boolean }>(), { mode: 'identify' })
const emit = defineEmits<{ picked: [customer: Customer], cancel: [], create: [query: string] }>()

const api = useApi()
const { can } = useMe()
const query = ref('')
const matches = ref<Customer[]>([])
const searched = ref('')
const searchAction = useGuardedAction()
const { busy: loading } = searchAction
const createOpen = ref(false)
const createPhone = ref('')

function reset() {
  searchAction.invalidate()
  query.value = ''
  matches.value = []
  searched.value = ''
}

watch(query, () => {
  searchAction.invalidate()
  matches.value = []
  searched.value = ''
})

async function search() {
  if (props.mode === 'list') {
    await searchAction.post(
      () => api.POST('/api/ops/search_customers', { body: { query: query.value, limit: 10 } }),
      (data) => {
        searched.value = query.value.trim()
        matches.value = data.items
      }
    )
    return
  }
  const value = query.value.trim()
  if (!value) return
  await searchAction.post(
    () => api.POST('/api/ops/search_customers', { body: { query: scanQuery(value), include_unidentified: false, limit: 20 } }),
    (data) => {
      searched.value = value
      matches.value = data.items
      const only = data.items.length === 1 ? data.items[0] : undefined
      if (only) emit('picked', only)
    }
  )
}

const phone = computed(() => scanIntent(searched.value) === 'phone' ? scanQuery(searched.value) : '')

function create() {
  createPhone.value = phone.value
  createOpen.value = true
}

defineExpose({ query, reset })
</script>

<template>
  <div v-if="mode === 'list'" class="space-y-2">
    <div class="flex gap-2">
      <UInput v-model="query" aria-label="搜索顾客" placeholder="姓名或手机号" class="flex-1" @keydown.enter="!isImeKey($event) && search()" />
      <UButton :loading="loading" color="neutral" variant="ghost" icon="i-lucide-search" @click="search">查找</UButton>
    </div>
    <div v-if="matches.length" class="-mx-2" data-customer-results>
      <button v-for="customer in matches" :key="customer.id" type="button" class="flex w-full items-center gap-3 rounded-md px-2 py-2 text-start text-sm hover:bg-hover focus-visible:outline-2 focus-visible:outline-primary" @click="emit('picked', customer)">
        <span class="min-w-0 flex-1 truncate">{{ customerLabel(customer) }}</span>
        <span v-if="customer.phone" class="shrink-0 text-muted tabular-nums">{{ customer.phone }}</span>
      </button>
    </div>
    <div class="flex flex-wrap items-center gap-2">
      <!-- empty-state-exempt: 搜索没对上的一句状态，旁边紧跟新顾客 -->
      <span v-if="searched && !matches.length" class="text-meta text-muted">没有找到「{{ searched }}」</span>
      <UButton size="sm" color="neutral" variant="ghost" icon="i-lucide-plus" @click="emit('create', query.trim())">新顾客</UButton>
    </div>
  </div>
  <div v-else class="space-y-2" data-testid="customer-picker">
    <form class="flex items-center gap-2" @submit.prevent="search">
      <UInput v-model="query" autofocus data-first-field autocomplete="off" placeholder="姓名、手机号或尾号" aria-label="认出顾客" class="min-w-0 flex-1" />
      <UButton type="submit" color="neutral" variant="ghost" :loading="loading" icon="i-lucide-search">查找</UButton>
      <UButton v-if="closable" color="neutral" variant="ghost" @click="emit('cancel')">收起</UButton>
    </form>
    <div v-if="matches.length > 1" class="flex flex-wrap gap-2" data-testid="customer-picker-matches">
      <span class="w-full text-meta text-muted">找到 {{ matches.length }} 位，点一位：</span>
      <UButton v-for="c in matches" :key="c.id" color="neutral" variant="ghost" @click="emit('picked', c)">
        {{ customerLabel(c) }} · {{ c.phone || '无手机号' }}
      </UButton>
    </div>
    <div v-else-if="searched && !matches.length" class="flex flex-wrap items-center gap-2">
      <!-- empty-state-exempt: 搜索没对上的一句状态，旁边紧跟新建顾客 -->
      <span class="text-meta text-muted">没有找到「{{ searched }}」</span>
      <UButton v-if="can('customer.edit')" size="sm" color="neutral" variant="ghost" icon="i-lucide-user-plus" data-testid="customer-picker-create" @click="create">{{ phone ? '用这个号新建顾客' : '新建顾客' }}</UButton>
    </div>
    <NewCustomerModal v-model:open="createOpen" :phone="createPhone" pick @created="c => emit('picked', c)" />
  </div>
</template>
