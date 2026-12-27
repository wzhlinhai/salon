<script setup lang="ts">
import type { components } from '~/utils/api'
import { roundTally } from '~/utils/rotationLog'

// 照片点开后的轮牌操作：常用的一两个直接列，其余在「更多」里原位展开；要选原因、时长、位置的，这一列换成选项，点一下就办。
// 轮到谁只认后端的 next_staff_id。排在几条队列里的人先选队列。
type Queue = components['schemas']['FloorQueue']
type Rotation = components['schemas']['Rotation']
type SkipReason = components['schemas']['SkipStaffInput']['reason']
const props = defineProps<{ staffId: string, name: string, queues: Queue[], orders: DayOrders }>()
const emit = defineEmits<{ done: [] }>()

const api = useApi()
const toast = useToast()
const { can } = useMe()
const action = useGuardedAction()
const { busy } = action
const day = useRotationDay(props.orders)
const root = useTemplateRef<HTMLElement>('root')

const queueId = ref((props.queues.find(q => q.next_staff_id === props.staffId) ?? props.queues[0])?.id ?? '')
const queue = computed(() => props.queues.find(q => q.id === queueId.value))
const status = computed(() => queue.value?.entries.find(turn => turn.staff_id === props.staffId)?.status ?? 'off')
const isNext = computed(() => queue.value?.next_staff_id === props.staffId)
watch(queueId, id => id && void day.load(id), { immediate: true })

const turn = computed(() => day.rotation.value?.entries.find(row => row.staff.id === props.staffId))
const facts = computed(() => [
  day.rotation.value && roundTally(day.rounds.value, props.staffId),
  turn.value?.half_pending && '已记半轮',
  turn.value?.serving_extra && `另有 ${turn.value.serving_extra} 位点客`
].filter(Boolean).join('，'))

async function act(call: (queueId: string) => Promise<{ data?: Rotation, error?: unknown }>, done: string) {
  const id = queueId.value
  if (!id || busy.value) return
  await action.post(() => call(id), () => {
    toast.add({ title: done, color: 'success' })
  })
  // 没办成多半是别处先动了牌，同样重读。
  emit('done')
}

type StaffTurnOp = '/api/ops/release_turn' | '/api/ops/join_rotation' | '/api/ops/leave_rotation' | '/api/ops/cover_turn' | '/api/ops/end_rest' | '/api/ops/uncover_turn'
const simple = (path: StaffTurnOp, done: string) => act(q => api.POST(path, { body: { queue_id: q, staff_id: props.staffId } }), done)

// 接散客派给后端认定的下一位，不带人名；照片是旧的时，提示写真正派到的那位。
async function assign() {
  const id = queueId.value
  if (!id || busy.value) return
  const before = new Set(queue.value?.entries.filter(row => row.status === 'serving').map(row => row.staff_id))
  await action.post(() => api.POST('/api/ops/assign_turn', { body: { queue_id: id } }), (data) => {
    const taken = data.entries.find(row => row.status === 'serving' && !before.has(row.staff.id))
    toast.add({ title: `轮到${taken?.staff.name ?? '下一位'}接客`, color: 'success' })
  })
  emit('done')
}

// —— 要再选一次的 ——
type Step = '' | 'skip' | 'rest' | 'move' | 'reason'
const step = ref<Step>('')
const more = ref(false)
const typing = ref(false)
const text = ref('')
const position = ref(0)
const SKIP_REASONS: SkipReason[] = ['迟到', '休息', '服务中', '顾客指定他人']
const MOVE_REASONS = ['顾客指定', '员工协商', '排序有误']
const REST_MINUTES = [15, 30, 60, 120]

async function go(next: Step) {
  step.value = next
  typing.value = false
  text.value = ''
  await nextTick()
  root.value?.querySelector<HTMLElement>('button')?.focus({ preventScroll: true })
}

const skip = (reason: SkipReason, note?: string) => act(q => api.POST('/api/ops/skip_staff', { body: { queue_id: q, staff_id: props.staffId, reason, note } }), `已跳过 ${props.name}`)
const rest = (minutes: number) => act(q => api.POST('/api/ops/rest_staff', { body: { queue_id: q, staff_id: props.staffId, minutes } }), `${props.name} 休息 ${minutes} 分钟，到时自动恢复等待`)

// 第几位只数在岗的人；提交的是后端位置，后端位置还包括未到岗的人。
const onDuty = computed(() => (day.rotation.value?.entries ?? []).filter(row => row.status !== 'off').toSorted((a, b) => a.position - b.position))
const places = computed(() => onDuty.value.map((row, i) => ({ label: `第 ${i + 1} 位`, name: row.staff.name, position: row.position, own: row.staff.id === props.staffId })).filter(row => !row.own))
const place = computed(() => onDuty.value.findIndex(row => row.position === position.value) + 1)
const move = (reason: string) => act(q => api.POST('/api/ops/drag_turn', { body: { queue_id: q, staff_id: props.staffId, to_position: position.value, reason } }), `${props.name} 已移到第 ${place.value} 位`)

function submitText() {
  const value = text.value.trim()
  if (!value) return
  if (step.value === 'skip') void skip('其他', value)
  else void move(value)
}

async function startTyping() {
  typing.value = true
  await nextTick()
  root.value?.querySelector<HTMLElement>('input')?.focus({ preventScroll: true })
}

