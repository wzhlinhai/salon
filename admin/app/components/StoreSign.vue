<!-- 登录页的整块招牌：NICE、菱形 N、SALON，下面「奈丝造型」四个字拉开到同宽。位置照店主给的原图（1248 宽）量的，跟着外框缩放。
     和 StoreLogo 一样只属于这一家店，开第二家店前要改成按门店上传。 -->
<template>
  <svg viewBox="140 235 972 402" fill="currentColor" role="img" aria-label="NICE SALON 奈丝造型" data-testid="store-sign">
    <StoreLogo x="488" y="235.5" width="272" height="272" />
    <g class="font-sans" aria-hidden="true">
      <text v-for="[letter, x] in LATIN" :key="x" :x="x" y="405" font-size="94" text-anchor="middle">{{ letter }}</text>
      <text v-for="[word, x] in HAN" :key="x" :x="x" y="624" font-size="92" text-anchor="middle">{{ word }}</text>
    </g>
  </svg>
</template>

<script setup lang="ts">
// 每个字的中线。
const LATIN = [['N', 174], ['I', 248], ['C', 326], ['E', 421], ['S', 813], ['A', 876], ['L', 938], ['O', 1005], ['N', 1080]] as const
const HAN = [['奈', 186], ['丝', 478], ['造', 771], ['型', 1064]] as const
</script>
