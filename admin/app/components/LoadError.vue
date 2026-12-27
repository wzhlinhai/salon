<script setup lang="ts">
// 读取出错：原地写哪里没读出来、一句原因，右边「重试」。
// 不放插画，也不只弹一条提示就留一块空白。
// whole：这一块整个没读到。放在 ErrorGroup 里时，坏的块多了由它合成一条。
const props = defineProps<{ title: string, hint?: string, whole?: boolean }>()
const emit = defineEmits<{ retry: [] }>()

const group = inject(errorGroupKey, null)
if (group && props.whole) {
  const entry = { hint: () => props.hint ?? '', retry: () => emit('retry') }
  onMounted(() => group.add(entry))
  onBeforeUnmount(() => group.remove(entry))
}
</script>

<template>
  <div class="flex items-center gap-3 py-2" role="alert" data-testid="load-error" :data-whole="whole || undefined">
    <div class="min-w-0">
      <p class="text-base font-medium text-error">{{ title }}</p>
      <p v-if="hint" class="text-meta text-dimmed">{{ hint }}</p>
    </div>
    <UButton color="neutral" variant="ghost" size="sm" class="shrink-0" @click="emit('retry')">重试</UButton>
  </div>
</template>
