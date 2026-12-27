<!-- eslint-disable vue/multi-word-component-names -->
<script setup lang="ts">
import type { components } from '~/utils/api'

type Receipt = components['schemas']['Receipt']
const props = defineProps<{ receipt: Receipt }>()
const emit = defineEmits<{ close: [] }>()
const { receipt } = toRefs(props)

const width = computed(() => receipt.value.paper_width === '58mm' ? '58mm' : '80mm')
const printStyle = computed(() => `
@page { size: ${width.value} auto; margin: 3mm; }
@media print {
  body > *:not(.receipt-print-root) { display: none !important; }
  body { width: ${width.value}; margin: 0; background: white; }
  .receipt-print-root { position: static !important; display: block !important; padding: 0 !important; background: white !important; overflow: visible !important; }
  /* color-token-exempt: 热敏小票打印强制纯黑高对比 */
  .receipt-paper { width: ${width.value} !important; margin: 0 !important; box-shadow: none !important; mask: none !important; color: #000 !important; }
  .receipt-paper * { border-color: #000 !important; }
  .receipt-drop { filter: none !important; width: auto !important; margin: 0 !important; }
  .no-print { display: none !important; }
}
`)

useHead(() => ({
  style: [{ key: 'receipt-print', textContent: printStyle.value }]
}))

function print() {
  window.print()
}

const FOCUSABLE = 'button:not([disabled]), [href], input:not([disabled]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])'
const dialog = ref<HTMLElement | null>(null)
let previousFocus: HTMLElement | null = null
let active = true

function focusables() {
  return dialog.value ? Array.from(dialog.value.querySelectorAll<HTMLElement>(FOCUSABLE)) : []
}

function onKeydown(event: KeyboardEvent) {
  if (event.key === 'Escape') {
    event.preventDefault()
    event.stopPropagation()
    emit('close')
    return
  }
  if (event.key !== 'Tab') return
  const list = focusables()
  if (!list.length) {
    event.preventDefault()
    return
  }
  const first = list[0]!
  const last = list[list.length - 1]!
  const current = document.activeElement as HTMLElement | null
  if (event.shiftKey) {
    if (!current || current === first || !dialog.value?.contains(current)) {
      event.preventDefault()
      last.focus()
    }
  } else if (!current || current === last || !dialog.value?.contains(current)) {
    event.preventDefault()
    first.focus()
  }
}

onMounted(async () => {
  previousFocus = document.activeElement instanceof HTMLElement ? document.activeElement : null
  document.addEventListener('keydown', onKeydown)
  await nextTick()
  if (!active) return
  ;(focusables()[0] ?? dialog.value)?.focus()
})

onBeforeUnmount(() => {
  active = false
  document.removeEventListener('keydown', onKeydown)
  if (previousFocus?.isConnected) previousFocus.focus()
})
</script>

<template>
  <Teleport to="body">
    <div
      ref="dialog"
      role="dialog"
      aria-modal="true"
      aria-label="小票预览"
      tabindex="-1"
      class="receipt-print-root fixed inset-0 z-50 overflow-auto bg-scrim p-4"
      data-testid="receipt"
    >
      <!-- 屏幕上预览时底边打一排齿孔，像刚撕下来的小票；打印时去掉。 -->
      <div class="receipt-drop mx-auto" :style="{ width }">
        <div class="receipt-paper perforated bg-white pb-4 text-default" :style="{ width }" data-testid="receipt-paper">
          <div class="no-print flex items-center justify-between gap-2 border-b border-default px-3 py-2" :style="{ width }">
            <span class="text-sm font-medium">小票预览</span>
            <div class="flex gap-2">
              <UButton size="sm" @click="print">打印</UButton>
              <UButton size="sm" variant="ghost" @click="emit('close')">关闭</UButton>
            </div>
          </div>
          <ReceiptBody :receipt="receipt" />
        </div>
      </div>
    </div>
  </Teleport>
</template>
