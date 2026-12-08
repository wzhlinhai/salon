<script setup lang="ts">
import { parseAiText } from '~/utils/aiText'

// AI 回话正文：加粗、列表、换行用 Vue 节点画（不用 v-html，回话里可能带顾客的原话）。
const props = defineProps<{ text: string }>()
const blocks = computed(() => parseAiText(props.text))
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
