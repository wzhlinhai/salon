<script setup lang="ts">
import { parseAiText, type Line } from '~/utils/aiText'

// AI 回话正文：加粗、列表、表格、换行用 Vue 节点画（不用 v-html，回话里可能带顾客的原话）。
const props = defineProps<{ text: string }>()
const blocks = computed(() => parseAiText(props.text))

// 表格里短的字不折行，放不下就横着滚；长的（备注之类）才折行。
const short = (cell: Line) => cell.reduce((sum, seg) => sum + seg.text.length, 0) <= 12
</script>

<template>
  <div class="space-y-2 text-sm leading-relaxed text-pretty">
    <template v-for="(block, b) in blocks" :key="b">
      <p v-if="block.kind === 'p'" class="whitespace-pre-wrap">
        <template v-for="(line, l) in block.lines" :key="l">
          <br v-if="l">
          <template v-for="(seg, s) in line" :key="s">
            <strong v-if="seg.bold" class="font-semibold">{{ seg.text }}</strong>
            <template v-else>{{ seg.text }}</template>
          </template>
        </template>
      </p>
      <!-- 面板窄、列多时表格自己横着滚，不撑宽对话；键盘也能滚。 -->
      <div v-else-if="block.kind === 'table'" class="overflow-x-auto" tabindex="0" role="group" aria-label="表格" data-testid="ai-table">
        <table class="data-table">
          <thead>
            <tr>
              <th v-for="(cell, c) in block.head" :key="c" scope="col" class="whitespace-nowrap" :class="block.end[c] ? 'text-right' : 'text-left'"><template v-for="(seg, s) in cell" :key="s">{{ seg.text }}</template></th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="(row, r) in block.rows" :key="r">
              <td v-for="(cell, c) in row" :key="c" :class="[block.end[c] && 'text-right', short(cell) ? 'whitespace-nowrap' : 'min-w-40']">
                <template v-for="(seg, s) in cell" :key="s">
                  <strong v-if="seg.bold" class="font-semibold">{{ seg.text }}</strong>
                  <template v-else>{{ seg.text }}</template>
                </template>
              </td>
            </tr>
          </tbody>
        </table>
      </div>
      <component :is="block.kind" v-else :start="block.kind === 'ol' && block.start !== 1 ? block.start : undefined" class="space-y-1 ps-5" :class="block.kind === 'ol' ? 'list-decimal' : 'list-disc'">
        <li v-for="(item, i) in block.items" :key="i" class="whitespace-pre-wrap">
          <template v-for="(seg, s) in item" :key="s">
            <strong v-if="seg.bold" class="font-semibold">{{ seg.text }}</strong>
            <template v-else>{{ seg.text }}</template>
          </template>
        </li>
      </component>
    </template>
  </div>
</template>
