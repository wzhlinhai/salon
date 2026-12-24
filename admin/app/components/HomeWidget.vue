<script setup lang="ts">
// 清单里每一块的外形：16 号标题，数量跟在后面，去整页的链接靠右带箭头；没有链接时右边可以写一句状态（aside）。
defineProps<{ title: string, count?: number, to?: string, linkLabel?: string }>()
</script>

<template>
  <section class="min-w-0">
    <header class="mb-2 flex items-baseline gap-2">
      <h2 class="text-base font-semibold">{{ title }}</h2>
      <span v-if="count" class="text-meta text-dimmed tabular-nums">{{ count }}</span>
      <NuxtLink v-if="to" :to="to" class="tap-area relative z-1 ms-auto inline-flex items-center text-meta text-muted hover:text-default">
        {{ linkLabel }}<UIcon name="i-lucide-chevron-right" class="size-4" aria-hidden="true" />
      </NuxtLink>
      <span v-else-if="$slots.aside" class="ms-auto text-meta text-dimmed tabular-nums">
        <slot name="aside" />
      </span>
    </header>
    <slot />
  </section>
</template>
