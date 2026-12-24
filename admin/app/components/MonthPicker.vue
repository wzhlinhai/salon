<script setup lang="ts">
// 看一个月的页（考勤、工资表、团购对账、业绩工资）标题行的月份：写成「2026年12月」，点开可以直接打，也可以在月历上点。
// 和 DayPicker 一样，只往外交写完整、在范围内的月份；打到一半不动页面。note 跟在月份后面（工资表的「（已锁定）」）。
const props = defineProps<{ label: string, min?: string, max?: string, note?: string }>()
const model = defineModel<string>({ required: true })

const open = ref(false)
const draft = ref(model.value)
watch([model, open], () => {
  draft.value = model.value
})

const text = computed(() => `${monthLabel(model.value)}${props.note ?? ''}`)
const allowed = (month: string) => isDay(`${month}-01`) && (!props.min || month >= props.min) && (!props.max || month <= props.max)

watch(draft, (month) => {
  if (month !== model.value && allowed(month)) model.value = month
})

function pick(month: string) {
  model.value = month
  open.value = false
}
</script>

<template>
  <UPopover v-if="model" v-model:open="open" :content="{ align: 'end', onOpenAutoFocus: focusCalendarDay }">
    <UButton
      color="neutral"
      variant="ghost"
      icon="i-lucide-calendar"
      trailing-icon="i-lucide-chevron-down"
      class="tabular-nums"
      :aria-label="`${label}：${text}，选月份`"
      :data-month="model"
      data-testid="month-picker"
    >
      {{ text }}
    </UButton>
    <template #content>
      <div class="p-2">
        <DateInput v-model="draft" month plain :min="min" :max="max" :aria-label="label" class="w-full px-2 pt-2" @keydown.enter="allowed(draft) && (open = false)" />
        <DateCalendar :model-value="model" month :min="min" :max="max" @pick="pick" />
      </div>
    </template>
  </UPopover>
</template>
