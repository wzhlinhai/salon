<script setup lang="ts">
import { blockPath, kindOf, segmentsOf } from '~/utils/colorDay'

// 项目的记号：和「今天」画面同一种颜色、同一种形状，剪是斜底，染是圆底，烫是波浪，护理是圆角。
// 放在写项目名的字旁边，名字本身已经说清楚了，读屏跳过。传 minutes 时长度按时间（项目表），不传是一个小方块；scale 放大（收银列表行首）；hollow 只画一圈边，表示还没开始做。
const props = defineProps<{ ids: string[], minutes?: number, goods?: boolean, scale?: number, hollow?: boolean }>()

const { kinds } = useItemKinds()
const segments = computed(() => segmentsOf(props.ids.map(id => ({ kind: kindOf(kinds.value, id), minutes: 0 }))).segments)
const width = computed(() => props.minutes === undefined ? 18 : Math.max(10, props.minutes))
const HEIGHT = 18
const clip = useId()
const bands = computed(() => {
  let y = 0
  return segments.value.map((segment) => {
    const band = { y, h: HEIGHT * segment.share, fill: props.goods ? 'var(--color-goods)' : `var(--color-${segment.kind})` }
    y += band.h
    return band
  })
})
// 四种形状都是给竖着的大块画的，缩小时按比例画了再缩，角和波浪不会比块还大。
const path = computed(() => props.goods ? blockPath('care', width.value * 4, HEIGHT * 4) : blockPath(kindOf(kinds.value, props.ids[0]), width.value * 4, HEIGHT * 4, 16))
</script>

<template>
  <svg :width="width * (scale ?? 1)" :height="HEIGHT * (scale ?? 1)" :viewBox="`0 0 ${width} ${HEIGHT}`" class="shrink-0" aria-hidden="true">
    <clipPath :id="clip"><path :d="path" transform="scale(0.25)" /></clipPath>
    <g :clip-path="`url(#${clip})`"><rect v-for="(band, i) in bands" :key="i" :y="band.y" :width="width" :height="band.h + 0.5" :fill="band.fill" /></g>
    <path v-if="hollow" :d="path" :transform="`translate(2 2) scale(${(width - 4) / width / 4} ${(HEIGHT - 4) / HEIGHT / 4})`" fill="var(--color-page)" />
  </svg>
</template>
