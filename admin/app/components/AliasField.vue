<script setup lang="ts">
// 别名（#618）：店里平时的叫法，例如「张姐」「大波浪」「阿峰」。搜索和 AI 认人认项目时都会用。
// 回车或逗号加一个；最多 10 个、每个最多 20 字，和正式名称一样的不存（后端整理）。
const aliases = defineModel<string[]>({ required: true })
defineProps<{ placeholder?: string }>()
</script>

<template>
  <UFormField label="别名" hint="选填" description="店里平时怎么叫，回车加一个；搜索和 AI 都认">
    <UInputTags
      v-model="aliases"
      :placeholder="placeholder ?? '例如：张姐'"
      :max-length="20"
      :max="10"
      :delimiter="/[,，、]/"
      add-on-blur
      add-on-paste
      aria-label="别名"
      data-testid="alias-input"
      class="w-full"
    />
  </UFormField>
</template>
