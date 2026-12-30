<script setup lang="ts">
// 日期、月份选择原位展开的那一块灰底（DayPicker、MonthPicker 共用）：盖在触发按钮上，最上面可以直接打，下面是月历。
// 只往外交写完整、在范围内的值；打到一半不动页面。触发按钮放默认插槽，点了调 toggle。
const props = defineProps<{ label: string, min?: string, max?: string, month?: boolean, inputClass?: string, inputClassFlipped?: string }>()
const model = defineModel<string>({ required: true })

const PANE_WIDTH = 296
const open = ref(false)
const flip = ref(false)
const root = useTemplateRef<HTMLElement>('root')
const draft = ref(model.value)
watch([model, open], () => {
  draft.value = model.value
})

const allowed = (value: string) => isDay(props.month ? `${value}-01` : value) && (!props.min || value >= props.min) && (!props.max || value <= props.max)

watch(draft, (value) => {
  if (value !== model.value && allowed(value)) model.value = value
})

const trigger = () => root.value?.querySelector<HTMLElement>('button')

async function toggle() {
  open.value = !open.value
  if (!open.value) return
  flip.value = root.value!.getBoundingClientRect().left + PANE_WIDTH > innerWidth
  await nextTick()
  root.value?.querySelector<HTMLElement>('[data-reka-calendar-cell-trigger][data-selected]')?.focus({ preventScroll: true })
}

function close() {
  open.value = false
  trigger()?.focus({ preventScroll: true })
}

function pick(value: string) {
  model.value = value
  close()
}

function away(event: Event) {
  if (open.value && !root.value?.contains(event.target as Node)) open.value = false
}

function onFocusOut(event: FocusEvent) {
  if (event.relatedTarget && !root.value?.contains(event.relatedTarget as Node)) open.value = false
}

onMounted(() => document.addEventListener('pointerdown', away))
onBeforeUnmount(() => document.removeEventListener('pointerdown', away))
</script>

<template>
  <div ref="root" class="relative" @keydown.esc="event => { if (open) { event.stopPropagation(); event.preventDefault(); close() } }" @focusout="onFocusOut">
    <slot :open="open" :toggle="toggle" />
    <FoldBox over>
      <div v-if="open" class="pane absolute -top-2 z-40 w-74 rounded-sheet bg-fill p-2 shadow-lift" :class="flip ? '-right-2 flip' : '-left-2'">
        <!-- 回车要拦住：关上后焦点回到触发按钮，不拦的话同一下回车会再点它一次。 -->
        <DateInput v-model="draft" plain :month="month" :min="min" :max="max" :aria-label="label" class="h-8" :class="flip ? inputClassFlipped : inputClass" @keydown.enter.prevent="allowed(draft) && close()" />
        <DateCalendar :model-value="model" :month="month" :min="min" :max="max" @pick="pick" />
      </div>
    </FoldBox>
  </div>
</template>

<style scoped>
.pane { animation: grow var(--expand-time) var(--ease-enter); transform-origin: 24px 24px; }
.flip { transform-origin: calc(100% - 24px) 24px; }
@keyframes grow { from { opacity: 0; transform: scale(0.94); } }
@media (prefers-reduced-motion: reduce) { .pane { animation: fade-in 0.12s ease-out; } }
</style>
