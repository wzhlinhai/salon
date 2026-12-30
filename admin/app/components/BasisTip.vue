<script setup lang="ts">
// 统计口径：不铺在页面上，标题旁点图标看。
defineProps<{ text: string }>()
</script>

<template>
  <UPopover :content="{ align: 'start' }">
    <UButton color="neutral" variant="ghost" size="sm" icon="i-lucide-info" class="-my-1 text-muted" aria-label="统计口径" data-testid="page-basis" />
    <template #content>
      <p class="max-w-xs p-3 text-sm font-normal text-pretty" data-testid="page-basis-text">{{ text }}</p>
    </template>
  </UPopover>
</template>
