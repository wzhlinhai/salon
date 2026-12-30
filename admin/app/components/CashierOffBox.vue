<script setup lang="ts">
import type { components } from '~/utils/api'

// 不进钱箱的收款方式，和没记收款方式的那几笔。今日现场收款和日结共用。
defineProps<{ lines: components['schemas']['MethodAmount'][], unrecorded: components['schemas']['UnrecordedSales'] }>()
</script>

<template>
  <dl v-if="lines.length || unrecorded.count" class="mt-3 text-base">
    <div v-for="line in lines" :key="line.method" class="flex min-h-11 items-center justify-between border-t border-line" :data-method="line.method"><dt class="text-muted">{{ line.label }}</dt><dd class="text-muted tabular-nums">{{ yuanFixed(line.amount) }}</dd></div>
    <div v-if="unrecorded.count" class="flex min-h-11 items-center justify-between border-t border-line"><dt>未记录收款方式 {{ unrecorded.count }} 笔</dt><dd class="tabular-nums">{{ yuanFixed(unrecorded.amount) }}</dd></div>
  </dl>
</template>
