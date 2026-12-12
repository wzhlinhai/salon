<script setup lang="ts">
import type { components } from '~/utils/api'
import { scanIntent, scanQuery } from '~/utils/scanInput'

// 开单弹窗里「认出顾客」（设计审查 P0-2）：搜名字、手机号或尾号；只找到一位按回车就选上，同名的要点；
// 找不到时当场建档（新顾客弹窗的「选中」用法，建完回到这里，不跳走）。
type Customer = components['schemas']['Customer']
const emit = defineEmits<{ picked: [customer: Customer], cancel: [] }>()

const api = useApi()
const { can } = useMe()
const toast = useToast()
const query = ref('')
const matches = ref<Customer[]>([])
const searched = ref('')
const loading = ref(false)
const guard = useRequestGuard()
const createOpen = ref(false)
const createPhone = ref('')

watch(query, () => {
  guard.invalidate()
  loading.value = false
  matches.value = []
  searched.value = ''
})

async function search() {
  const value = query.value.trim()
  if (!value) return
  const current = guard.next()
  loading.value = true
  try {
    const { data, error } = await api.POST('/api/ops/search_customers', { body: { query: scanQuery(value), include_unidentified: false, limit: 20 } })
    if (!current()) return
    if (!data) {
      toast.add({ title: errorText(error), color: 'error' })
      return
    }
    searched.value = value
    matches.value = data.items
    const only = data.items.length === 1 ? data.items[0] : undefined
    if (only) emit('picked', only)
  } finally {
    if (current()) loading.value = false
  }
}

const phone = computed(() => scanIntent(searched.value) === 'phone' ? scanQuery(searched.value) : '')

function create() {
  createPhone.value = phone.value
  createOpen.value = true
}
</script>

<template>
  <div class="space-y-2" data-testid="customer-picker">
    <form class="flex items-center gap-2" @submit.prevent="search">
      <UInput v-model="query" autofocus autocomplete="off" icon="i-lucide-search" placeholder="姓名、手机号或尾号" aria-label="认出顾客" class="min-w-0 flex-1" />
      <UButton type="submit" color="neutral" variant="outline" :loading="loading">查找</UButton>
      <UButton color="neutral" variant="ghost" @click="emit('cancel')">不认了</UButton>
    </form>
    <div v-if="matches.length > 1" class="flex flex-wrap gap-2" data-testid="customer-picker-matches">
      <span class="w-full text-meta text-muted">找到 {{ matches.length }} 位，点一位：</span>
      <UButton v-for="c in matches" :key="c.id" color="neutral" variant="outline" @click="emit('picked', c)">
        {{ customerLabel(c) }} · {{ c.phone || '无手机号' }}
      </UButton>
    </div>
    <div v-else-if="searched && !matches.length" class="flex flex-wrap items-center gap-2">
      <!-- empty-state-exempt: 搜索没对上的一句状态，旁边紧跟新建顾客 -->
      <span class="text-meta text-muted">没有找到「{{ searched }}」</span>
      <UButton v-if="can('customer.edit')" size="sm" color="neutral" variant="outline" data-testid="customer-picker-create" @click="create">{{ phone ? '用这个号新建顾客' : '新建顾客' }}</UButton>
    </div>
    <NewCustomerModal v-model:open="createOpen" :phone="createPhone" pick @created="c => emit('picked', c)" />
  </div>
</template>
