<script setup lang="ts">
// 员工页第一次加载时的占位：关键数字、带头像的名册，位置和高度照真内容。
</script>

<template>
  <div role="status" data-testid="list-skeleton">
    <FigureStrip role="presentation" />
    <div class="table-box mt-6" aria-hidden="true">
      <div class="h-9 bg-side" />
      <div class="animate-pulse px-5 motion-reduce:animate-none">
        <div v-for="i in 7" :key="i" class="flex h-19 items-center gap-3 border-t border-line first:border-0">
          <span class="size-13 rounded-photo bg-fill" />
          <span class="space-y-2"><span class="block h-4 w-16 rounded-md bg-fill" /><span class="block h-3 w-24 rounded-md bg-fill" /></span>
          <span class="ms-auto h-4 w-20 rounded-md bg-fill" />
        </div>
      </div>
    </div>
    <span class="sr-only">加载中</span>
  </div>
</template>
