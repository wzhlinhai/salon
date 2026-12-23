<script setup lang="ts">
// 看一天的页（预约、单据、日结）的大日期：日期只写这一处，点它换日子，弹出来的可以直接打，也可以在月历上点。
// 只往外交写完整、在范围内的日子；打到一半不动页面。
const props = defineProps<{ title: string, label: string, min?: string, max?: string }>()
const model = defineModel<string>({ required: true })

const open = ref(false)
const draft = ref(model.value)
watch([model, open], () => {
  draft.value = model.value
})

const allowed = (day: string) => isDay(day) && (!props.min || day >= props.min) && (!props.max || day <= props.max)

watch(draft, (day) => {
  if (day !== model.value && allowed(day)) model.value = day
})

function pick(day: string) {
  model.value = day
  open.value = false
}
</script>

<template>
  <h2 class="figure" :data-day="model">
    <UPopover v-model:open="open" :content="{ align: 'start', onOpenAutoFocus: focusCalendarDay }">
      <button type="button" class="group tap-area inline-flex min-h-8 items-center gap-1 hover:underline hover:underline-offset-4" :aria-label="`${title}，选日期`" data-testid="day-picker">
        {{ title }}<UIcon name="i-lucide-chevron-down" class="size-4 shrink-0 text-muted" aria-hidden="true" />
      </button>
      <template #content>
        <div class="p-2">
          <DateInput v-model="draft" plain :min="min" :max="max" :aria-label="label" class="w-full px-2 pt-2" @keydown.enter="allowed(draft) && (open = false)" />
          <DateCalendar :model-value="model" :min="min" :max="max" @pick="pick" />
        </div>
      </template>
    </UPopover>
  </h2>
</template>
