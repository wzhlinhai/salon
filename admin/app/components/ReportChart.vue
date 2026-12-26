<script setup lang="ts">
// 报表走势图（DESIGN.md 图表）：原生 SVG 折线看走势，零图表库依赖。比大小、看构成用 ReportRank、ReportMix。
// 规则照 dataviz：一根数值轴；系列色按图表色 --color-chart-1… 顺序取；两个以上系列时名字标在线尾，
// 第二条起换虚线，不只靠颜色分；线 2px；
// 网格细实线；悬停/轻触一条竖线，提示框列出这一格所有系列，数在前、名在后。
// 图只是看个走势，每张图下面都有明细表，数字以表为准，读屏也读表。
const props = withDefaults(defineProps<{
  label: string
  categories: string[]
  series: { name: string, values: number[] }[]
  money?: boolean
}>(), { money: true })

const plotRef = ref<HTMLDivElement | null>(null)
const size = ref({ width: 640, height: 224 })
const activeIndex = ref<number | null>(null)
let observer: ResizeObserver | null = null

const CHART_VARS = [1, 2, 3, 4, 5].map(i => `var(--color-chart-${i})`)
const seriesColor = (index: number) => CHART_VARS[index % CHART_VARS.length]!
const DASHES = [undefined, '7 5', '2 5', '12 4 2 4', '12 6']
const seriesDash = (index: number) => DASHES[index % DASHES.length]
// 线尾名字前那一小段线样。
const SAMPLE = 16

function textWidth(text: string) {
  let width = 0
  for (const ch of text) width += ch.charCodeAt(0) > 127 ? 12 : 7
  return width
}

// 坐标轴上的金额：整数，一万以上写"1.2万"。
function axisMoney(value: number) {
  if (!props.money) return value.toLocaleString('zh-CN')
  const sign = value < 0 ? '−' : ''
  const abs = Math.abs(value)
  if (abs >= 10_000) return `${sign}¥${(abs / 10_000).toLocaleString('zh-CN', { maximumFractionDigits: 1 })}万`
  return `${sign}¥${abs.toLocaleString('zh-CN')}`
}

function tipValue(value: number) {
  return props.money ? yuanFixed(value) : value.toLocaleString('zh-CN', { maximumFractionDigits: 1 })
}

function niceStep(rough: number) {
  if (rough <= 0 || !Number.isFinite(rough)) return 1
  const base = 10 ** Math.floor(Math.log10(rough))
  const frac = rough / base
  const nice = frac <= 1 ? 1 : frac <= 2 ? 2 : frac <= 2.5 ? 2.5 : frac <= 5 ? 5 : 10
  return Math.max(1, nice * base)
}

const scale = computed(() => {
  const values = props.series.flatMap(s => s.values.filter(v => Number.isFinite(v)))
  if (!values.length || values.every(v => v === 0)) {
    return { min: 0, max: 100, ticks: [0, 25, 50, 75, 100] }
  }
  const rawMin = Math.min(...values)
  const rawMax = Math.max(...values)
  const low = rawMin >= 0 ? 0 : rawMin
  const high = rawMax <= 0 ? 0 : rawMax
  const step = niceStep((high - low) / 4)
  const min = rawMin >= 0 ? 0 : Math.floor(low / step) * step
  const max = rawMax <= 0 ? 0 : Math.ceil(high / step) * step
  const ticks: number[] = []
  for (let v = min; v <= max + step * 0.001; v += step) {
    ticks.push(Math.round(v * 1e6) / 1e6)
  }
  return { min, max: max === min ? min + step : max, ticks }
})

const yTicks = computed(() => scale.value.ticks.map(value => ({ value, text: axisMoney(value) })))

// 横轴最宽的那个日期。
const labelWidth = computed(() => Math.max(...props.categories.map(textWidth), 32))

const layout = computed(() => {
  const halfLabel = Math.ceil(labelWidth.value / 2)
  const maxYWidth = Math.max(...yTicks.value.map(t => textWidth(t.text)), 28)
  const left = Math.max(44, Math.ceil(maxYWidth) + 12, halfLabel)
  const right = Math.max(halfLabel, props.series.length > 1 ? 8 + SAMPLE + 4 + Math.max(...props.series.map(s => textWidth(s.name))) : 16)
  const top = 10
  const bottom = 24
  const width = Math.max(size.value.width, left + right + 40)
  const height = Math.max(size.value.height, top + bottom + 40)
  return {
    width,
    height,
    left,
    right,
    top,
    bottom,
    plotW: width - left - right,
    plotH: height - top - bottom
  }
})

