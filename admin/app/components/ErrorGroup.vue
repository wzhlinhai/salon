<script setup lang="ts">
// 一页好几块各读各的。三块以上都没读到时合成最上面一条、一个「重试」，没读到的块连标题一起收起，读到的照常显示。
const entries = shallowRef<LoadErrorEntry[]>([])
provide(errorGroupKey, {
  add: entry => void (entries.value = [...entries.value, entry]),
  remove: entry => void (entries.value = entries.value.filter(row => row !== entry))
})
const merged = computed(() => entries.value.length >= 3)

function retryAll() {
  for (const entry of entries.value) entry.retry()
}
</script>

<template>
  <div :class="merged && 'merged'">
    <LoadError v-if="merged" class="mb-8" title="多项内容加载失败" :hint="entries[0]?.hint()" data-merged @retry="retryAll" />
    <slot />
  </div>
</template>

<style scoped>
.merged :deep(section:has([data-whole])), .merged :deep([data-whole]) { display: none; }
</style>
