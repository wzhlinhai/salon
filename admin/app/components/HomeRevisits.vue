<script setup lang="ts">
import type { MoreAction } from './MoreMenu.vue'
import type { components } from '~/utils/api'

// 首页的「今日回访」：门店 AI 每天早上挑出卡里还有余量、或好久没来的顾客，交给负责的员工，每位附一句话术。
// 点「查看话术」在原位展开：复制话术发给顾客，发完点「已回访」再选顾客的反应，不打算联系的在 ··· 里点「跳过」。
// 处理过的收起来，只在标题旁计数。
type MyRevisit = components['schemas']['MyRevisit']
type Mark = 'done' | 'skipped'
type Reaction = NonNullable<components['schemas']['MarkRevisitInput']['reaction']>

// 顾客的反应（工单 #421）：标已回访时必须选一个，门店 AI 据此看回访有没有用。
const reactions: Array<{ value: Reaction, label: string }> = [
  { value: 'booked', label: '已预约' },
  { value: 'already_booked', label: '已有预约' },
  { value: 'not_needed', label: '无需回访' },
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
const unfolded = ref('')
const loaded = ref(false)
const guard = useRequestGuard()
const kept = useKept('my-revisits', { items, loaded }, () => [props.date])

async function load() {
  const current = guard.next()
  const { data } = await api.POST('/api/ops/list_my_revisits', { body: {} })
  // 读不出来时留着已显示的；第一次就没读出来，这一块不出，不在首页上报错。
  if (!current()) return
  if (!data) return kept.drop()
  items.value = data.items
  loaded.value = true
  kept.save()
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

// 常用的「复制话术」「已回访」露在外面，其余收进 ···。
function moreActions(item: MyRevisit): MoreAction[] {
  const skip = { label: '跳过', run: () => void mark(item, 'skipped') }
  return can('booking.manage') ? [{ label: '代预约', run: () => helpBook(item) }, skip] : [skip]
}

const open = computed(() => items.value.filter(item => item.status === 'open'))
const handled = computed(() => items.value.length - open.value.length)

function fact(item: MyRevisit) {
  if (item.reason === 'lapsed') return `${item.days_since_last_visit} 天未到店`
  const left = [
    item.remaining_count ? `卡内余额 ${item.remaining_count} 次` : '',
    item.remaining_amount ? `储值余额 ${yuan(item.remaining_amount)}` : ''
  ].filter(Boolean)
  return left.length ? left.join('，') : '卡内有余额'
}

let copyTimer: ReturnType<typeof setTimeout> | undefined

onBeforeUnmount(() => clearTimeout(copyTimer))

async function copy(item: MyRevisit) {
  try {
    await navigator.clipboard.writeText(item.script)
  } catch {
    toast.add({ title: '复制失败，请手动选中话术复制', color: 'error' })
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
  <BoxSection v-if="loaded && items.length" rows title="今日回访" data-testid="home-revisits">
    <template v-if="handled" #aside>已处理 {{ handled }}</template>
    <EmptyState v-if="!open.length" title="今日回访已全部处理" />
    <ul v-else>
      <li v-for="item in open" :key="item.id" class="border-b border-line py-2.5 last:border-0" :data-revisit="item.id">
        <div class="flex items-start gap-4">
          <div class="min-w-0 flex-1">
            <NuxtLink :to="`/customers/${item.customer_id}`" class="tap-area text-base font-medium underline-offset-4 hover:underline">{{ item.customer_name }}</NuxtLink>
            <p class="text-meta text-dimmed tabular-nums">{{ fact(item) }}</p>
          </div>
          <UButton size="sm" color="neutral" variant="ghost" class="shrink-0" :aria-expanded="unfolded === item.id" @click="unfolded = unfolded === item.id ? '' : item.id">{{ unfolded === item.id ? '收起' : '查看话术' }}</UButton>
        </div>
        <FoldBox>
          <div v-if="unfolded === item.id" class="pt-3">
            <p class="text-base leading-relaxed text-pretty" data-testid="revisit-script">{{ item.script }}</p>
            <div v-if="choosing !== item.id" class="mt-3 flex flex-wrap items-center gap-2">
              <UButton size="sm" color="neutral" variant="ghost" @click="copy(item)">{{ copied === item.id ? '已复制' : '复制话术' }}</UButton>
              <UButton size="sm" color="neutral" variant="ghost" :disabled="!!marking[item.id]" @click="choosing = item.id">已回访</UButton>
              <MoreMenu :items="moreActions(item)" :aria-label="`${item.customer_name} 的回访操作`" :loading="marking[item.id] === 'skipped'" :disabled="!!marking[item.id]" />
            </div>
            <div v-else class="mt-3 flex flex-wrap items-center gap-2" data-testid="revisit-reactions">
              <span class="me-1 text-meta text-dimmed">回访结果</span>
              <UButton v-for="r in reactions" :key="r.value" size="sm" color="neutral" variant="ghost" :disabled="!!marking[item.id]" @click="mark(item, 'done', r.value)">{{ r.label }}</UButton>
              <button type="button" class="tap-area ms-1 text-meta text-dimmed hover:text-default" :disabled="!!marking[item.id]" @click="choosing = null">取消</button>
            </div>
          </div>
        </FoldBox>
      </li>
    </ul>
  </BoxSection>
</template>
