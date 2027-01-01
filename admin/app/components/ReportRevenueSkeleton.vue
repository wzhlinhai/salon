<script setup lang="ts">
// 营业那几块第一次加载时的占位：数字条、每日实收、收款方式、收着的明细表，位置和真内容一样。
</script>

<template>
  <div class="space-y-6">
    <ReportStrip />
    <div class="grid gap-6 min-[60rem]:grid-cols-[minmax(0,2fr)_minmax(0,1fr)]">
      <ReportPanel title="每日实收"><FigureSkeleton bare chart :rows="0" /></ReportPanel>
      <ReportPanel title="收款方式"><FigureSkeleton bare :rows="4" /></ReportPanel>
    </div>
    <div class="flex h-12.5 items-center rounded-card border border-fill-hover px-5" aria-hidden="true"><i class="h-4 w-20 animate-pulse rounded-md bg-fill motion-reduce:animate-none" /></div>
  </div>
</template>
