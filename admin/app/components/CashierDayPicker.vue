<script setup lang="ts">
// 收银页看哪一天：「‹ 今天 ›」，点中间在原位展开月历。样子和经营页的时间范围一致。
const props = defineProps<{ today: string, disabled?: boolean }>()
const model = defineModel<string>({ required: true })

const isToday = computed(() => model.value === props.today)
// 过了零点还没到营业日结束时间，收的钱仍算前一天：这时「今天」后面写明是哪天。
const text = computed(() => {
  const day = `${shortDate(model.value)} ${weekdayOf(model.value)}`
  if (!isToday.value) return day
  return props.today === storeCalendarDay() ? '今天' : `今天，${shortDate(props.today)}`
})
</script>

<template>
  <div class="flex items-center gap-1" data-testid="cashier-day" :data-day="model">
    <UButton v-if="!isToday" color="neutral" variant="ghost" class="me-1" :disabled="disabled" data-testid="day-today" @click="model = today">今天</UButton>
    <UButton color="neutral" variant="ghost" square icon="i-lucide-chevron-left" aria-label="前一天" :disabled="disabled" @click="model = addDays(model, -1)" />
    <DatePane v-slot="{ open, toggle }" v-model="model" label="营业日" :max="today" input-class="mx-2" input-class-flipped="mx-2">
      <UButton color="neutral" variant="ghost" class="tabular-nums" trailing-icon="i-lucide-chevron-down" :aria-label="`${text}，选日期`" :aria-expanded="open" :disabled="disabled" data-testid="day-picker" @click="toggle">{{ text }}</UButton>
    </DatePane>
    <UButton color="neutral" variant="ghost" square icon="i-lucide-chevron-right" aria-label="后一天" :disabled="disabled || isToday" @click="model = addDays(model, 1)" />
  </div>
</template>
