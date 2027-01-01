<script setup lang="ts" generic="K extends string">
// 列表上方的视图页签：只有字，当前视图墨色，其余灰字，不画底。
// small 是标题旁边的小号，和旁边的灰字同一档。
// track 是放进浅灰槽里的样子，选中的变白（经营、顾客名册），框标题旁边的再加 small。
// count 不传或是 0 就不显示数字；hint 是悬停提示。testid 给了就按 `${testid}-${key}` 标每个页签，数字标 `${testid}-count`。
defineProps<{ items: { key: K, label: string, count?: number | null, hint?: string }[], label: string, testid?: string, small?: boolean, track?: boolean }>()
const model = defineModel<K>({ required: true })
</script>

<template>
  <div class="flex flex-wrap items-center" :class="track ? 'w-fit gap-x-0.5 rounded-bubble bg-fill p-0.5' : small ? 'gap-x-4' : 'gap-x-5'" role="group" :aria-label="label">
    <button
      v-for="v in items"
      :key="v.key"
      type="button"
      class="inline-flex items-center gap-1 transition-colors"
      :class="[track ? ['tap-area rounded-full', small ? 'min-h-7 px-3 text-meta' : 'min-h-8 px-4 text-sm'] : small ? 'tap-area rounded-md text-meta' : 'min-h-8 rounded-md py-1 text-sm', model === v.key ? ['font-medium text-highlighted', track && 'bg-page shadow-picked'] : 'text-muted hover:text-default']"
      :aria-pressed="model === v.key"
      :data-filter="v.key"
      :data-testid="testid ? `${testid}-${v.key}` : undefined"
      :title="v.hint || undefined"
      @click="model = v.key"
    >
      {{ v.label }}<span v-if="v.count !== undefined && v.count !== 0" class="text-meta font-normal text-muted tabular-nums" :data-testid="testid ? `${testid}-count` : undefined">{{ v.count?.toLocaleString('zh-CN') ?? '' }}</span>
    </button>
  </div>
</template>