interface Act { key: string, label: string, run: () => void }
const designate = () => act(q => api.POST('/api/ops/assign_turn', { body: { queue_id: q, staff_id: props.staffId, designated: true } }), `${props.name} 接点客`)
const main = computed<Act[]>(() => {
  switch (status.value) {
    case 'off': return [{ key: 'join', label: '到岗', run: () => simple('/api/ops/join_rotation', `${props.name} 已到岗`) }]
    case 'resting': return [{ key: 'end-rest', label: '结束休息', run: () => simple('/api/ops/end_rest', `${props.name} 已结束休息`) }]
    case 'covered': return [{ key: 'uncover', label: '取消盖牌', run: () => simple('/api/ops/uncover_turn', `${props.name} 已取消盖牌`) }]
    case 'serving': return [{ key: 'designate', label: '加接点客', run: designate }]
    default: return [
      ...(isNext.value ? [{ key: 'assign', label: '接散客', run: assign }] : []),
      { key: 'designate', label: '接点客', run: designate }
    ]
  }
})
const rare = computed<Act[]>(() => {
  const leave = { key: 'leave', label: '离岗', run: () => simple('/api/ops/leave_rotation', `${props.name} 已离岗，位置保留至当日营业结束`) }
  switch (status.value) {
    case 'waiting': return [
      { key: 'skip', label: '跳过', run: () => void go('skip') },
      { key: 'rest', label: '临时休息', run: () => void go('rest') },
      { key: 'cover', label: '盖牌', run: () => simple('/api/ops/cover_turn', `${props.name} 已盖牌`) },
      ...(places.value.length ? [{ key: 'move', label: '调整顺序', run: () => void go('move') }] : []),
      leave
    ]
    // 撤销的是整段服务：穿插的点客一起撤掉。
    case 'serving': return [{ key: 'release', label: '撤销接客', run: () => simple('/api/ops/release_turn', turn.value?.serving_extra ? `已撤销 ${props.name} 本次服务（含另 ${turn.value.serving_extra} 位点客），不计轮次` : `已撤销 ${props.name} 本次接客，不计轮次`) }]
    case 'off': return []
    default: return [leave]
  }
})
const stepTitle = computed(() => ({ '': '', 'skip': '跳过原因', 'rest': '休息时长', 'move': '调整到', 'reason': `调到第 ${place.value} 位的原因` })[step.value])
</script>

<template>
  <div ref="root" class="grid" data-testid="staff-turn" :data-status="status" :data-next="isNext || undefined">
    <p v-if="facts" class="px-1.5 pb-1.5" data-testid="staff-tally">{{ facts }}</p>
    <ViewTabs v-if="queues.length > 1 && !step" v-model="queueId" class="px-1.5" :items="queues.map(q => ({ key: q.id, label: q.name }))" label="轮牌队列" />

    <template v-if="can('queue.operate')">
      <template v-if="!step">
        <button v-for="item in main" :key="item.key" type="button" class="act" :disabled="busy" :data-act="item.key" @click="item.run">{{ item.label }}</button>
        <button v-if="rare.length" type="button" class="act fold" :aria-expanded="more" data-act="more" @click="more = !more">{{ more ? '收起' : '更多' }}<UIcon name="i-lucide-chevron-down" class="size-4 shrink-0 transition-transform motion-reduce:transition-none" :class="more && 'rotate-180'" aria-hidden="true" /></button>
        <template v-if="more">
          <button v-for="item in rare" :key="item.key" type="button" class="act" :disabled="busy" :data-act="item.key" @click="item.run">{{ item.label }}</button>
        </template>
      </template>

      <template v-else>
        <button type="button" class="act fold" data-act="back" @click="go(step === 'reason' ? 'move' : '')">{{ stepTitle }}<span>返回</span></button>
        <template v-if="step === 'skip'">
          <button v-for="reason in SKIP_REASONS" :key="reason" type="button" class="act" :disabled="busy" @click="skip(reason)">{{ reason }}</button>
        </template>
        <template v-else-if="step === 'rest'">
          <button v-for="minutes in REST_MINUTES" :key="minutes" type="button" class="act" :disabled="busy" @click="rest(minutes)">{{ minutes }} 分钟</button>
        </template>
        <template v-else-if="step === 'move'">
          <button v-for="row in places" :key="row.position" type="button" class="act" @click="position = row.position; go('reason')">{{ row.label }}<span class="min-w-0 truncate text-meta text-muted">现为 {{ row.name }}</span></button>
        </template>
        <template v-else>
          <button v-for="reason in MOVE_REASONS" :key="reason" type="button" class="act" :disabled="busy" @click="move(reason)">{{ reason }}</button>
        </template>
        <template v-if="step === 'skip' || step === 'reason'">
          <button v-if="!typing" type="button" class="act" @click="startTyping">其他</button>
          <form v-else class="mt-1 flex gap-2 px-1.5" @submit.prevent="submitText">
            <UInput v-model="text" size="sm" maxlength="100" placeholder="填写原因" aria-label="原因" class="min-w-0 flex-1" :ui="{ base: 'bg-page' }" :disabled="busy" />
            <UButton type="submit" size="sm" color="neutral" variant="ghost" class="bg-page" :loading="busy" :disabled="!text.trim()">确定</UButton>
          </form>
        </template>
      </template>
    </template>
  </div>
</template>
