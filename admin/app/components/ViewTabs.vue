<script setup lang="ts" generic="K extends string">
// 列表上方的视图页签：只有字，当前视图墨色，其余灰字，不画底。
// count 不传就不显示数字；hint 是悬停提示。testid 给了就按 `${testid}-${key}` 标每个页签，数字标 `${testid}-count`。
defineProps<{ items: { key: K, label: string, count?: number | null, hint?: string }[], label: string, testid?: string }>()
const model = defineModel<K>({ required: true })
</script>

<template>
  <div class="flex flex-wrap items-center gap-x-5" role="group" :aria-label="label">
    <button
      v-for="v in items"
      :key="v.key"
      type="button"
      class="inline-flex min-h-8 items-center gap-1 rounded-md py-1 text-sm transition-colors"
      :class="model === v.key ? 'font-medium text-highlighted' : 'text-muted hover:text-default'"
      :aria-pressed="model === v.key"
      :data-filter="v.key"
      :data-testid="testid ? `${testid}-${v.key}` : undefined"
      :title="v.hint || undefined"
      @click="model = v.key"
    >
      {{ v.label }}<span v-if="v.count !== undefined" class="text-meta font-normal text-muted tabular-nums" :data-testid="testid ? `${testid}-count` : undefined">{{ v.count?.toLocaleString('zh-CN') ?? '' }}</span>
    </button>
  </div>
</template>
