<script setup lang="ts">
// 预约页下方的轮牌：轮到的人大图，其余按牌序排开。轮到谁只认后端的 next_staff_id。跳过、休息、调顺序在「今天」点员工照片。
import type { components } from '~/utils/api'

const props = defineProps<{ floor: components['schemas']['StaffFloor'] | null, statusOf: ReturnType<typeof useStaffFloor>['statusOf'] }>()
const emit = defineEmits<{ changed: [] }>()
const { can } = useMe()
const api = useApi()
const toast = useToast()
const action = useGuardedAction()
const { busy } = action

const names = computed(() => new Map((props.floor?.staff ?? []).map(row => [row.staff.id, row.staff.name])))
const queues = computed(() => (props.floor?.queues ?? []).filter(queue => queue.entries.length))
const queueId = ref('')
const queue = computed(() => queues.value.find(item => item.id === queueId.value) ?? queues.value[0])

// 照片下面只有一行宽：正在服务的不写顾客名，写到几点。
const brief = (text: string) => text.startsWith('服务中·') ? `服务中，${text.split('·').at(-1)}` : text

const turns = computed(() => {
  const list = (queue.value?.entries ?? []).filter(turn => turn.status !== 'off' && names.value.has(turn.staff_id))
  const next = queue.value?.next_staff_id
  return [...list.filter(turn => turn.staff_id === next), ...list.filter(turn => turn.staff_id !== next)].map(turn => ({
    id: turn.staff_id,
    name: names.value.get(turn.staff_id)!,
    next: turn.staff_id === next,
    off: turn.status === 'resting' || turn.status === 'covered',
    line: turn.status === 'resting'
      ? turn.rest_until ? `休息至 ${storeTime(turn.rest_until)}` : '休息'
      : turn.status === 'covered' ? '盖牌' : brief(props.statusOf(turn.staff_id, { queueID: queue.value!.id, next: null })?.text ?? (turn.status === 'serving' ? '服务中' : '等待中'))
  }))
})
const next = computed(() => turns.value.find(turn => turn.next))
const absent = computed(() => (queue.value?.entries ?? []).filter(turn => turn.status === 'off' && names.value.has(turn.staff_id)).map(turn => names.value.get(turn.staff_id)!))

async function assign() {
  const id = queue.value?.id
  const name = next.value?.name
  if (!id || busy.value) return
  await action.post(() => api.POST('/api/ops/assign_turn', { body: { queue_id: id } }), () => {
    toast.add({ title: `轮到${name}接客`, color: 'success' })
  })
  emit('changed')
}
</script>

<template>
  <section v-if="turns.length || absent.length" data-testid="booking-queue">
    <header class="flex flex-wrap items-center gap-x-4 gap-y-2">
      <h2 class="text-section font-semibold">轮牌</h2>
      <ViewTabs v-if="queues.length > 1" :model-value="queue!.id" :items="queues.map(item => ({ key: item.id, label: item.name }))" label="轮牌队列" @update:model-value="queueId = $event" />
      <div class="ms-auto flex gap-2">
        <UButton v-if="next && can('queue.operate')" size="sm" color="neutral" variant="ghost" :loading="busy" @click="assign">{{ next.name }}接散客</UButton>
        <UButton v-if="can('queue.operate')" to="/" size="sm" color="neutral" variant="ghost">调整轮牌</UButton>
      </div>
    </header>
    <ol class="queue mt-5" :class="next && 'has-next'" :style="{ '--n': Math.max(5, Math.min(8, turns.length - 1)) }">
      <li v-for="(turn, i) in turns" :key="turn.id" class="min-w-0">
        <span class="relative mb-2.5 block aspect-4/5 overflow-hidden rounded-photo">
          <StaffFace :name="turn.name" class="size-full text-item" :class="turn.off && 'opacity-60'" />
          <b class="absolute bottom-2.5 left-2.5 text-base font-semibold tabular-nums">{{ turn.next ? '轮到' : i + 1 }}</b>
        </span>
        <strong class="block truncate text-sm font-medium" :title="turn.name">{{ turn.name }}</strong>
        <span class="block truncate text-meta text-dimmed tabular-nums">{{ turn.line }}</span>
      </li>
    </ol>
    <p v-if="absent.length" class="mt-4 text-meta text-dimmed">{{ absent.slice(0, 6).join('、') }}{{ absent.length > 6 ? `等 ${absent.length} 位` : '' }}未到岗，不在队列。</p>
  </section>
</template>

<style scoped>
.queue { display: grid; grid-template-columns: repeat(auto-fill, minmax(112px, 1fr)); gap: 24px 18px; align-items: end; }
.has-next li:first-child { grid-column: span 2; }
@media (width >= 40rem) {
  .queue { grid-template-columns: repeat(8, minmax(0, 1fr)); }
  .has-next:not(:has(li:nth-child(10))) { grid-template-columns: 1.6fr repeat(var(--n), minmax(0, 1fr)); }
  .has-next:not(:has(li:nth-child(10))) li:first-child { grid-column: auto; }
}
</style>
