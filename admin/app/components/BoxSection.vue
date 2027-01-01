<script setup lang="ts">
// 页面上的一块（经营、顾客档案）：浅灰细边框，标题和切换单独一行，下面一道细线，再是内容。里面直接放 fact 行时，首尾两行不留多余的线和空。
defineProps<{ title: string }>()
</script>

<template>
  <section class="min-w-0 rounded-card border border-fill-hover">
    <header class="flex min-h-12 flex-wrap items-center gap-x-4 gap-y-1 border-b border-line px-5 py-1.5">
      <h2 class="text-base font-semibold">{{ title }}</h2>
      <div v-if="$slots.aside" class="ms-auto flex items-center gap-4 text-meta tabular-nums"><slot name="aside" /></div>
    </header>
    <div class="px-5 pt-4 pb-5 [&>.fact:first-child]:border-0 [&>.fact:first-child]:pt-0 [&>.fact:last-child]:pb-0"><slot /></div>
  </section>
</template>
