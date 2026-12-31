<script setup lang="ts">
// 收起来的操作：点开后按钮在原位变成一列竖着的菜单，首行是「收起」；下方放不下时往上长。
// above：放在弹窗最下面一排时固定往上长，不被弹窗裁掉。
// 有 label 的是带字的胶囊（更多），没有的是三个点。
export interface MoreAction { label: string, run: () => void, disabled?: boolean, danger?: boolean, testid?: string }
const props = withDefaults(defineProps<{ items: MoreAction[], label?: string, ariaLabel?: string, disabled?: boolean, loading?: boolean, above?: boolean }>(), { label: '', ariaLabel: '其他操作' })

const open = ref(false)
const up = ref(false)
const root = useTemplateRef<HTMLElement>('root')
const rows = () => [...(root.value?.querySelectorAll<HTMLElement>('[role="menuitem"]:not([disabled])') ?? [])]

function away(event: Event) {
  if (open.value && !root.value?.contains(event.target as Node)) open.value = false
}

onMounted(() => document.addEventListener('pointerdown', away))
onBeforeUnmount(() => document.removeEventListener('pointerdown', away))

async function show() {
  const box = root.value!.getBoundingClientRect()
  const height = (props.items.length + 1) * 32 + 8
  // 底下 90px 是全站的输入框。
  up.value = props.above || (box.top + height > innerHeight - 90 && box.bottom - height > 0)
  open.value = true
  await nextTick()
  rows()[0]?.focus({ preventScroll: true })
}

async function close() {
  open.value = false
  await nextTick()
  root.value?.querySelector<HTMLElement>('button')?.focus({ preventScroll: true })
}

async function choose(item: MoreAction) {
  await close()
  item.run()
}

function onKeydown(event: KeyboardEvent) {
  if (!open.value) {
    if (event.key !== 'ArrowDown') return
    event.preventDefault()
    void show()
    return
  }
  if (event.key === 'Escape') {
    event.preventDefault()
    event.stopPropagation()
    void close()
    return
  }
  if (event.key === 'Tab') {
    open.value = false
    return
  }
  if (!['ArrowDown', 'ArrowUp', 'Home', 'End'].includes(event.key)) return
  event.preventDefault()
  const list = rows()
  // 往上长时「收起」画在最下面，按看到的顺序走。
  if (up.value) list.push(list.shift()!)
  const at = list.indexOf(document.activeElement as HTMLElement)
  const to = event.key === 'Home' ? 0 : event.key === 'End' ? list.length - 1 : Math.min(list.length - 1, Math.max(0, at + (event.key === 'ArrowDown' ? 1 : -1)))
  list[to]?.focus({ preventScroll: true })
}

const focusSelf = (event: Event) => (event.currentTarget as HTMLElement).focus({ preventScroll: true })
</script>

<template>
  <div ref="root" class="more relative shrink-0" @keydown="onKeydown">
    <UButton
      v-if="label"
      color="neutral"
      variant="ghost"
      trailing-icon="i-lucide-chevron-down"
      :class="open && 'invisible'"
      :disabled="disabled"
      :loading="loading"
      aria-haspopup="menu"
      :aria-expanded="open"
      @click="show"
    >
      {{ label }}
    </UButton>
    <UButton
      v-else
      size="sm"
      square
      color="neutral"
      variant="ghost"
      icon="i-lucide-ellipsis"
      :class="open && 'invisible'"
      :aria-label="ariaLabel"
      :disabled="disabled"
      :loading="loading"
      aria-haspopup="menu"
      :aria-expanded="open"
      @click="show"
    />
    <FoldBox over>
      <div v-if="open" class="unroll absolute z-30 flex min-w-34 flex-col rounded-card bg-fill p-1 shadow-lift" :class="[up ? '-bottom-1' : '-top-1', '-right-1']" role="menu" :aria-label="ariaLabel">
        <button type="button" role="menuitem" class="flex h-8 w-full items-center justify-between gap-6 rounded-md px-3 text-sm whitespace-nowrap text-muted outline-none focus:text-default" :class="up && 'order-1'" @mousemove="focusSelf" @click="close">
          收起<UIcon name="i-lucide-chevron-up" class="size-4" :class="up && 'rotate-180'" aria-hidden="true" />
        </button>
        <button
          v-for="item in items"
          :key="item.label"
          type="button"
          role="menuitem"
          class="flex h-8 w-full items-center rounded-md px-3 text-start text-sm whitespace-nowrap outline-none focus:bg-page focus:shadow-picked disabled:text-dimmed"
          :class="item.danger && 'text-error'"
          :disabled="item.disabled"
          :data-testid="item.testid"
          @mousemove="focusSelf"
          @click="choose(item)"
        >
          {{ item.label }}
        </button>
      </div>
    </FoldBox>
  </div>
</template>

<style scoped>
.unroll {
  animation: unroll var(--expand-time) var(--ease-enter);
}
@keyframes unroll {
  from { clip-path: inset(0 0 calc(100% - 36px) 0 round 12px); }
  to { clip-path: inset(0 0 0 0 round 12px); }
}
@media (prefers-reduced-motion: reduce) {
  .unroll { animation: fade-in 0.12s ease-out; }
}
</style>
