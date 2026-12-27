<script setup lang="ts">
// 长列表默认只列几条，点开看全部。不超过那几条时什么都不画。
defineProps<{ total: number, short: number, unit: string }>()
const all = defineModel<boolean>({ default: false })
</script>

<template>
  <button v-if="total > short" type="button" class="mt-1 flex h-10 items-center gap-1.5 text-sm text-muted hover:text-default" :aria-expanded="all" data-testid="show-all" @click="all = !all">
    {{ all ? '收起' : `展开全部 ${total} ${unit}` }}<UIcon name="i-lucide-chevron-down" class="size-4 transition-transform" :class="all && 'rotate-180'" aria-hidden="true" />
  </button>
</template>
