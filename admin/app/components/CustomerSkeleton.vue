<script setup lang="ts">
// 顾客详情第一次加载时的占位：大名字、过敏那一行、关键数字、左右两列框，位置和高度照真内容，读到了原地换掉。
// 从名册点进来时名字已经知道（named），就不占名字那一行。
defineProps<{ named?: boolean }>()
const COLUMNS = [
  [{ title: '上次到店', rows: 1 }, { title: '历史到店', rows: 8 }],
  [{ title: '偏好与禁忌', rows: 1 }, { title: '卡项', rows: 2 }]
]
</script>

<template>
  <div role="status" data-testid="list-skeleton">
    <div class="animate-pulse motion-reduce:animate-none" aria-hidden="true">
      <div v-if="!named" class="flex items-center gap-3 text-name">&#8203;<span class="h-9 w-36 rounded-md bg-fill" /><span class="h-4 w-28 rounded-md bg-fill" /></div>
      <div class="mt-3 flex h-8 items-center"><span class="h-4 w-60 rounded-md bg-fill" /></div>
    </div>
    <FigureStrip class="mt-6" role="presentation" />
    <div class="mt-6 grid items-start gap-6 md:grid-cols-[minmax(0,1.3fr)_minmax(0,1fr)]" aria-hidden="true">
      <div v-for="(column, c) in COLUMNS" :key="c" class="space-y-6">
        <BoxSection v-for="box in column" :key="box.title" :title="box.title">
          <div class="animate-pulse space-y-4 py-1.5 motion-reduce:animate-none">
            <div v-for="i in box.rows" :key="i" class="flex items-center gap-4"><span class="h-4 w-2/5 rounded-md bg-fill" /><span class="ms-auto h-4 w-16 rounded-md bg-fill" /></div>
          </div>
        </BoxSection>
      </div>
    </div>
    <span class="sr-only">加载中</span>
  </div>
</template>
