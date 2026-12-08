<script setup lang="ts">
import type { components } from '~/utils/api'

// 顾客档案里就地记一次服务：配方、做成什么样、顾客觉得怎样。保存是整条替换，空着的那项就是不记。
type HistoryItem = components['schemas']['ServiceHistoryItem']
type Feedback = NonNullable<components['schemas']['RecordServiceInput']['feedback']>

const props = defineProps<{ item: HistoryItem }>()
const emit = defineEmits<{
  saved: [record: components['schemas']['ServiceRecord']]
  cancel: []
}>()

const api = useApi()
const toast = useToast()
const NONE = 'none'
const feedbackItems = [
  { label: '满意', value: 'satisfied' },
  { label: '一般', value: 'neutral' },
  { label: '不满意', value: 'unsatisfied' },
  { label: '不记', value: NONE }
]

const form = reactive({
  formula: props.item.record?.formula ?? '',
  result: props.item.record?.result ?? '',
  feedback: (props.item.record?.feedback ?? NONE) as Feedback | typeof NONE
})
const saving = ref(false)
const empty = computed(() => !form.formula.trim() && !form.result.trim() && form.feedback === NONE)

async function save() {
  if (saving.value || empty.value) return
  saving.value = true
  try {
    const { data, error } = await api.POST('/api/ops/record_service', {
      body: {
        order_id: props.item.order_id,
        order_item_id: props.item.order_item_id,
        formula: form.formula.trim() || undefined,
        result: form.result.trim() || undefined,
        feedback: form.feedback === NONE ? undefined : form.feedback
      }
    })
    if (!data) {
      toast.add({ title: errorText(error), color: 'error' })
      return
    }
    toast.add({ title: '已记下', color: 'success' })
    emit('saved', data)
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <form class="space-y-3 rounded-card bg-tag-gray px-3 py-3 text-sm" :data-record-form="item.order_item_id" @submit.prevent="save" @keydown.esc.stop="emit('cancel')">
    <p class="text-meta text-toned">{{ item.item.name }}</p>
    <UFormField label="配方">
      <UTextarea v-model="form.formula" autoresize :rows="2" :maxlength="500" autofocus class="w-full" placeholder="色号、比例、双氧、停留时间" />
    </UFormField>
    <UFormField label="做成什么样">
      <UTextarea v-model="form.result" autoresize :rows="1" :maxlength="500" class="w-full" />
    </UFormField>
    <UFormField label="顾客觉得">
      <URadioGroup v-model="form.feedback" :items="feedbackItems" orientation="horizontal" />
    </UFormField>
    <div class="flex items-center justify-end gap-2">
      <span v-if="empty" class="me-auto text-meta text-muted">三项至少填一项</span>
      <UButton size="sm" color="neutral" variant="ghost" @click="emit('cancel')">取消</UButton>
      <UButton type="submit" size="sm" :loading="saving" :disabled="empty">记下</UButton>
    </div>
  </form>
</template>
