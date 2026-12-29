<script setup lang="ts">
// 今天页的一块：标题在左，右边是切换、去整页的胶囊或一句状态。
defineProps<{ title: string, to?: string, linkLabel?: string }>()
</script>

<template>
  <section class="ruled min-w-0">
    <header class="flex min-h-7 flex-wrap items-baseline gap-x-4">
      <h2 class="text-lead font-semibold">{{ title }}</h2>
      <UButton v-if="to" :to="to" size="sm" color="neutral" variant="ghost" class="ms-auto">{{ linkLabel }}</UButton>
      <span v-else-if="$slots.aside" class="ms-auto text-meta text-dimmed tabular-nums"><slot name="aside" /></span>
    </header>
    <slot />
  </section>
</template>
