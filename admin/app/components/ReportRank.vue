<script setup lang="ts">
// 排名（DESIGN.md 报表页）：名字、一根按比例的淡蓝条、右边的数。people 时名字前面放员工头像。
// 三列全表共用：右边那列按最长的数定宽，数不折行，细条的起点和终点每行对齐。
const props = defineProps<{ rows: { key: string, name: string, value: number, display: string }[], people?: boolean }>()

const max = computed(() => Math.max(...props.rows.map(r => r.value), 0))
</script>

<template>
  <ol v-if="max > 0" class="mt-2 grid grid-cols-[fit-content(12rem)_minmax(0,1fr)_max-content] gap-x-5" data-testid="report-rank">
    <li v-for="r in rows" :key="r.key" class="col-span-3 grid grid-cols-subgrid items-center py-2.5" :data-rank="r.name">
      <span class="flex min-w-0 items-center gap-3"><StaffFace v-if="people" :name="r.name" class="size-7.5 rounded-full text-meta" /><span class="truncate text-base font-medium">{{ r.name }}</span></span>
      <i class="h-2.5 rounded-tick bg-bar" :class="r.value > 0 && 'min-w-1'" :style="{ width: `${Math.max(r.value, 0) / max * 100}%` }" aria-hidden="true" />
      <span class="text-right text-base font-medium whitespace-nowrap tabular-nums">{{ r.display }}</span>
    </li>
  </ol>
</template>
