<script setup lang="ts">
import type { SpotArtName } from '~/utils/art'

// 列表与内容块的状态切换：首次加载骨架 → 出错原地重试 → 空状态 → 正文（有数据时刷新保留旧内容）。
withDefaults(defineProps<{
  loading: boolean
  error?: string
  empty?: boolean
  rows?: number
  errorTitle?: string
  emptyTitle?: string
  emptyHint?: string
  emptyArt?: SpotArtName
  emptyClass?: string
  emptyTestid?: string
}>(), { rows: 5, errorTitle: '加载失败' })

defineEmits<{ retry: [] }>()
</script>

<template>
  <ListSkeleton v-if="loading && empty" :rows="rows" />
  <LoadError v-else-if="error && empty" :title="errorTitle" :hint="error" @retry="$emit('retry')" />
  <template v-else-if="empty">
    <slot name="empty">
      <EmptyState v-if="emptyTitle" :title="emptyTitle" :hint="emptyHint" :art="emptyArt" :class="emptyClass" :data-testid="emptyTestid ?? 'empty-state'">
        <slot name="empty-action" />
      </EmptyState>
    </slot>
  </template>
  <slot v-else />
</template>
