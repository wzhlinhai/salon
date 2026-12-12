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
  if (v === emitted) return
  text.value = normalizeTime(v ?? '') || v || ''
  emitted = v
  tidy()
})

// 外面给的值（不是本框打的字）认得出但写法不规范（带秒的 09:30:00），照框里显示的写回去，免得框里看着对、保存却被 timeError 挡住。
function tidy() {
  const n = normalizeTime(model.value ?? '')
  if (n && n !== model.value) send(n)
}

onMounted(tidy)

const invalid = computed(() => text.value.trim() !== '' && !normalizeTime(text.value))
const slots = timeSlots(15)
// 当前值对应的档（v-model 可能带秒，如 09:30:00），下拉里高亮它、打开时滚到它。
const current = computed(() => normalizeTime(model.value ?? ''))

// 框里的字随时交出去：认得出就交 09:30 这种写法，认不出（打到一半、打错）就交原样的字，空着交空；
// 表单用 timeError 标红并挡住保存。不能交空字符串，也不能等离开框再交：
// 选填的结束时间会被当成没填，平板上点保存按钮时框不一定先失焦，改到一半的字会被旧值顶掉。
// 只有 3 位数字（930）先原样交、离开框再补成 09:30：打 1430 打到 143 时不先写出 01:43。
function onInput(v: string | number) {
  text.value = String(v)
  const raw = text.value.trim()
  send(/^\d{3}$/.test(raw) ? raw : normalizeTime(raw) || raw)
}

function send(v: string) {
  if (v === emitted) return
  emitted = v
  model.value = v
}

// 离开框时把认出来的写法补齐（9:30 → 09:30、930 → 09:30），认不出的留着、标红。
function onBlur() {
  const n = normalizeTime(text.value)
  if (!n) return
  text.value = n
  send(n)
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
              :tabindex="slot === (slots.includes(current) ? current : '09:00') ? 0 : -1"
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
