<script setup lang="ts">
import type { AppointmentSlots, FillCard, OrderSlots } from '~/utils/fillCard'

// AI 开单、约人、改约时后端认不准的地方（重名顾客、几个像的项目或员工、新顾客不知男女、顾客有几个预约）画成一张点选卡片（工单 #615）：
// 每个要选的槽位一行问句，下面列候选；每行都选好就提交（submit_fill），起好的草稿挂到这条回答下面，卡片收成一行。
// 点完项目没说谁做时卡片接着列这个岗位的人；点完还缺别的、或约的员工那段时间被占时，卡片显示那句问话，员工在对话里接着说。
const props = defineProps<{ card: FillCard, messageId: string }>()

const api = useApi()
const toast = useToast()
const { reload } = useAiChat()
const { load: loadDrafts } = useDrafts()

const state = computed(() => fillCardState(props.card))
// 每个槽位选中的候选编号；全部选了就提交。
const picked = ref<Record<string, string>>({})
const submitting = ref(false)

watch(() => props.card, () => {
  picked.value = {}
})

// 把每行选中的编号填回槽位：开单卡片交 slots，预约卡片交 booking；路径对不上就不提交。
function orderBody(): { slots: OrderSlots } | null {
  let slots: OrderSlots | null = props.card.slots
  for (const field of props.card.fields) {
    slots = slots && applyChoice(slots, field.path, picked.value[field.path]!)
  }
  return slots && { slots }
}

function bookingBody(): { booking: AppointmentSlots } | null {
  let booking: AppointmentSlots | null = props.card.booking ?? null
  for (const field of props.card.fields) {
    booking = booking && applyBookingChoice(booking, field.path, picked.value[field.path]!)
  }
  return booking && { booking }
}

async function choose(path: string, id: string) {
  if (submitting.value) return
  picked.value = { ...picked.value, [path]: id }
  if (props.card.fields.some(field => !picked.value[field.path])) return
  const chosen = props.card.op === 'fill_appointment' ? bookingBody() : orderBody()
  if (!chosen) return
  submitting.value = true
  try {
    const { data, error } = await api.POST('/api/ops/submit_fill', {
      body: { op: props.card.op, ...chosen, message_id: props.messageId, tool_call_id: props.card.tool_call_id ?? '' }
    })
    if (!data) {
      toast.add({ title: errorText(error), color: 'error' })
      picked.value = {}
      // 可能别处已经选过这张卡片（409），取一次记录换成卡片现在的样子。
      void reload()
      return
    }
    if (data.status === 'drafted') void loadDrafts()
    await reload()
  } finally {
    submitting.value = false
  }
}
</script>

<template>
  <section class="box flex flex-col gap-3" data-testid="ai-choice-card" :data-state="state">
    <p v-if="state === 'drafted'" class="flex items-center gap-2 text-sm text-muted">
      <UIcon name="i-lucide-circle-check" class="size-4 shrink-0" aria-hidden="true" />
      已选好，草稿在下面
    </p>
    <p v-else-if="state === 'ask'" class="flex items-start gap-2 text-sm text-highlighted" data-testid="ai-choice-ask">
      <UIcon name="i-lucide-message-circle-question" class="mt-0.5 size-4 shrink-0 text-muted" aria-hidden="true" />
      <span class="text-pretty">{{ card.ask || '还缺一些信息' }}在下面接着说就行。</span>
    </p>
    <template v-else>
      <div v-for="field in card.fields" :key="field.path" class="space-y-2" data-testid="ai-choice-field" :data-path="field.path">
        <p class="text-sm font-medium text-highlighted">{{ fieldQuestion(field) }}</p>
        <div class="flex flex-wrap gap-2" role="group" :aria-label="fieldQuestion(field)">
          <UButton
            v-for="option in field.candidates"
            :key="option.id"
            color="neutral"
            :variant="picked[field.path] === option.id ? 'solid' : 'outline'"
            size="sm"
            :aria-pressed="picked[field.path] === option.id"
            :disabled="submitting"
            data-testid="ai-choice-option"
            @click="choose(field.path, option.id)"
          >
            <span>{{ option.label }}</span>
            <span v-if="option.hint" class="text-xs opacity-70">{{ option.hint }}</span>
          </UButton>
        </div>
        <p v-if="field.more" class="text-xs text-muted">像的不止这几个，没有要找的就在下面说得具体点。</p>
      </div>
      <p v-if="submitting" class="flex items-center gap-2 text-xs text-muted">
        <UIcon name="i-lucide-loader-circle" class="size-3.5 animate-spin" aria-hidden="true" />
        正在起草…
      </p>
    </template>
  </section>
</template>
