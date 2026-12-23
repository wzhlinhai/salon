<script setup lang="ts">
import type { components } from '~/utils/api'

// 首页的「今日回访」：门店 AI 每天早上挑出卡里还有余量、或好久没来的顾客，交给负责的员工，每位附一句话术。
// 员工复制话术发给顾客，发完点「已回访」再选顾客的反应，不打算联系点「跳过」；处理过的收起来，只在标题旁计数。
// 今天没有分到回访时整块不出。
type MyRevisit = components['schemas']['MyRevisit']
type Mark = 'done' | 'skipped'
type Reaction = NonNullable<components['schemas']['MarkRevisitInput']['reaction']>

// 顾客的反应（工单 #421）：标已回访时必须选一个，门店 AI 据此看回访有没有用。
const reactions: Array<{ value: Reaction, label: string }> = [
  { value: 'booked', label: '已预约' },
  { value: 'already_booked', label: '已经约过' },
  { value: 'not_needed', label: '不需要' },
  { value: 'no_answer', label: '未接通' }
]

// date 是首页读到的营业日，换了就按新的一天重读。
const props = defineProps<{ date: string }>()

const api = useApi()
const toast = useToast()
const { can } = useMe()
const { open: aiOpen, input: aiInput } = useAiChat()
const items = ref<MyRevisit[]>([])
// 正在标的那一条和标成什么：两个按钮都不能再点，只有点的那个转圈。
const marking = ref<Record<string, Mark | undefined>>({})
const copied = ref<string | null>(null)
// 点了「已回访」、正在选反应的那一条。
const choosing = ref<string | null>(null)
const guard = useRequestGuard()

async function load() {
  const current = guard.next()
  const { data } = await api.POST('/api/ops/list_my_revisits', { body: {} })
  // 读不出来时留着已显示的；第一次就没读出来，这一块不出，不在首页上报错。
  if (!current() || !data) return
  items.value = data.items
}

watch(() => props.date, load, { immediate: true })
// 预约变动后（比如用 AI 帮这位顾客约好了）自动重读，已约好的回访随之收起。
onDataChanged(['appointments'], () => {
  void load()
})

function helpBook(item: MyRevisit) {
  aiInput.value = `预约：${item.customer_name} `
  aiOpen.value = true
}

const open = computed(() => items.value.filter(item => item.status === 'open'))
const handled = computed(() => items.value.length - open.value.length)

function fact(item: MyRevisit) {
  if (item.reason === 'lapsed') return `${item.days_since_last_visit} 天没来`
  const left = [
    item.remaining_count ? `卡里还有 ${item.remaining_count} 次` : '',
    item.remaining_amount ? `储值还剩 ${yuan(item.remaining_amount)}` : ''
  ].filter(Boolean)
  return left.length ? left.join('，') : '卡里还有余量'
}

let copyTimer: ReturnType<typeof setTimeout> | undefined

onBeforeUnmount(() => clearTimeout(copyTimer))

async function copy(item: MyRevisit) {
  try {
    await navigator.clipboard.writeText(item.script)
  } catch {
    toast.add({ title: '复制不了，请直接选中话术复制', color: 'error' })
    return
  }
  copied.value = item.id
  clearTimeout(copyTimer)
  copyTimer = setTimeout(() => {
    if (copied.value === item.id) copied.value = null
  }, 1500)
}

// 标完照服务端重读：先发出的读清单晚回来时，不会把刚标的又显示成没处理。
async function mark(item: MyRevisit, status: Mark, reaction?: Reaction) {
  if (marking.value[item.id]) return
  marking.value[item.id] = status
  try {
    const { data, error } = await api.POST('/api/ops/mark_revisit', { body: { id: item.id, status, reaction } })
    if (data) item.status = data.status
    else toast.add({ title: errorText(error), color: 'error' })
    await load()
  } finally {
    marking.value[item.id] = undefined
    if (choosing.value === item.id) choosing.value = null
  }
}
</script>

<template>
  <section v-if="items.length" data-testid="home-revisits" class="min-w-0">
    <header class="mb-2 flex items-baseline gap-2">
      <h2 class="text-base font-semibold">今日回访</h2>
      <span v-if="open.length" class="text-meta text-dimmed tabular-nums">{{ open.length }}</span>
      <span v-if="handled" class="ms-auto text-meta text-dimmed tabular-nums">已处理 {{ handled }}</span>
    </header>
    <EmptyState v-if="!open.length" title="今天的回访都处理完了" />
    <ul v-else class="flex flex-col gap-2">
      <li v-for="item in open" :key="item.id" class="rounded-card bg-elevated px-4 py-3" :data-revisit="item.id">
        <p class="flex flex-wrap items-baseline gap-x-2 text-sm">
          <NuxtLink :to="`/customers/${item.customer_id}`" class="tap-area font-medium underline-offset-4 hover:underline">{{ item.customer_name }}</NuxtLink>
          <span class="text-meta text-muted tabular-nums">{{ fact(item) }}</span>
        </p>
        <p class="mt-1 flex gap-2 text-sm text-pretty">
          <AiMark class="mt-0.5 size-4 shrink-0" />
          <span class="min-w-0" data-testid="revisit-script">{{ item.script }}</span>
        </p>
        <div class="mt-2 flex flex-wrap items-center gap-1">
          <UButton
            size="sm"
            color="neutral"
            variant="ghost"
            :icon="copied === item.id ? 'i-lucide-check' : 'i-lucide-copy'"
            @click="copy(item)"
          >
            {{ copied === item.id ? '已复制' : '复制话术' }}
          </UButton>
          <UButton
            v-if="can('booking.manage')"
            size="sm"
            color="neutral"
            variant="ghost"
            icon="i-lucide-calendar-plus"
            data-testid="revisit-book"
            @click="helpBook(item)"
          >
            帮约
          </UButton>
          <template v-if="choosing !== item.id">
            <UButton class="ms-auto" size="sm" color="neutral" variant="ghost" icon="i-lucide-skip-forward" :disabled="!!marking[item.id]" :loading="marking[item.id] === 'skipped'" @click="mark(item, 'skipped')">跳过</UButton>
            <UButton size="sm" color="neutral" variant="ghost" icon="i-lucide-check" :disabled="!!marking[item.id]" @click="choosing = item.id">已回访</UButton>
          </template>
        </div>
        <div v-if="choosing === item.id" class="mt-2 flex flex-wrap items-center gap-1" data-testid="revisit-reactions">
          <span class="me-1 text-meta text-muted">回访结果</span>
          <UButton
            v-for="r in reactions"
            :key="r.value"
            size="sm"
            color="neutral"
            variant="ghost"
            :disabled="!!marking[item.id]"
            @click="mark(item, 'done', r.value)"
          >
            {{ r.label }}
          </UButton>
          <UButton class="ms-auto" size="sm" color="neutral" variant="ghost" :disabled="!!marking[item.id]" @click="choosing = null">取消</UButton>
        </div>
      </li>
    </ul>
  </section>
</template>
