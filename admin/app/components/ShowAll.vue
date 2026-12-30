<script setup lang="ts">
// 长列表默认只列几条，点开看全部；全站的「展开全部 N 个」都用这一份。不超过那几条时什么都不画。
// more：后面还没读完，数不出总数，写「展开更多」。
defineProps<{ total: number, short: number, unit: string, more?: boolean }>()
const all = defineModel<boolean>({ default: false })
</script>

<template>
  <button v-if="total > short" type="button" class="unfold mt-2 tabular-nums" :aria-expanded="all" data-testid="show-all" @click="all = !all">{{ all ? '收起' : more ? '展开更多' : `展开全部 ${countText(total)} ${unit}` }}</button>
</template>
