<script setup lang="ts">
// 中文月历，值是 2026-11-22 / 2026-11 这样的字。DateInput 和 DayPicker 弹出来的都是它。
import { CalendarDate, parseDate } from '@internationalized/date'

const props = defineProps<{ modelValue?: string, min?: string, max?: string, month?: boolean }>()
const emit = defineEmits<{ pick: [value: string] }>()

const toDate = (v?: string) => {
  const iso = v && (props.month ? `${v.slice(0, 7)}-01` : v.slice(0, 10))
  return iso && isDay(iso) ? parseDate(iso) : undefined
}

function pick(d: unknown) {
  if (d instanceof CalendarDate) emit('pick', props.month ? d.toString().slice(0, 7) : d.toString())
}
</script>

<template>
  <UCalendar
    :model-value="toDate(modelValue)"
    :min-value="toDate(min)"
    :max-value="toDate(max)"
    :type="month ? 'month' : undefined"
    prevent-deselect
    initial-focus
    class="p-2"
    @update:model-value="pick"
  />
</template>
