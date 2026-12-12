<script setup lang="ts">
// 钟点输入（DESIGN.md 组件约定）：框里是 14:30，能直接键入（9:30、930 都认），右边按钮弹出每 15 分钟一档的列表。
// 不用浏览器原生 type=time：它按系统语言显示成 02:45 PM，和全站「14:08」的写法不一样。
import { normalizeTime, timeSlots } from '~/utils/datetime'

defineProps<{ size?: 'xs' | 'sm' | 'md' | 'lg' }>()
const model = defineModel<string>({ default: '' })

const open = ref(false)
const text = ref(normalizeTime(model.value) || model.value)
// 最近一次由本框写出去的值；外部改了 v-model（不是本框写的）才覆盖框里的字，免得打到一半被冲掉。
let emitted = model.value
watch(model, (v) => {
  if (v !== emitted) text.value = normalizeTime(v) || v
  emitted = v
})

const invalid = computed(() => text.value.trim() !== '' && !normalizeTime(text.value))
const slots = timeSlots(15)

function onInput(v: string | number) {
  text.value = String(v)
  emitted = normalizeTime(text.value)
  model.value = emitted
}

// 离开框时把认出来的写法补齐（9:30 → 09:30），认不出的留着、标红。
function onBlur() {
  if (emitted) text.value = emitted
}

function pick(v: string) {
  text.value = v
  emitted = v
  model.value = v
  open.value = false
}

// 打开列表时滚到当前值（没有值就 09:00），焦点落在那一档上，方向键接着挪。
function focusSlot(e: Event) {
  const root = e.target as HTMLElement
  const target = root.querySelector<HTMLElement>(`[data-slot="${model.value || '09:00'}"]`) ?? root.querySelector<HTMLElement>('[data-slot="09:00"]')
  if (!target) return
  e.preventDefault()
  target.scrollIntoView({ block: 'center' })
  target.focus()
}

function step(e: KeyboardEvent) {
  const buttons = [...(e.currentTarget as HTMLElement).querySelectorAll<HTMLElement>('[data-slot]')]
  const i = buttons.indexOf(document.activeElement as HTMLElement)
  if (i < 0) return
  const next = e.key === 'ArrowDown' ? buttons[i + 1] : e.key === 'ArrowUp' ? buttons[i - 1] : undefined
  if (!next) return
  e.preventDefault()
  next.focus()
}
</script>

<template>
  <UInput
    :model-value="text"
    :size="size"
    placeholder="时:分"
    inputmode="numeric"
    autocomplete="off"
    class="tabular-nums"
    :ui="{ trailing: 'pe-1' }"
    :color="invalid ? 'error' : undefined"
    :highlight="invalid"
    :aria-invalid="invalid || undefined"
    @update:model-value="onInput"
    @blur="onBlur"
  >
    <template #trailing>
      <UPopover v-model:open="open" :content="{ align: 'end', onOpenAutoFocus: focusSlot }">
        <UButton icon="i-lucide-clock" color="neutral" variant="ghost" size="xs" aria-label="选钟点" />
        <template #content>
          <div class="max-h-64 w-28 overflow-y-auto p-1" role="listbox" aria-label="钟点" @keydown="step">
            <button
              v-for="slot in slots"
              :key="slot"
              type="button"
              role="option"
              :data-slot="slot"
              :aria-selected="slot === model"
              class="block w-full rounded-md px-3 py-1 text-left text-sm tabular-nums hover:bg-hover focus-visible:bg-hover"
              :class="slot === model ? 'bg-selected font-medium' : ''"
              @click="pick(slot)"
            >
              {{ slot }}
            </button>
          </div>
        </template>
      </UPopover>
    </template>
  </UInput>
</template>