function xOf(index: number) {
  const { left, plotW } = layout.value
  const n = props.categories.length
  if (n <= 1) return left + plotW / 2
  return left + (index / (n - 1)) * plotW
}

function yOf(value: number) {
  const { top, plotH } = layout.value
  const { min, max } = scale.value
  const safe = Number.isFinite(value) ? value : 0
  return top + (1 - (safe - min) / (max - min)) * plotH
}

const xTicks = computed(() => {
  const list = props.categories
  const n = list.length
  if (!n) return []
  // 每个日期都对着自己那一格居中，间隔处处一样，头尾不会挤。
  const maxLabelW = labelWidth.value + 24
  const maxVisible = Math.max(2, Math.floor(layout.value.plotW / maxLabelW))
  const indices: number[] = []
  if (n <= maxVisible) {
    for (let i = 0; i < n; i++) indices.push(i)
  } else {
    const step = Math.ceil((n - 1) / (maxVisible - 1))
    for (let i = 0; i < n; i += step) indices.push(i)
    const last = indices.at(-1) ?? 0
    if (last !== n - 1 && xOf(n - 1) - xOf(last) >= maxLabelW) indices.push(n - 1)
  }
  return indices.map(i => ({
    index: i,
    x: xOf(i),
    label: list[i]!
  }))
})

const lines = computed(() => props.series.map((s, si) => {
  const points = props.categories.map((_, i) => ({ x: xOf(i), y: yOf(s.values[i] ?? 0) }))
  const d = points.map((p, i) => `${i ? 'L' : 'M'}${p.x.toFixed(1)} ${p.y.toFixed(1)}`).join(' ')
  return { name: s.name, color: seriesColor(si), dash: seriesDash(si), points, d }
}))

// 名字对着各自的线尾；几条线收在一起时上下错开。
const endLabels = computed(() => {
  if (props.series.length < 2 || !props.categories.length) return []
  const { top, plotH } = layout.value
  const ends = lines.value.map(line => line.points.at(-1)!)
  const ys = spreadLabels(ends.map(p => p.y), 16, top, top + plotH)
  return lines.value.map((line, i) => ({ name: line.name, color: line.color, dash: line.dash, x: ends[i]!.x + 8, y: ys[i]! }))
})

const singlePoint = computed(() => props.categories.length === 1)

const active = computed(() => {
  const idx = activeIndex.value
  if (idx === null || idx < 0 || idx >= props.categories.length) return null
  const x = xOf(idx)
  const flipLeft = x > layout.value.left + layout.value.plotW * 0.55
  return {
    index: idx,
    x,
    category: props.categories[idx]!,
    rows: props.series.map((s, si) => ({
      name: s.name,
      color: seriesColor(si),
      dash: seriesDash(si),
      value: tipValue(s.values[idx] ?? 0),
      y: yOf(s.values[idx] ?? 0)
    })),
    style: flipLeft
      ? { right: `${Math.max(8, layout.value.width - x + 12)}px`, top: `${layout.value.top}px` }
      : { left: `${Math.min(layout.value.width - 140, x + 12)}px`, top: `${layout.value.top}px` }
  }
})

function updatePointer(event: PointerEvent) {
  const el = plotRef.value
  const n = props.categories.length
  if (!el || !n) return
  const rect = el.getBoundingClientRect()
  if (!rect.width) return
  const relX = event.clientX - rect.left
  if (n === 1) {
    activeIndex.value = 0
    return
  }
  const ratio = Math.min(1, Math.max(0, (relX - layout.value.left) / layout.value.plotW))
  activeIndex.value = Math.round(ratio * (n - 1))
}

function clearPointer() {
  activeIndex.value = null
}

