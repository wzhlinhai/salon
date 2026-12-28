<script setup lang="ts">
// 设置右边那一块的标题行：标题和左边的「设置」同一行，操作靠右。
defineProps<{ title: string }>()
</script>

<template>
  <header class="mb-6 flex min-h-8 flex-wrap items-center gap-2">
    <h2 class="me-auto text-title font-semibold">{{ title }}</h2>
    <slot />
  </header>
</template>
