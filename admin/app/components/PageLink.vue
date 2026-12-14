<script setup lang="ts">
// 子页面链接（DESIGN.md 简报）：照 Notion 页内的子页面，一行一个、不包框——名称（不放图标、不加下划线，店主 2026-11-26 定）、一句灰字，右边一个关键数与轻箭头；窄屏说明自然换行不截断。
defineProps<{ to: string, label: string, description?: string, figure?: string }>()
</script>

<template>
  <NuxtLink :to="to" class="group tap-area flex items-center gap-2 rounded-md py-2 transition-colors hover:bg-hover sm:-mx-2 sm:px-2">
    <span class="flex min-w-0 flex-1 flex-col gap-0.5 sm:flex-row sm:items-baseline sm:gap-2">
      <span class="flex items-baseline gap-2 sm:contents">
        <span class="shrink-0 font-medium">{{ label }}</span>
        <span v-if="figure" class="ms-auto shrink-0 text-meta text-muted tabular-nums sm:order-3 sm:ps-3 sm:text-sm">{{ figure }}</span>
      </span>
      <span v-if="description" class="text-meta text-pretty text-muted sm:order-2 sm:min-w-0 sm:flex-1 sm:truncate">{{ description }}</span>
    </span>
    <UIcon name="i-lucide-chevron-right" class="size-4 shrink-0 text-dimmed transition-transform group-hover:translate-x-0.5" aria-hidden="true" />
  </NuxtLink>
</template>
