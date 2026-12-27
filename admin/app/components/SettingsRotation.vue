<script setup lang="ts">
// 轮牌：先是有哪几条队列、谁在里面，再是怎么轮。
const { settings } = useSettingsPage()
const halfByItem = computed(() => settings.value.find(s => s.key === 'rotation_half_rule')?.value === 'by_item')
</script>

<template>
  <div class="space-y-11">
    <RotationQueues :half-by-item="halfByItem" />
    <SettingBlock class="max-w-180" section="rotation" block="rotation" title="轮牌规则" />
  </div>
</template>
