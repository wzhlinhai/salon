<script setup lang="ts">
import type { components } from '~/utils/api'

// 门店设置的一行属性行（DESIGN.md 属性行，样稿 16）：左边名字和一句说明，右边现在的值、从哪天起、已安排的改动，最右「修改」。
// 搜索结果里同样的行，左边名字后面标上所在的组。
defineProps<{ setting: components['schemas']['Setting'], editable: boolean, groupLabel?: string }>()
defineEmits<{ edit: [] }>()
</script>

<template>
  <div :data-setting="setting.key" class="flex flex-wrap items-start gap-x-6 gap-y-1 py-3 text-sm">
    <div class="min-w-0 flex-1 basis-full md:basis-0">
      <p class="font-medium">
        {{ setting.label }}<span v-if="groupLabel" class="ms-2 font-normal text-meta text-muted" data-testid="setting-group-label">{{ groupLabel }}</span>
      </p>
      <p class="text-meta text-pretty text-muted">{{ setting.hint }}</p>
    </div>
    <div class="flex-1 md:w-64 md:flex-none md:text-right">
      <p :class="setting.is_default ? 'text-muted' : 'font-medium text-default'">{{ settingValueText(setting, setting.value) }}</p>
      <p class="text-meta" :class="setting.is_default ? 'text-dimmed' : 'text-muted'">{{ setting.is_default ? '系统默认' : `${setting.effective_from} 起` }}</p>
      <p v-for="u in setting.upcoming" :key="u.effective_from" class="mt-1 text-meta text-muted">
        <span class="tag bg-tag-yellow">已安排</span>
        {{ u.effective_from }} 起改为 {{ settingValueText(setting, u.value) }}{{ u.is_default ? '（系统默认）' : '' }}
      </p>
    </div>
    <div v-if="editable" class="flex w-14 justify-end">
      <UButton size="sm" color="neutral" variant="ghost" @click="$emit('edit')">修改</UButton>
    </div>
  </div>
</template>
