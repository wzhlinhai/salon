<script setup lang="ts">
import type { components } from '~/utils/api'

// AI 在对话里直接办了的一项低风险操作（工单 #644，ADR-0014）：一行「已改：…」，当天营业日内可撤回一次。
// 撤回走 undo_ai_action，按撤回人自己的权限；撤不了时后端给出原因（过了营业日、已撤过、之后又被用到）。
type ActionView = components['schemas']['ActionView']

const props = defineProps<{ action: ActionView }>()

const api = useApi()
const toast = useToast()
const current = ref<ActionView>(props.action)
watch(() => props.action, (value) => {
  current.value = value
})
const undoing = ref(false)

async function undo() {
  undoing.value = true
  try {
    const { data, error } = await api.POST('/api/ops/undo_ai_action', { body: { id: current.value.id } })
    if (error) {
      toast.add({ title: errorText(error), color: 'error' })
      return
    }
    current.value = data
    toast.add({ title: '已撤回', color: 'success' })
    notifyDataChanged(data.changes)
  } finally {
    undoing.value = false
  }
}
</script>

<template>
  <div class="flex items-center gap-2 text-sm" data-testid="ai-action" :data-undone="current.undone || undefined">
    <UIcon :name="current.undone ? 'i-lucide-undo-2' : 'i-lucide-circle-check'" class="size-4 shrink-0 text-muted" aria-hidden="true" />
    <span class="min-w-0 flex-1" :class="current.undone ? 'text-muted line-through' : 'text-highlighted'">{{ current.summary }}</span>
    <span v-if="current.undone" class="shrink-0 text-xs text-muted">已撤回</span>
    <UButton
      v-else-if="current.undoable"
      color="neutral"
      variant="ghost"
      size="xs"
      label="撤回"
      :loading="undoing"
      data-testid="ai-action-undo"
      @click="undo"
    />
  </div>
</template>
