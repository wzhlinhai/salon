<script setup lang="ts">
// 构成条（DESIGN.md 简报）：一根分段横条代替饼图，下面图例写名称和占比。颜色按顺序取图表色，最多五段；要从深到浅排的由外面传色。
const props = defineProps<{ parts: { label: string, value: number, color?: string }[] }>()

const colors = ['var(--color-chart-1)', 'var(--color-chart-2)', 'var(--color-chart-3)', 'var(--color-chart-4)', 'var(--color-chart-5)']
const total = computed(() => props.parts.reduce((s, p) => s + Math.max(p.value, 0), 0))
// 占比用最大余数法取整，几段加起来正好 100%。
const shown = computed(() => {
  const parts = props.parts.filter(p => p.value > 0).slice(0, colors.length)
  const raw = parts.map(p => p.value / total.value * 100)
  const pct = raw.map(Math.floor)
  const order = raw.map((r, i) => i).sort((a, b) => (raw[b]! - pct[b]!) - (raw[a]! - pct[a]!))
  const missing = 100 - pct.reduce((s, n) => s + n, 0)
  for (let k = 0; k < Math.min(missing, order.length); k++) pct[order[k]!]!++
  return parts.map((p, i) => ({ ...p, color: p.color ?? colors[i]!, pct: pct[i]! }))
})
</script>

<template>
  <div v-if="total > 0" data-testid="report-mix">
    <div class="mt-4 flex h-3 gap-0.5" aria-hidden="true">
      <i v-for="(p, i) in shown" :key="i" class="min-w-1 rounded-tick" :style="{ flex: `${p.value} 1 0`, background: p.color }" />
    </div>
    <ul class="mt-4 flex flex-wrap gap-x-8 gap-y-3 tabular-nums">
      <li v-for="(p, i) in shown" :key="i">
        <span class="flex items-center gap-1.5 text-meta text-muted"><i class="size-2 rounded-tick" :style="{ background: p.color }" aria-hidden="true" />{{ p.label }}</span>
        <b class="block text-base font-medium">{{ p.pct ? `${p.pct}%` : '不到 1%' }}</b>
      </li>
    </ul>
  </div>
</template>
