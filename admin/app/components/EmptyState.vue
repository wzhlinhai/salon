<script setup lang="ts">
// 全站一种空状态（DESIGN.md 空状态）：靠左一句话说现在是什么情况，可选一句提示和能解决它的那个按钮。
// 在有内边距的框里由外面用 class 补左右边距（如 px-3）。出错时传 icon。
defineProps<{ title: string, hint?: string, icon?: string }>()
</script>

<template>
  <div class="flex flex-col items-start gap-1 py-2 text-sm" data-testid="empty-state">
    <UIcon v-if="icon" :name="icon" class="mb-1 size-5 text-dimmed" aria-hidden="true" />
    <p class="text-pretty" :class="!icon && 'text-muted'">{{ title }}</p>
    <p v-if="hint" class="text-meta text-pretty text-muted">{{ hint }}</p>
    <div v-if="$slots.default" class="mt-2 flex flex-wrap gap-2">
      <slot />
    </div>
  </div>
</template>
