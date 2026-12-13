<script setup lang="ts">
// 弹窗底部（DESIGN.md 详情、弹窗和提示）：靠右，"取消"描边在左，主操作实心在右；左边可以放一句状态（"已选 3 个"）。
// before：紧挨在「取消」前面的一小段，例如开单的合计金额（样稿 18）。
// cancelLabel：危险确认里写成「不撤了」这类话（样稿 21）。
withDefaults(defineProps<{ cancelLabel?: string }>(), { cancelLabel: '取消' })
const emit = defineEmits<{ cancel: [] }>()
</script>

<template>
  <div class="flex w-full flex-wrap items-center justify-end gap-x-2 gap-y-3">
    <div v-if="$slots.leading" class="me-auto min-w-0">
      <slot name="leading" />
    </div>
    <!-- 按钮不让左边那句挤窄：放不下一行时按钮整组折到下一行靠右，按钮上的字不竖着排。 -->
    <div class="flex shrink-0 items-center gap-2">
      <slot name="before" />
      <UButton color="neutral" variant="outline" @click="emit('cancel')">{{ cancelLabel }}</UButton>
      <slot />
    </div>
  </div>
</template>
