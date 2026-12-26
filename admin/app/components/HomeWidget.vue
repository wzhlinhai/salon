<script setup lang="ts">
// 今天页的一块：标题在左，右边是切换、去整页的链接或一句状态。large 用在月度那几块。
defineProps<{ title: string, to?: string, linkLabel?: string, large?: boolean }>()
</script>

<template>
  <section class="min-w-0">
    <header class="flex min-h-7 flex-wrap items-baseline gap-x-4">
      <h2 class="font-semibold" :class="large ? 'text-section' : 'text-lead'">{{ title }}</h2>
      <NuxtLink v-if="to" :to="to" class="tap-area ms-auto text-meta text-dimmed hover:text-default">{{ linkLabel }}</NuxtLink>
      <span v-else-if="$slots.aside" class="ms-auto text-meta text-dimmed tabular-nums"><slot name="aside" /></span>
    </header>
    <slot />
  </section>
</template>
