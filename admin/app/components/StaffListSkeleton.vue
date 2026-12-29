<script setup lang="ts">
// 员工页第一次加载时的占位：左边大数字、右边三行，下面是带头像的名册，位置和高度照真内容。
</script>

<template>
  <div role="status" data-testid="list-skeleton">
    <div class="animate-pulse motion-reduce:animate-none" aria-hidden="true">
      <div class="home-two items-start pt-2">
        <div class="ruled">
          <div class="h-5 w-24 rounded-md bg-fill" />
          <div class="mt-3 h-15 w-68 max-w-full rounded-md bg-fill" />
          <div class="mt-3 h-4 w-32 rounded-md bg-fill" />
        </div>
        <div class="ruled">
          <div v-for="i in 3" :key="i" class="flex h-11 items-center justify-between border-b border-line last:border-0"><span class="h-4 w-20 rounded-md bg-fill" /><span class="h-4 w-14 rounded-md bg-fill" /></div>
        </div>
      </div>
      <div class="mt-12 pt-8">
        <div v-for="i in 7" :key="i" class="flex h-19 items-center gap-3 border-t border-line">
          <span class="size-13 rounded-photo bg-fill" />
          <span class="space-y-2"><span class="block h-4 w-16 rounded-md bg-fill" /><span class="block h-3 w-24 rounded-md bg-fill" /></span>
          <span class="ms-auto h-4 w-20 rounded-md bg-fill" />
        </div>
      </div>
    </div>
    <span class="sr-only">加载中</span>
  </div>
</template>
