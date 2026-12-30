<script setup lang="ts">
// 原位展开和收起（DESIGN.md「动效」）：包住带 v-if 的那一块，下面的内容跟着让开、收回来；快速连点从当前高度接着走。
// over：盖在上面的灰底面（日历、「更多」、员工格），展开各有各的样子，收起统一淡出。
// 收起途中不再接点击和键盘，免得同一下操作提交两次。
defineProps<{ over?: boolean }>()
</script>

<template>
  <Transition :name="over ? 'pane' : 'fold'" type="transition" @before-leave="el => (el as HTMLElement).inert = true" @leave-cancelled="el => (el as HTMLElement).inert = false">
    <slot />
  </Transition>
</template>
