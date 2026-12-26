<script setup lang="ts">
// 读取出错：原地写哪里没读出来、一句原因，右边「重试」。
// 不放插画，也不只弹一条提示就留一块空白。
defineProps<{ title: string, hint?: string }>()
defineEmits<{ retry: [] }>()
</script>

<template>
  <div class="flex items-center gap-3 py-2" role="alert" data-testid="load-error">
    <div class="min-w-0">
      <p class="text-base font-medium text-error">{{ title }}</p>
      <p v-if="hint" class="text-meta text-dimmed">{{ hint }}</p>
    </div>
    <UButton color="neutral" variant="ghost" size="sm" class="shrink-0" @click="$emit('retry')">重试</UButton>
  </div>
</template>
