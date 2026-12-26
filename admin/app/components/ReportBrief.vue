<script setup lang="ts">
// 报表顶上的结论（DESIGN.md 报表页）：第一个数放成大数字，前面的字是它的名字，其余的话写在下面。
// 句子由 utils/report.ts 的 briefWriter 写。plain 只要一段话（大数字已经在别处画了）。
import type { BriefPart } from '~/utils/report'

const props = defineProps<{ parts: BriefPart[], plain?: boolean }>()

const at = computed(() => props.plain ? -1 : props.parts.slice(0, 2).findIndex(part => part.strong))
const label = computed(() => at.value > 0 ? props.parts[0]!.text.trim() : '')
const big = computed(() => props.parts[at.value])
// 大数字单独站着，后面那句不能再以逗号开头。
const rest = computed(() => props.parts.slice(at.value + 1).map((part, i) => i || at.value < 0 ? part : { ...part, text: part.text.replace(/^[，；。\s]+/, '') }).filter(part => part.text))
</script>

<template>
  <div v-if="parts.length" data-testid="report-brief">
    <template v-if="big">
      <p v-if="label" class="text-base text-muted">{{ label }}</p>
      <p class="text-amount font-semibold tracking-tight tabular-nums" :data-figure="big.figure">{{ big.text }}</p>
    </template>
    <p v-if="rest.length" class="max-w-180 text-pretty text-muted" :class="big ? 'mt-2' : 'text-base'">
      <template v-for="(part, i) in rest" :key="i">
        <b v-if="part.strong" class="font-medium text-default tabular-nums" :data-figure="part.figure">{{ part.text }}</b>
        <template v-else>{{ part.text }}</template>
      </template>
    </p>
  </div>
</template>
