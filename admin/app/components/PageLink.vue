<script setup lang="ts">
// 子页面链接（DESIGN.md 报表页）：一行一个，名称在左，关键数在右。
defineProps<{ to: string, label: string, figure?: string }>()
</script>

<template>
  <NuxtLink :to="to" class="-mx-3 flex items-baseline gap-4 rounded-md px-3 py-2.5 text-base transition-colors hover:bg-row-hover">
    <span class="shrink-0 font-medium">{{ label }}</span>
    <span v-if="figure" class="ms-auto min-w-0 truncate text-muted tabular-nums">{{ figure }}</span>
  </NuxtLink>
</template>
