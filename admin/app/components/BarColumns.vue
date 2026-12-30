<script setup lang="ts">
import { chartTicks, tickLabel } from '~/utils/chartScale'

// 一排柱子：淡蓝柱，当前那根墨色，后面两三条细刻度线，数字在右边。移上去或用左右键看某一根，看的是谁由外面写。
export interface Bar { key: string, label: string, value: number, title: string, current?: boolean, future?: boolean }
const props = defineProps<{ bars: Bar[], labels?: boolean }>()
const at = defineModel<string | null>('at', { default: null })

const peak = computed(() => Math.max(0, ...props.bars.map(bar => bar.value)))
const ticks = computed(() => chartTicks(peak.value))
const height = (value: number) => peak.value > 0 ? value / peak.value : 0

// 日子多时只写第 1、5、10……根和当前那根的名字，紧挨着当前的让开；其余移上去看。
const named = (i: number) => props.bars.length <= 15 || !!props.bars[i]!.current
  || ((i === 0 || (i + 1) % 5 === 0) && !props.bars[i - 1]?.current && !props.bars[i + 1]?.current)

function step(event: KeyboardEvent) {
  const move = event.key === 'ArrowLeft' ? -1 : event.key === 'ArrowRight' ? 1 : 0
  if (!move) return
  event.preventDefault()
  const known = props.bars.filter(bar => !bar.future)
  const now = known.findIndex(bar => bar.key === at.value)
  const from = now < 0 ? known.findIndex(bar => bar.current) : now
  at.value = known[Math.min(known.length - 1, Math.max(0, from + move))]?.key ?? null
}

const spoken = computed(() => (props.bars.find(bar => bar.key === at.value) ?? props.bars.find(bar => bar.current))?.title ?? '')
</script>

<template>
  <div
    class="columns relative flex items-stretch tabular-nums"
    :class="labels && 'with-labels'"
    role="slider"
    tabindex="0"
    aria-label="按柱查看"
    :aria-valuetext="spoken"
    :aria-valuenow="Math.max(0, bars.findIndex(bar => at ? bar.key === at : bar.current))"
    :aria-valuemin="0"
    :aria-valuemax="Math.max(0, bars.length - 1)"
    @mouseleave="at = null"
    @blur="at = null"
    @keydown="step"
  >
    <span v-for="tick in ticks" :key="tick" class="tick" :style="{ '--at': height(tick) }" aria-hidden="true">{{ tickLabel(tick) }}</span>
    <span v-for="(bar, i) in bars" :key="bar.key" class="slot" @pointerenter="at = bar.future ? null : bar.key">
      <i :class="bar.current ? 'bg-ink' : at === bar.key ? 'bg-bar-hover' : 'bg-bar'" :style="{ '--at': height(bar.value) }" :hidden="bar.future || bar.value <= 0" />
      <small v-if="labels" class="text-meta text-dimmed" :class="[bar.current && 'text-default', !named(i) && 'invisible']">{{ bar.label }}</small>
    </span>
  </div>
</template>

<style scoped>
.columns { --foot: 0px; margin-inline: -3px; padding-right: 40px; border-radius: 8px; }
.with-labels { --foot: 28px; }
/* 底线：没有柱子的日子也看得出是 0。 */
.columns::after { content: ""; position: absolute; left: 3px; right: 40px; bottom: var(--foot); border-top: 1px solid var(--color-line); }
.slot { position: relative; flex: 1 1 0; min-width: 0; display: flex; flex-direction: column; justify-content: flex-end; align-items: center; padding: 0 3px; }
.slot i { width: 100%; max-width: 64px; flex: none; min-height: 2px; height: calc((100% - var(--foot)) * var(--at)); border-radius: 4px; transition: background-color 0.15s; }
.slot small { flex: none; height: var(--foot); padding-top: 8px; line-height: 20px; white-space: nowrap; }
.tick { position: absolute; left: 3px; right: 3px; bottom: calc(var(--foot) + (100% - var(--foot)) * var(--at)); height: 0; line-height: 0; text-align: right; font-size: 12px; color: var(--ui-text-dimmed); pointer-events: none; }
.tick::before { content: ""; position: absolute; left: 0; right: 37px; top: 0; border-top: 1px solid var(--color-line); }
</style>
