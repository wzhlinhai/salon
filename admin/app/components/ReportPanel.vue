<script setup lang="ts">
// 经营页的一块：浅灰细边框，标题和切换单独一行，下面一道细线，再是内容。
defineProps<{ title: string }>()
</script>

<template>
  <section class="min-w-0 rounded-card border border-fill-hover">
    <header class="flex min-h-12 flex-wrap items-center gap-x-4 gap-y-1 border-b border-line px-5 py-1.5">
      <h2 class="text-base font-semibold">{{ title }}</h2>
      <div v-if="$slots.aside" class="ms-auto flex items-center gap-4 text-meta tabular-nums"><slot name="aside" /></div>
    </header>
    <div class="px-5 pt-4 pb-5"><slot /></div>
  </section>
</template>
