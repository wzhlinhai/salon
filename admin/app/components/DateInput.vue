<script setup lang="ts">
// 日期或月份输入（DESIGN.md 组件约定）：框里是 2026-11-22 / 2026-11，可以直接键入；右边按钮弹出中文月历。
// 不用浏览器原生 type=date，它按系统语言显示成 11/22/2026，弹出的月历也不跟页面样式。
// variant：页面上的月份框写 ghost，弹窗和表单里不写。
// plain：不带月历按钮，给自己已经摆着月历的地方用（DayPicker）。
const props = defineProps<{ min?: string, max?: string, month?: boolean, plain?: boolean, size?: 'xs' | 'sm' | 'md' | 'lg', variant?: 'outline' | 'ghost' }>()
const model = defineModel<string>({ default: '' })

const open = ref(false)
const text = ref(model.value)
// 最近一次由本框写出去的值；外部改了 v-model（不是本框写的）才覆盖框里的字，免得打到一半被冲掉。
let emitted = model.value
watch(model, (v) => {
  if (v !== emitted) text.value = v
  emitted = v
})

// 和原生日期框一样：完整、真实的日期才是值，没写完就是空；超出 min/max 的照样写出去，由保存时的校验报错，不悄悄改掉。
function complete(v: string): boolean {
  return isDay(props.month ? `${v}-01` : v)
}

const outOfRange = computed(() => {
  const v = text.value
  if (!complete(v)) return false
  return (!!props.min && v < props.min.slice(0, v.length)) || (!!props.max && v > props.max.slice(0, v.length))
})
// 没写完、写错或超出范围时标红，读屏也读出"无效"。
const invalid = computed(() => text.value !== '' && (!complete(text.value) || outOfRange.value))

const field = useTemplateRef<{ inputRef?: HTMLInputElement | null }>('field')
useAriaInvalidSync(field, invalid)

function onInput(v: string | number) {
  text.value = String(v)
  emitted = complete(text.value) ? text.value : ''
  model.value = emitted
}

function pick(v: string) {
  text.value = v
  emitted = v
  model.value = v
  open.value = false
}
</script>

<template>
  <!-- one-input-exempt: variant 由外面传，页面上的月份框写 ghost -->
  <UInput
    ref="field"
    :model-value="text"
    :min="min"
    :max="max"
    :size="size"
    :variant="variant"
    :placeholder="month ? '年-月' : '年-月-日'"
    inputmode="numeric"
    autocomplete="off"
    class="tabular-nums"
    :ui="{ trailing: 'pe-1' }"
    :color="invalid ? 'error' : undefined"
    :highlight="invalid"
    :aria-invalid="invalid || undefined"
    @update:model-value="onInput"
  >
    <template v-if="!plain" #trailing>
      <UPopover v-model:open="open" :content="{ align: 'end', onOpenAutoFocus: focusCalendarDay }">
        <UButton
          icon="i-lucide-calendar"
          color="neutral"
          variant="ghost"
          size="xs"
          :aria-label="month ? '选月份' : '选日期'"
        />
        <template #content>
          <DateCalendar :model-value="model" :min="min" :max="max" :month="month" @pick="pick" />
        </template>
      </UPopover>
    </template>
  </UInput>
</template>
