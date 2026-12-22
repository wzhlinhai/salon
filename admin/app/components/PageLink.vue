<script setup lang="ts">
// 子页面链接（DESIGN.md 简报）：一行一个、不包框——名称（不放图标、不加下划线，店主 2026-11-26 定）、右边一个关键数与轻箭头，下面一句灰字，不截断。
defineProps<{ to: string, label: string, description?: string, figure?: string }>()
</script>

<template>
  <NuxtLink :to="to" class="group tap-area flex items-center gap-2 rounded-md py-2 transition-colors hover:bg-hover sm:-mx-2 sm:px-2">
    <span class="flex min-w-0 flex-1 flex-col gap-0.5">
      <span class="flex items-baseline gap-2">
        <span class="shrink-0 font-medium">{{ label }}</span>
        <span v-if="figure" class="ms-auto shrink-0 text-sm tabular-nums">{{ figure }}</span>
      </span>
      <span v-if="description" class="text-meta text-pretty text-muted">{{ description }}</span>
    </span>
    <UIcon name="i-lucide-chevron-right" class="size-4 shrink-0 text-dimmed transition-transform group-hover:translate-x-0.5" aria-hidden="true" />
  </NuxtLink>
</template>
