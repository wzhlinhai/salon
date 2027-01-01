<script setup lang="ts">
// 页面顶上的一条关键数字，一般四格，没权限看的少几格：浅灰底、细线隔开，每格一个数、一句对比或补充。没传 items 就是还在读，占位和真内容一样高。
export interface StripItem { key: string, label: string, money?: string, text?: string, unit?: string, note?: string, to?: string }
const NuxtLink = resolveComponent('NuxtLink')
defineProps<{ items?: StripItem[] }>()
</script>

<template>
  <dl :style="{ '--rest': (items?.length ?? 4) - 1 }" class="strip grid grid-cols-2 overflow-hidden rounded-card bg-side tabular-nums" :role="items ? undefined : 'status'">
    <template v-if="items">
      <div v-for="item in items" :key="item.key" class="min-w-0 px-5 py-4">
        <dt class="text-sm text-muted">{{ item.label }}</dt>
        <dd class="mt-1 truncate text-sum font-semibold tracking-tight" :class="!item.money && !item.text && 'text-dimmed'" :data-figure="item.key"><component :is="item.to ? NuxtLink : 'span'" v-if="item.money" :to="item.to" :class="item.to && 'block'"><MoneyText :value="item.money" /></component><span v-else-if="!item.text" class="text-unit font-normal">—</span><template v-else>{{ item.text }}<small v-if="item.unit" class="ms-1 text-unit font-medium tracking-normal">{{ item.unit }}</small></template></dd>
        <dd class="mt-1 min-h-5 text-meta text-muted" :data-testid="`${item.key}-note`">{{ item.note }}</dd>
      </div>
    </template>
    <template v-else>
      <div v-for="i in 4" :key="i" class="animate-pulse px-5 py-4 motion-reduce:animate-none" aria-hidden="true">
        <div class="h-5 w-16 rounded-md bg-fill-hover" />
        <div class="my-1 flex items-center text-sum"><i class="h-8 w-32 max-w-full rounded-md bg-fill-hover" />&#8203;</div>
        <div class="h-5 w-28 max-w-full rounded-md bg-fill-hover" />
      </div>
    </template>
  </dl>
</template>

<style scoped>
/* 格子之间的细线：四格一排时只有竖线，两格一排时中间再加一道横线。 */
.strip > div { box-shadow: -1px 0 0 var(--color-fill-hover), 0 -1px 0 var(--color-fill-hover); }
@media (width >= 60rem) { .strip { grid-template-columns: minmax(0, 1.25fr) repeat(var(--rest), minmax(0, 1fr)); } }
</style>
