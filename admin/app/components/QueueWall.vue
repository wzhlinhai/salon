<script setup lang="ts">
// 预约页下方的轮牌：一行写完轮到谁、后面是谁。各人在忙什么、超没超时上面的表里有，这里不再写一遍。
// 轮到谁只认后端的 next_staff_id。跳过、休息、调顺序在「今天」点员工照片。
import type { components } from '~/utils/api'

const props = defineProps<{ floor: components['schemas']['StaffFloor'] | null }>()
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

const turns = computed(() => {
  const list = (queue.value?.entries ?? []).filter(turn => turn.status !== 'off' && names.value.has(turn.staff_id))
  const next = queue.value?.next_staff_id
  return [...list.filter(turn => turn.staff_id === next), ...list.filter(turn => turn.staff_id !== next)].map(turn => ({
    id: turn.staff_id,
    name: names.value.get(turn.staff_id)!,
    next: turn.staff_id === next,
    // 休息、盖牌的占着位置，这会儿不接。
    pause: turn.status === 'resting' ? turn.rest_until ? `休息至 ${storeTime(turn.rest_until)}` : '休息' : turn.status === 'covered' ? '盖牌' : ''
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
    <ol class="mt-3 flex flex-wrap items-baseline gap-x-6 gap-y-2 text-base">
      <li v-for="(turn, i) in turns" :key="turn.id" class="tabular-nums" :class="turn.pause && 'text-dimmed'">
        <span class="me-1.5 text-meta" :class="turn.next ? 'text-default' : 'text-dimmed'">{{ turn.next ? '轮到' : i + 1 }}</span><span :class="turn.next && 'font-semibold'">{{ turn.name }}</span><span v-if="turn.pause" class="ms-1.5 text-meta">{{ turn.pause }}</span>
      </li>
    </ol>
    <p v-if="absent.length" class="mt-2 text-meta text-dimmed">{{ absent.slice(0, 6).join('、') }}{{ absent.length > 6 ? `等 ${absent.length} 位` : '' }}未到岗，不在队列。</p>
  </section>
</template>
