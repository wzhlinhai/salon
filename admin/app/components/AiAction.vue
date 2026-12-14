<script setup lang="ts">
import type { components } from '~/utils/api'

// 只为服务端实际返回的执行记录出回执。撤回条件由后端判断，不根据 AI 的回话或本机时间推测。
const props = defineProps<{ action: components['schemas']['ActionView'] }>()
const { undoAction, undoingActions } = useAiChat()
const summary = computed(() => props.action.summary.replace(/^已改：/, ''))
</script>

<template>
  <div class="flex items-center gap-2 text-sm" data-testid="ai-action" :data-undone="action.undone || undefined">
    <span class="tag shrink-0 bg-tag-gray" :class="action.undone ? 'text-toned' : 'text-default'">{{ action.undone ? '已撤回' : '已执行' }}</span>
    <span class="min-w-0 flex-1 wrap-anywhere" :class="action.undone ? 'text-muted line-through' : 'text-highlighted'">{{ summary }}</span>
    <UButton
      v-if="!action.undone && action.undoable"
      class="shrink-0"
      color="neutral"
      variant="ghost"
      size="xs"
      label="撤回更改"
      :loading="undoingActions.includes(action.id)"
      data-testid="ai-action-undo"
      @click="undoAction(action)"
    />
  </div>
</template>
