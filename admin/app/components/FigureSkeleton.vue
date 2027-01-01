<script setup lang="ts">
// 「大数字、一句说明、图或几行」这种区块第一次加载时的占位：位置和高度照真内容，数到了原地换掉，下面不跳。bare：没有大数字，直接是图或几行。
withDefaults(defineProps<{ chart?: boolean, rows?: number, large?: boolean, bare?: boolean }>(), { rows: 4 })
const BARS = [52, 34, 70, 26, 48, 60, 88, 40, 36, 42, 55, 33, 24, 30, 38, 45, 58, 34, 36, 40, 62, 38, 54, 30, 46, 50, 42]
</script>

<template>
  <div role="status" data-testid="list-skeleton">
    <div class="animate-pulse motion-reduce:animate-none" aria-hidden="true">
      <div v-if="!bare" class="mt-2 w-52 max-w-full rounded-md bg-fill" :class="large ? 'h-16' : 'h-7.5'" />
      <div v-if="!bare || chart" class="h-4 w-40 max-w-full rounded-md bg-fill" :class="bare ? 'my-1' : 'mt-2.5'" />
      <div v-if="chart" class="mt-5 flex h-72 items-end gap-1.5 pr-10 pb-6">
        <i v-for="(height, i) in BARS" :key="i" class="flex-1 rounded-tick bg-fill" :style="{ height: `${height}%` }" />
      </div>
      <div v-if="rows" class="space-y-5" :class="bare ? 'mt-2' : 'mt-6'">
        <div v-for="i in rows" :key="i" class="flex items-center gap-5"><span class="h-4 w-20 rounded-md bg-fill" /><span class="h-2.5 rounded-tick bg-fill" :style="{ width: `${Math.max(12, 62 - i * 9)}%` }" /><span class="ms-auto h-4 w-16 rounded-md bg-fill" /></div>
      </div>
    </div>
    <span class="sr-only">加载中</span>
  </div>
</template>
