<script setup lang="ts">
// 员工详情第一次加载时的占位：头像、大名字、左边工资、右边考勤月历，位置和高度照真内容。
</script>

<template>
  <div role="status" data-testid="list-skeleton">
    <div class="animate-pulse motion-reduce:animate-none" aria-hidden="true">
      <div class="flex items-center gap-5">
        <span class="h-25 w-20 rounded-photo bg-fill" />
        <span><span class="block h-9 w-32 rounded-md bg-fill" /><span class="mt-3 block h-4 w-24 rounded-md bg-fill" /></span>
      </div>
      <div class="home-two mt-11 items-start">
        <div>
          <div class="h-5 w-24 rounded-md bg-fill" />
          <div class="mt-3 h-11 w-56 max-w-full rounded-md bg-fill" />
          <div class="mt-6">
            <div v-for="i in 4" :key="i" class="flex h-11 items-center justify-between border-b border-line"><span class="h-4 w-20 rounded-md bg-fill" /><span class="h-4 w-16 rounded-md bg-fill" /></div>
          </div>
        </div>
        <div>
          <div class="h-5 w-16 rounded-md bg-fill" />
          <div class="mt-3 h-4 w-16 rounded-md bg-fill" />
          <div class="mt-6 grid grid-cols-7 justify-items-center gap-y-10"><span v-for="i in 35" :key="i" class="h-4 w-5 rounded-md bg-fill" /></div>
        </div>
      </div>
    </div>
    <span class="sr-only">加载中</span>
  </div>
</template>
