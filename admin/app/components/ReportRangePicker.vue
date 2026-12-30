<script setup lang="ts">
import type { ReportRange } from '~/utils/report'

// 经营页的时间范围：按钮上写着在看哪段，点开在原位展开灰底一列，挑一个或自己填起止；两边「‹ ›」翻一期。
const props = defineProps<{ today: string }>()
const range = defineModel<ReportRange>({ required: true })

const open = ref(false)
const root = useTemplateRef<HTMLElement>('root')
const presets = computed(() => rangePresets('day', props.today))
const preset = computed(() => presetOf(range.value, props.today))
const custom = reactive({ from: '', to: '' })
const problem = computed(() => rangeProblem({ granularity: 'day', ...custom }, true))
const text = computed(() => preset.value || rangeText(range.value, props.today))
const earlier = computed(() => stepRange(range.value, -1, props.today))
const later = computed(() => stepRange(range.value, 1, props.today))

watch(open, async (now) => {
  Object.assign(custom, { from: range.value.from, to: range.value.to })
  if (!now) return
  await nextTick()
  // 打开就能用键盘挑：落在正在看的那一段上。
  const pane = root.value?.querySelector('[data-testid=range-popover]')
  ;(pane?.querySelector<HTMLElement>('[aria-pressed=true]') ?? pane?.querySelector('button'))?.focus({ preventScroll: true })
})

function choose(value: ReportRange) {
  range.value = value
  close()
}

function close() {
  open.value = false
  root.value?.querySelector<HTMLElement>('[data-testid=range-trigger]')?.focus({ preventScroll: true })
}

function away(event: Event) {
  if (open.value && !root.value?.contains(event.target as Node)) open.value = false
}

onMounted(() => document.addEventListener('pointerdown', away))
onBeforeUnmount(() => document.removeEventListener('pointerdown', away))
</script>

<template>
  <div ref="root" class="relative flex items-center gap-1" data-testid="report-range" @keydown.esc="open && close()">
    <UButton color="neutral" variant="ghost" square icon="i-lucide-chevron-left" aria-label="上一期" data-testid="range-earlier" :disabled="!earlier" @click="earlier && choose(earlier)" />
    <UButton color="neutral" variant="ghost" class="tabular-nums" trailing-icon="i-lucide-chevron-down" :aria-expanded="open" :aria-label="`时间范围：${text}`" data-testid="range-trigger" @click="open = !open">{{ text }}</UButton>
    <UButton color="neutral" variant="ghost" square icon="i-lucide-chevron-right" aria-label="下一期" data-testid="range-later" :disabled="!later" @click="later && choose(later)" />
    <FoldBox over>
      <div v-if="open" class="pane absolute -top-2 -right-2 z-40 w-88 rounded-sheet bg-fill p-2 shadow-lift" data-testid="range-popover">
        <button type="button" class="flex h-8 w-full items-center justify-between rounded-md px-3 text-sm text-muted hover:text-default" @click="close">收起<UIcon name="i-lucide-chevron-up" class="size-4" aria-hidden="true" /></button>
        <button v-for="p in presets" :key="p.label" type="button" class="flex h-8 w-full items-center rounded-md px-3 text-start text-sm" :class="preset === p.label ? 'bg-page font-medium shadow-picked' : 'hover:bg-page'" :aria-pressed="preset === p.label" @click="choose(p.range)">{{ p.label }}</button>
        <div class="px-3 pt-3 pb-2">
          <div class="flex items-center gap-2">
            <DateInput v-model="custom.from" :max="today" class="min-w-0 flex-1 [&_input]:bg-page" aria-label="开始日期" />
            <span class="text-meta text-muted">至</span>
            <DateInput v-model="custom.to" :max="today" class="min-w-0 flex-1 [&_input]:bg-page" aria-label="结束日期" />
          </div>
          <p v-if="problem" class="mt-2 text-meta" data-testid="range-problem">{{ problem }}</p>
          <UButton class="mt-3" size="sm" :disabled="!!problem" @click="choose({ granularity: 'day', from: custom.from, to: custom.to })">查看这段</UButton>
        </div>
      </div>
    </FoldBox>
  </div>
</template>

<style scoped>
.pane { animation: grow var(--expand-time) var(--ease-enter); transform-origin: calc(100% - 24px) 24px; }
@keyframes grow { from { opacity: 0; transform: scale(0.94); } }
@media (prefers-reduced-motion: reduce) { .pane { animation: fade-in 0.12s ease-out; } }
</style>
