<script setup lang="ts">
// 顾客详情第一次加载时的占位：大名字、过敏那一行、左右两栏，位置和高度照真内容，读到了原地换掉。
// 从名册点进来时名字已经知道（named），就不占名字那一行。
defineProps<{ named?: boolean }>()
</script>

<template>
  <div role="status" data-testid="list-skeleton">
    <div class="animate-pulse motion-reduce:animate-none" aria-hidden="true">
      <div v-if="!named" class="flex h-12 items-center gap-3"><span class="h-9 w-36 rounded-md bg-fill" /><span class="h-4 w-28 rounded-md bg-fill" /></div>
      <div class="mt-3 flex h-8 items-center"><span class="h-4 w-60 rounded-md bg-fill" /></div>
      <div class="mt-8 grid gap-x-18 gap-y-12 md:grid-cols-[minmax(0,1.2fr)_minmax(0,1fr)] max-xl:gap-x-10">
        <div class="space-y-12">
          <div class="ruled">
            <div class="h-5 w-20 rounded-md bg-fill" />
            <div class="mt-5 h-7.5 w-3/5 rounded-md bg-fill" />
            <div class="mt-4 h-4 w-4/5 rounded-md bg-fill" />
          </div>
          <div class="ruled">
            <div class="mb-3 h-5 w-24 rounded-md bg-fill" />
            <div v-for="i in 4" :key="i" class="flex h-8 items-center gap-6"><span class="h-4 w-8 rounded-md bg-fill" /><span class="h-4 rounded-md bg-fill" :style="{ width: `${52 - i * 8}%` }" /></div>
          </div>
        </div>
        <div class="space-y-12">
          <div class="ruled">
            <div class="h-5 w-16 rounded-md bg-fill" />
            <div class="mt-3 h-10 w-32 rounded-md bg-fill" />
            <div class="mt-3 h-4 w-40 rounded-md bg-fill" />
          </div>
          <div class="ruled">
            <div class="h-5 w-32 rounded-md bg-fill" />
            <div class="mt-4 flex h-38 items-end gap-1.5"><i v-for="(height, i) in [44, 62, 38, 70, 52, 58]" :key="i" class="flex-1 rounded-tick bg-fill" :style="{ height: `${height}%` }" /></div>
          </div>
        </div>
      </div>
    </div>
    <span class="sr-only">加载中</span>
  </div>
</template>
