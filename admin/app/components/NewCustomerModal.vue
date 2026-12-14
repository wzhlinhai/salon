<script setup lang="ts">
import type { components } from '~/utils/api'

// 新顾客（样稿 L6）：只问手机号和怎么称呼，怎么来的点一下（选填），发质、喜好进了档案再补。
// 按钮直接通往下一步：底部「取消」始终在左，能开单的人右排「仅建档」「建档并开单」；不能开单的只有「建档」。
// 顾客页的「新建顾客」和全局搜索里「用这个号新建」共用；手机号已有档案时打开那位，不重建。
// pick：开单弹窗里「认出顾客」当场建档，只有一个「建档」按钮，建完把这位交回去（created），不跳页面。
const open = defineModel<boolean>('open', { required: true })
const props = defineProps<{ phone?: string, pick?: boolean }>()
const emit = defineEmits<{ created: [customer: components['schemas']['Customer']] }>()

const api = useApi()
const toast = useToast()
const { can } = useMe()
const canOrder = computed(() => !props.pick && can('order.create'))

const phoneInput = ref('')
const name = ref('')
const source = ref('')
const sources = ref<components['schemas']['CustomerSource'][]>([])
const savingMode = ref<'only' | 'order' | null>(null)
const saving = computed(() => savingMode.value !== null)
const fromSearch = computed(() => !!props.phone)

// 关了又马上打开时，上一次读来源的回包晚到也不该再弹提示、改列表。
const sourcesGuard = useRequestGuard()

watch(open, async (value) => {
  if (!value) return
  phoneInput.value = props.phone ?? ''
  name.value = ''
  source.value = ''
  const current = sourcesGuard.next()
  const res = await api.POST('/api/ops/list_customer_sources', { body: {} })
  if (!current() || !open.value) return
  if (!res.data) toast.add({ title: '来源加载失败', description: '可先不选来源，稍后在档案中补充', color: 'warning' })
  sources.value = res.data?.items.filter(s => s.active) ?? []
}, { immediate: true })

// 来源多了（真实门店有十几个）不全铺开（DESIGN.md「从长名单里挑几个」）：前排放门店排在前面的 6 个，
// 其余收进「更多」菜单；从菜单里挑上的也变成胶囊、排在前排末尾。
const FRONT_SOURCES = 6
const frontSources = computed(() => {
  const front = sources.value.slice(0, FRONT_SOURCES)
  const picked = sources.value.find(s => s.id === source.value)
  return picked && !front.includes(picked) ? [...front, picked] : front
})
const moreSources = computed(() => sources.value
  .filter(s => !frontSources.value.includes(s))
  .map(s => ({ label: s.name, onSelect: () => pickSource(s.id) })))

function pickSource(id: string) {
  source.value = source.value === id ? '' : id
}

async function save(thenOrder: boolean) {
  if (saving.value) return
  savingMode.value = thenOrder ? 'order' : 'only'
  try {
    const res = await api.POST('/api/ops/create_customer', {
      body: {
        phone: phoneInput.value.replace(/[\s-]/g, '') || undefined,
        name: name.value.trim() || undefined,
        source_id: source.value || undefined
      }
    })
    if (!res.data) {
      toast.add({ title: errorText(res.error), color: 'error' })
      return
    }
    // 已有档案时后端不改原档案，填的称呼、来源没用上，要说清楚。
    if (res.data.existed) toast.add({ title: '这个手机号已有档案', description: '打开的是原来那位，称呼、来源没有改', color: 'info' })
    open.value = false
    if (props.pick) {
      emit('created', res.data.customer)
      return
    }
    const id = res.data.customer.id
    await navigateTo(thenOrder ? { path: '/cashier', query: { open: 'customer', customer: id } } : `/customers/${id}`)
  } finally {
    savingMode.value = null
  }
}
</script>

<template>
  <UModal v-model:open="open" title="新顾客">
    <template #body>
      <!-- 输完按回车就是主按钮。 -->
      <form class="space-y-4" @submit.prevent="save(canOrder)">
        <div class="grid grid-cols-2 gap-4">
          <UFormField label="手机号">
            <UInput v-model="phoneInput" type="tel" class="w-full" :ui="{ base: 'tabular-nums' }" />
          </UFormField>
          <UFormField label="称呼">
            <UInput v-model="name" placeholder="比如：陈小姐" class="w-full" :autofocus="fromSearch" />
          </UFormField>
        </div>
        <div v-if="sources.length">
          <p class="mb-2 text-sm text-muted">来源</p>
          <div class="flex flex-wrap gap-2" role="group" aria-label="来源">
            <button
              v-for="item in frontSources"
              :key="item.id"
              type="button"
              :aria-pressed="source === item.id"
              class="inline-flex min-h-8 items-center rounded-full px-4 py-1 text-meta transition-colors"
              :class="source === item.id ? 'bg-inverted text-inverted' : 'bg-elevated text-default hover:bg-accented'"
              @click="pickSource(item.id)"
            >
              {{ item.name }}
            </button>
            <UDropdownMenu v-if="moreSources.length" :items="moreSources">
              <button type="button" class="inline-flex min-h-8 items-center gap-1 rounded-full px-3 py-1 text-meta text-muted transition-colors hover:bg-hover hover:text-default">
                更多 {{ moreSources.length }}
                <UIcon name="i-lucide-chevron-down" class="size-3.5" aria-hidden="true" />
              </button>
            </UDropdownMenu>
          </div>
        </div>
        <button type="submit" class="hidden" aria-hidden="true" tabindex="-1" />
      </form>
    </template>
    <template #footer>
      <!-- 保留真正的「取消」在左，能开单时依次排「取消」「仅建档」「建档并开单」。 -->
      <ModalActions @cancel="open = false">
        <UButton v-if="canOrder" color="neutral" variant="outline" :loading="savingMode === 'only'" :disabled="saving" @click="save(false)">仅建档</UButton>
        <UButton :loading="savingMode === (canOrder ? 'order' : 'only')" :disabled="saving" @click="save(canOrder)">{{ canOrder ? '建档并开单' : '建档' }}</UButton>
      </ModalActions>
    </template>
  </UModal>
</template>
