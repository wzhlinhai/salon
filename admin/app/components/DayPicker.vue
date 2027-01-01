<script setup lang="ts">
// 看一天的页（预约、单据、日结）的日期：大标题、前后一天、回到今天、日历图标。
// keys：这一页有 [ ] T 快捷键，写在悬停提示里。
// 日历在图标原位展开，可以直接打，也可以在月历上点（DatePane）。
const props = defineProps<{ title: string, label: string, min?: string, max?: string, today?: string, disabled?: boolean, keys?: boolean }>()
const emit = defineEmits<{ today: [] }>()
const model = defineModel<string>({ required: true })

const heading = computed(() => {
  const [date, ...rest] = props.title.split(' ')
  return { date, rest: rest.join(' ') }
})
const allowed = (day: string) => isDay(day) && (!props.min || day >= props.min) && (!props.max || day <= props.max)
</script>

<template>
  <div class="flex items-center gap-1.5">
    <h2 class="me-1.5 text-title font-semibold whitespace-nowrap tabular-nums" :data-day="model">{{ heading.date }}{{ ' ' }}<span class="ms-1 text-base font-normal text-dimmed">{{ heading.rest }}</span></h2>
    <button type="button" class="round" aria-label="前一天" :title="keys ? '前一天（[）' : undefined" :disabled="disabled || !allowed(addDays(model, -1))" @click="model = addDays(model, -1)"><UIcon name="i-lucide-chevron-left" class="size-5" aria-hidden="true" /></button>
    <button type="button" class="round" aria-label="后一天" :title="keys ? '后一天（]）' : undefined" :disabled="disabled || !allowed(addDays(model, 1))" @click="model = addDays(model, 1)"><UIcon name="i-lucide-chevron-right" class="size-5" aria-hidden="true" /></button>
    <UButton v-if="today && model !== today" size="sm" color="neutral" variant="ghost" class="shrink-0" :title="keys ? '回到今天（T）' : undefined" @click="emit('today')">今天</UButton>
    <DatePane v-slot="{ open, toggle }" v-model="model" :label="label" :min="min" :max="max" class="ms-1.5" input-class="ms-10" input-class-flipped="me-10 ms-2">
      <button type="button" class="round" :class="open && 'relative z-41 text-default'" :aria-label="`${title}，选日期`" :aria-expanded="open" :disabled="disabled" data-testid="day-picker" @click="toggle"><UIcon name="i-lucide-calendar" class="size-5" aria-hidden="true" /></button>
    </DatePane>
  </div>
</template>

<style scoped>
.round { display: grid; flex: none; width: 32px; height: 32px; min-height: 0; place-items: center; border-radius: 8px; transition: background-color 0.15s; }
.round:hover:not(:disabled) { background: var(--color-fill); }
.round:disabled { color: var(--ui-text-dimmed); opacity: 0.5; }
</style>
