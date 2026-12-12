<script setup lang="ts">
// 钟点输入（DESIGN.md 组件约定）：框里是 14:30，能直接键入（9:30、930 都认），右边按钮弹出每 15 分钟一档的列表。
// 不用浏览器原生 type=time：它按系统语言显示成 02:45 PM，和全站「14:08」的写法不一样。
import { normalizeTime, timeSlots } from '~/utils/datetime'

defineProps<{ size?: 'xs' | 'sm' | 'md' | 'lg' }>()
const model = defineModel<string>({ default: '' })

const open = ref(false)
const text = ref(normalizeTime(model.value ?? '') || model.value || '')
// 最近一次由本框写出去的值；外部改了 v-model（不是本框写的）才覆盖框里的字，免得打到一半被冲掉。
let emitted = model.value
watch(model, (v) => {
  if (v !== emitted) text.value = normalizeTime(v ?? '') || v || ''
  emitted = v
})

const invalid = computed(() => text.value.trim() !== '' && !normalizeTime(text.value))
const slots = timeSlots(15)
// 当前值对应的档（v-model 可能带秒，如 09:30:00），下拉里高亮它、打开时滚到它。
const current = computed(() => normalizeTime(model.value ?? ''))

// 认得出就马上交出 09:30 这种写法，清空就交出空；打到一半的（14:、143）先不交，离开框时再说。
// 离开框时还认不出，就把原样的字交出去，由表单用 timeError 挡住保存——不能交空字符串：
// 选填的结束时间会被当成没填，打错的字悄悄丢掉。点保存按钮时框先失焦，所以保存前一定已经交过。
// 只有 3 位数字（930）也等离开框再认：打 1430 打到 143 时不先写出 01:43。
function onInput(v: string | number) {
  text.value = String(v)
  const raw = text.value.trim()
  const n = /^\d{3}$/.test(raw) ? '' : normalizeTime(raw)
  if (raw === '' || n) send(raw === '' ? '' : n)
}

function send(v: string) {
  if (v === emitted) return
  emitted = v
  model.value = v
}

// 离开框时把认出来的写法补齐（9:30 → 09:30、930 → 09:30），认不出的留着、标红，原样交出去。
function onBlur() {
  const raw = text.value.trim()
  const n = normalizeTime(raw)
  if (n) text.value = n
  send(n || raw)
}

// 放在 UFormField 里时，Nuxt UI 用字段自己的报错状态盖掉这里传下去的 aria-invalid，读屏就读不出「无效」。
// 和 DateInput 一样把真实状态写到输入框上，并盯着这个属性被改写。
const field = useTemplateRef<{ inputRef?: HTMLInputElement | null }>('field')

function syncInvalid() {
  const el = field.value?.inputRef
  if (!el) return
  const now = el.getAttribute('aria-invalid')
  if (invalid.value) {
    if (now !== 'true') el.setAttribute('aria-invalid', 'true')
  } else if (now === 'true' && !el.getAttribute('aria-describedby')?.includes('-error')) {
    el.removeAttribute('aria-invalid')
  }
}

watch([invalid, () => field.value?.inputRef], syncInvalid, { flush: 'post' })
let observer: MutationObserver | undefined
watch(() => field.value?.inputRef, (el) => {
  observer?.disconnect()
  if (!el) return
  observer = new MutationObserver(syncInvalid)
  observer.observe(el, { attributes: true, attributeFilter: ['aria-invalid', 'aria-describedby'] })
}, { flush: 'post' })
onBeforeUnmount(() => observer?.disconnect())

function pick(v: string) {
  text.value = v
  send(v)
  open.value = false
}

// 打开列表时滚到当前值（没有值就 09:00），焦点落在那一档上，方向键接着挪。
function focusSlot(e: Event) {
  const root = e.target as HTMLElement
  const target = root.querySelector<HTMLElement>(`[data-time="${current.value || '09:00'}"]`) ?? root.querySelector<HTMLElement>('[data-time="09:00"]')
  if (!target) return
  e.preventDefault()
  target.scrollIntoView({ block: 'center' })
  target.focus()
}

function step(e: KeyboardEvent) {
  const buttons = [...(e.currentTarget as HTMLElement).querySelectorAll<HTMLElement>('[data-time]')]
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
    ref="field"
    :model-value="text"
    :size="size"
    placeholder="时:分"
    inputmode="numeric"
    autocomplete="off"
    class="tabular-nums"
    :ui="{ trailing: 'pe-1' }"
    :color="invalid ? 'error' : undefined"
    :highlight="invalid"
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
              :data-time="slot"
              :aria-selected="slot === current"
              :tabindex="slot === (current || '09:00') ? 0 : -1"
              class="block w-full rounded-md px-3 py-1 text-left text-sm tabular-nums hover:bg-hover focus-visible:bg-hover"
              :class="slot === current ? 'bg-selected font-medium' : ''"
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