onMounted(() => {
  const el = plotRef.value
  if (!el) return
  const rect = el.getBoundingClientRect()
  if (rect.width && rect.height) size.value = { width: rect.width, height: rect.height }
  let frame = 0
  observer = new ResizeObserver((entries) => {
    const box = entries[0]?.contentRect
    if (!box?.width || !box.height) return
    cancelAnimationFrame(frame)
    frame = requestAnimationFrame(() => {
      size.value = { width: box.width, height: box.height }
    })
  })
  observer.observe(el)
})

watch(() => props.categories, () => {
  activeIndex.value = null
})

onBeforeUnmount(() => {
  observer?.disconnect()
  observer = null
})
</script>

<template>
  <div role="img" :aria-label="label" class="flex h-64 w-full flex-col select-none" data-testid="report-chart">
    <div
      ref="plotRef"
      class="relative min-h-0 flex-1 touch-pan-y"
      @pointermove="updatePointer"
      @pointerdown="updatePointer"
      @pointerleave="clearPointer"
    >
      <svg
        :viewBox="`0 0 ${layout.width} ${layout.height}`"
        class="block size-full overflow-visible"
        aria-hidden="true"
      >
        <g v-for="tick in yTicks" :key="tick.value">
          <line
            :x1="layout.left"
            :x2="layout.width - layout.right"
            :y1="yOf(tick.value)"
            :y2="yOf(tick.value)"
            stroke="var(--chart-grid)"
            stroke-width="1"
          />
          <text
            :x="layout.left - 8"
            :y="yOf(tick.value)"
            text-anchor="end"
            dominant-baseline="middle"
            fill="var(--ui-text-muted)"
            class="text-xs tabular-nums"
          >{{ tick.text }}</text>
        </g>

        <text
          v-for="tick in xTicks"
          :key="tick.index"
          :x="tick.x"
          :y="layout.height - 6"
          text-anchor="middle"
          fill="var(--ui-text-muted)"
          class="text-xs tabular-nums"
        >{{ tick.label }}</text>

        <line
          v-if="active"
          :x1="active.x"
          :x2="active.x"
          :y1="layout.top"
          :y2="layout.top + layout.plotH"
          stroke="var(--ui-text-dimmed)"
          stroke-width="1"
        />

        <template v-for="line in lines" :key="line.name">
          <path
            v-if="line.points.length > 1"
            :d="line.d"
            fill="none"
            :stroke="line.color"
            stroke-width="2"
            :stroke-dasharray="line.dash"
            :stroke-linecap="line.dash ? 'butt' : 'round'"
            stroke-linejoin="round"
          />
          <circle
            v-if="singlePoint && line.points[0]"
            :cx="line.points[0].x"
            :cy="line.points[0].y"
            r="4"
            :fill="line.color"
            stroke="var(--color-page)"
            stroke-width="2"
          />
        </template>

        <g v-for="end in endLabels" :key="end.name" data-testid="chart-end-label">
          <line :x1="end.x" :x2="end.x + SAMPLE" :y1="end.y" :y2="end.y" :stroke="end.color" stroke-width="2" :stroke-dasharray="end.dash" />
          <text :x="end.x + SAMPLE + 4" :y="end.y" dominant-baseline="middle" fill="var(--ui-text)" class="text-xs">{{ end.name }}</text>
        </g>

        <template v-if="active">
          <circle
            v-for="row in active.rows"
            :key="row.name"
            :cx="active.x"
            :cy="row.y"
            r="4"
            :fill="row.color"
            stroke="var(--color-page)"
            stroke-width="2"
          />
        </template>
      </svg>

      <div
        v-if="active"
        class="pointer-events-none absolute z-10 rounded-card bg-page px-3 py-2 text-xs whitespace-nowrap shadow-lift"
        :style="active.style"
        aria-hidden="true"
      >
        <div class="mb-1 text-dimmed tabular-nums">{{ active.category }}</div>
        <div v-for="row in active.rows" :key="row.name" class="flex items-center gap-2">
          <svg :width="SAMPLE" height="2" class="shrink-0"><line x1="0" :x2="SAMPLE" y1="1" y2="1" :stroke="row.color" stroke-width="2" :stroke-dasharray="row.dash" /></svg>
          <span class="font-semibold text-default tabular-nums">{{ row.value }}</span>
          <span class="text-muted">{{ row.name }}</span>
        </div>
      </div>
    </div>
  </div>
</template>
