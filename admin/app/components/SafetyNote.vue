<script setup lang="ts">
import type { components } from '~/utils/api'

// 顾客的安全提醒：一条一行，写明是什么、备注怎么说。过敏用红色，其余墨色。没有就什么都不出。
defineProps<{ labels: components['schemas']['Customer']['active_safety_labels'] | undefined }>()
</script>

<template>
  <ul v-if="labels?.length" class="space-y-1 text-sm" aria-label="安全提醒" data-testid="safety-note">
    <li v-for="label in labels" :key="label.id" class="flex items-start gap-1.5" :class="label.kind === 'allergy' && 'text-error'">
      <UIcon name="i-lucide-triangle-alert" class="mt-0.5 size-4 shrink-0" aria-hidden="true" />
      <span class="min-w-0 whitespace-pre-wrap wrap-anywhere">{{ safetyLabelText(label) }}</span>
    </li>
  </ul>
</template>
