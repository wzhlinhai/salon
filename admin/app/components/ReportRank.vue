<script setup lang="ts">
// 排名细条（DESIGN.md 简报、报表页）：名字、一根按比例的细条、右边的数，代替排名表格和柱状图。
// 三列全表共用：右边那列按最长的数定宽，数不折行，细条的起点和终点每行对齐。
const props = defineProps<{ rows: { key: string, name: string, value: number, display: string }[] }>()

const max = computed(() => Math.max(...props.rows.map(r => r.value), 0))
</script>

<template>
  <ol v-if="max > 0" class="grid grid-cols-[fit-content(7rem)_minmax(0,1fr)_max-content] gap-x-4" data-testid="report-rank">
    <li v-for="r in rows" :key="r.key" class="col-span-3 grid grid-cols-subgrid items-center py-1" :data-rank="r.name">
      <span class="truncate">{{ r.name }}</span>
      <i class="h-2 rounded-full bg-chart-1 opacity-70" :style="{ width: `${Math.max(r.value, 0) / max * 100}%` }" aria-hidden="true" />
      <span class="text-right whitespace-nowrap text-muted tabular-nums">{{ r.display }}</span>
    </li>
  </ol>
</template>
