<script setup lang="ts">
// 这一页最常按的那个按钮（开单、新建预约、补卡）。电脑上待在写它的地方；手机上搬到底栏上面一条，拇指够得着。
// 一页只放一个；占满整屏的单子也用这条放「待收」和「结账」。
const phone = usePhone()
</script>

<template>
  <Teleport defer to="#phone-action" :disabled="!phone">
    <slot />
  </Teleport>
</template>
