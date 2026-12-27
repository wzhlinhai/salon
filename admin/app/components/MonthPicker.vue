<script setup lang="ts">
// 看一个月的地方（员工、员工详情、团购对账）的月份：写成「2026年12月」，点开在原位展开月历（DatePane）。
defineProps<{ label: string, min?: string, max?: string }>()
const model = defineModel<string>({ required: true })

const text = computed(() => monthLabel(model.value))
</script>

<template>
  <DatePane v-if="model" v-slot="{ open, toggle }" v-model="model" month :label="label" :min="min" :max="max" input-class="mx-2" input-class-flipped="mx-2">
    <UButton
      color="neutral"
      variant="ghost"
      class="tabular-nums"
      :aria-label="`${label}：${text}，选月份`"
      :aria-expanded="open"
      :data-month="model"
      data-testid="month-picker"
      @click="toggle"
    >
      {{ text }}
    </UButton>
  </DatePane>
</template>
