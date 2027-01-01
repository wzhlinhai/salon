<script setup lang="ts">
// 员工详情第一次加载时的占位：头像、大名字，选月份，关键数字，左右两列框，位置和高度照真内容，读到了原地换掉。
const COLUMNS = [
  [{ title: '工资', rows: 4 }, { title: '业绩明细', rows: 5 }],
  [{ title: '考勤', rows: 7 }, { title: '资料', rows: 5 }]
]
</script>

<template>
  <div role="status" data-testid="list-skeleton">
    <div class="animate-pulse motion-reduce:animate-none" aria-hidden="true">
      <div class="flex items-center gap-5">
        <span class="h-25 w-20 rounded-photo bg-fill" />
        <span><span class="block h-9 w-32 rounded-md bg-fill" /><span class="mt-3 block h-4 w-24 rounded-md bg-fill" /></span>
      </div>
      <div class="mt-6 h-8 w-40 rounded-md bg-fill" />
    </div>
    <FigureStrip class="mt-3" role="presentation" />
    <div class="mt-6 grid items-start gap-6 lg:grid-cols-[minmax(0,1.3fr)_minmax(0,1fr)]" aria-hidden="true">
      <div v-for="(column, c) in COLUMNS" :key="c" class="space-y-6">
        <BoxSection v-for="box in column" :key="box.title" :title="box.title">
          <div class="animate-pulse motion-reduce:animate-none">
            <div v-for="i in box.rows" :key="i" class="flex h-11 items-center justify-between"><span class="h-4 w-20 rounded-md bg-fill" /><span class="h-4 w-16 rounded-md bg-fill" /></div>
          </div>
        </BoxSection>
      </div>
    </div>
    <span class="sr-only">加载中</span>
  </div>
</template>
