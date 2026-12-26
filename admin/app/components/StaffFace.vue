<script setup lang="ts">
import { surname } from '~/utils/surname'

// 员工头像。还没有照片，先放灰底姓氏；将来有照片只改这里。大小和圆角由使用方的 class 定。
defineProps<{ name: string }>()
</script>

<template>
  <span class="grid shrink-0 place-items-center overflow-hidden bg-fill font-medium text-(--color-now) select-none" aria-hidden="true">{{ surname(name) }}</span>
</template>
