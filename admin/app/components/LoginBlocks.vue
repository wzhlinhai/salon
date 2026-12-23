<script setup lang="ts">
import { blockPath, type ItemKind } from '~/utils/colorDay'

// 登录页的一面色块：一天的店里，四位发型师、四种项目。纯装饰，读屏跳过。
const blocks: { kind: ItemKind, x: number, y: number, h: number }[] = [
  { kind: 'cut', x: 0, y: -40, h: 330 }, { kind: 'dye', x: 0, y: 304, h: 560 },
  { kind: 'perm', x: 204, y: -40, h: 620 }, { kind: 'cut', x: 204, y: 594, h: 270 },
  { kind: 'care', x: 408, y: -120, h: 370 }, { kind: 'cut', x: 408, y: 264, h: 250 }, { kind: 'perm', x: 408, y: 528, h: 336 },
  { kind: 'dye', x: 612, y: -40, h: 500 }, { kind: 'care', x: 612, y: 474, h: 390 }
]
</script>

<template>
  <svg viewBox="0 0 802 800" preserveAspectRatio="xMidYMid slice" aria-hidden="true">
    <path v-for="(block, i) in blocks" :key="i" :d="blockPath(block.kind, 190, block.h, 14)" :transform="`translate(${block.x} ${block.y})`" :fill="`var(--color-${block.kind})`" />
  </svg>
</template>
