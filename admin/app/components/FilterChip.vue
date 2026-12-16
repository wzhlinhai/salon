<script setup lang="ts">
// 可清除的筛选/排序小签（DESIGN.md 顾客名册）。
defineProps<{ label: string, value: string, clearLabel: string }>()
defineEmits<{ clear: [] }>()
</script>

<template>
  <span class="inline-flex min-h-7 items-center gap-1 rounded-md bg-selected ps-2 text-sm">
    <span class="text-muted">{{ label }}</span>{{ value }}
    <button type="button" class="grid size-6 place-items-center rounded-md text-muted hover:text-default" :aria-label="clearLabel" @click="$emit('clear')">
      <UIcon name="i-lucide-x" class="size-3.5" aria-hidden="true" />
    </button>
  </span>
</template>
