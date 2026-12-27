<script setup lang="ts">
// 看一个月的地方（员工、员工详情、团购对账）的月份：「‹ 2026年12月 ›」，点中间在原位展开月历（DatePane）。和收银的日子、经营的时间范围同一个样子。
const props = defineProps<{ label: string, min?: string, max?: string }>()
const model = defineModel<string>({ required: true })

const text = computed(() => monthLabel(model.value))
const earlier = computed(() => addMonths(model.value, -1))
const later = computed(() => addMonths(model.value, 1))
</script>

<template>
  <div v-if="model" class="flex items-center gap-1">
    <UButton color="neutral" variant="ghost" square icon="i-lucide-chevron-left" aria-label="上个月" :disabled="!!props.min && earlier < props.min" @click="model = earlier" />
    <DatePane v-slot="{ open, toggle }" v-model="model" month :label="label" :min="min" :max="max" input-class="mx-2" input-class-flipped="mx-2">
      <UButton
        color="neutral"
        variant="ghost"
        class="tabular-nums"
        trailing-icon="i-lucide-chevron-down"
        :aria-label="`${label}：${text}，选月份`"
        :aria-expanded="open"
        :data-month="model"
        data-testid="month-picker"
        @click="toggle"
      >
        {{ text }}
      </UButton>
    </DatePane>
    <UButton color="neutral" variant="ghost" square icon="i-lucide-chevron-right" aria-label="下个月" :disabled="!!props.max && later > props.max" @click="model = later" />
  </div>
</template>
