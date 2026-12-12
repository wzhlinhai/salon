<script setup lang="ts">
import type { components } from '~/utils/api'
import type { StaffStatus } from '~/utils/staffFloor'

// 首页的「在店里」（样稿 01）：轮牌队列里今天来了的人，按轮牌顺序一人一行，右边写他现在在干什么。
// 右边那句用在岗状态（get_staff_floor，见 utils/staffFloor.ts）：轮到谁只认后端（轮牌视图的 next_staff_id），
// 有约占着的人会被跳过；有挂单的写「服务中·做谁·至几点」。传 staffId 时取这个人所在的队列，并标出「我」。
// 没有启用的队列（或这个人不在任何队列里）就整块不显示。
type Rotation = components['schemas']['Rotation']
type Turn = components['schemas']['Turn']

const props = defineProps<{ staffId?: string, serving?: Record<string, string> }>()

const api = useApi()
const rotation = ref<Rotation | null>(null)
const guard = useRequestGuard()

const staffFloor = useStaffFloor()

async function load() {
  const current = guard.next()
  void staffFloor.load()
  const queues = await api.POST('/api/ops/list_rotation_queues', { body: {} })
  if (!current()) return
  // 一次失败留着旧的，不让整块闪没。
  if (!queues.data) return
  const queue = queues.data.entries.find(row => row.active && (!props.staffId || row.members.some(member => member.staff.id === props.staffId)))
  if (!queue) {
    rotation.value = null
    return
  }
  const { data } = await api.POST('/api/ops/get_rotation', { body: { queue_id: queue.id } })
  if (!current() || !data) return
  rotation.value = data
}

watch(() => props.staffId, load, { immediate: true })

let timer: ReturnType<typeof setInterval> | undefined
onMounted(() => {
  timer = setInterval(() => {
    if (document.visibilityState === 'visible') void load()
  }, 60_000)
})
onBeforeUnmount(() => clearInterval(timer))

// 等着的按轮牌顺序在前，其后是在做的、休息的、盖牌的；没到岗的不列。
const order: Record<Turn['status'], number> = { waiting: 0, serving: 1, resting: 2, covered: 3, off: 4 }
const turns = computed(() => [...(rotation.value?.entries ?? [])]
  .filter(turn => turn.status !== 'off')
  .sort((a, b) => order[a.status] - order[b.status] || a.position - b.position))

// 轮到谁取自轮牌视图的 next_staff_id；在岗状态还没读到（或读失败）时其余退回牌面本身的说法。
function status(turn: Turn): StaffStatus {
  const mine = turn.staff.id === props.staffId
  const floor = staffFloor.statusOf(turn.staff.id, { queueID: rotation.value?.queue.id, next: rotation.value?.next_staff_id ?? null })
  if (floor && mine && floor.text === '轮到') return { text: '轮到你', strong: true }
  const next = turn.staff.id === rotation.value?.next_staff_id
  if (!floor && next) return { text: mine ? '轮到你' : '轮到', strong: true }
  if (mine && turn.status === 'waiting' && (!floor || floor.text === '在等')) {
    return { text: `第 ${turns.value.filter(row => row.status === 'waiting').findIndex(row => row.staff.id === props.staffId) + 1} 位`, strong: false }
  }
  if (floor) return floor
  if (turn.status === 'waiting') return { text: '在等', strong: false }
  if (turn.status === 'serving') {
    const name = turn.serving_order_id ? props.serving?.[turn.serving_order_id] : undefined
    return { text: name ? `做${name}` : '服务中', strong: true }
  }
  if (turn.status === 'resting') return { text: turn.rest_until ? `休息到 ${clockTime(turn.rest_until)}` : '休息', strong: false }
  return { text: '盖牌', strong: false }
}
</script>

<template>
  <section v-if="rotation && turns.length" data-testid="home-floor" class="min-w-0">
    <header class="mb-2 flex items-baseline gap-2">
      <h2 class="text-base font-semibold">在岗</h2>
      <NuxtLink :to="`/rotation?queue=${rotation.queue.id}`" class="tap-area inline-flex items-center text-meta text-muted hover:text-default">轮牌顺序</NuxtLink>
    </header>
    <ul class="divide-y divide-default">
      <li
        v-for="turn in turns"
        :key="turn.staff.id"
        data-testid="floor-row"
        class="flex min-h-11 items-center gap-2 text-sm"
      >
        <span class="grid size-6 shrink-0 place-items-center rounded-full bg-tag-gray text-xs" aria-hidden="true">{{ turn.staff.name.slice(0, 1) }}</span>
        <span class="min-w-0 truncate" :class="turn.staff.id === props.staffId && 'font-semibold'">{{ turn.staff.name }}<template v-if="turn.staff.id === props.staffId">（我）</template></span>
        <span class="ms-auto shrink-0 tabular-nums"><StaffStatusLabel :status="status(turn)" /></span>
      </li>
    </ul>
  </section>
</template>
