<script setup lang="ts">
// 登录页左边的一面「今天」：一行一位发型师，时间往右走。竖线是现在，左边是做完的和正在做的，右边是约好的。纯装饰，读屏跳过。
const NOW = 520
const GAP = 14
const rows: { fill: string, to: number }[][] = [
  [{ fill: 'settled', to: 150 }, { fill: 'settled', to: 330 }, { fill: 'serving', to: 610 }, { fill: 'booked', to: 860 }, { fill: 'open', to: 1100 }],
  [{ fill: '', to: 60 }, { fill: 'settled', to: 420 }, { fill: '', to: 640 }, { fill: 'booked', to: 1000 }, { fill: 'booked', to: 1200 }],
  [{ fill: 'settled', to: 240 }, { fill: 'serving', to: 760 }, { fill: 'open', to: 960 }, { fill: '', to: 1200 }],
  [{ fill: 'settled', to: 90 }, { fill: 'settled', to: 300 }, { fill: '', to: 380 }, { fill: 'serving', to: 580 }, { fill: 'booked', to: 1040 }, { fill: 'booked', to: 1200 }],
  [{ fill: '', to: 180 }, { fill: 'settled', to: 480 }, { fill: 'booked', to: 820 }, { fill: 'open', to: 1140 }],
  [{ fill: 'settled', to: 360 }, { fill: 'serving', to: 690 }, { fill: 'booked', to: 900 }, { fill: 'booked', to: 1200 }]
]
const blocks = rows.flatMap((row, y) => row.map((block, i) => ({ ...block, x: row[i - 1]?.to ?? -40, y: y * 156 - 10 })).filter(block => block.fill))
</script>

<template>
  <svg viewBox="0 0 900 900" preserveAspectRatio="xMidYMid slice" class="bg-side" aria-hidden="true">
    <template v-for="(block, i) in blocks" :key="i">
      <rect
        :x="block.x + GAP / 2" :y="block.y + GAP / 2" :width="block.to - block.x - GAP" :height="156 - GAP" rx="16"
        :fill="block.fill === 'open' ? 'var(--color-page)' : `var(--color-${block.fill})`"
      />
    </template>
    <line :x1="NOW" :x2="NOW" y1="0" y2="900" stroke="var(--color-ink)" stroke-width="2" />
  </svg>
</template>
