<script setup lang="ts">
import type { components } from '~/utils/api'

// 顾客的安全提醒：一条一行，写明是什么、备注怎么说。过敏用红色，其余墨色。没有就什么都不出。
// chemical：这次要烫染。读到了资料又没记过敏时，补一句先问清楚；没读到的由页面写加载失败，这里不猜。
const props = defineProps<{ labels: components['schemas']['Customer']['active_safety_labels'] | undefined, chemical?: boolean }>()
const ask = computed(() => props.chemical && !!props.labels && !props.labels.some(label => label.kind === 'allergy'))
</script>

<template>
  <ul v-if="labels?.length || ask" class="space-y-1 text-sm" aria-label="安全提醒" data-testid="safety-note">
    <li v-for="label in labels" :key="label.id" class="flex items-start gap-1.5" :class="label.kind === 'allergy' && 'text-error'">
      <UIcon name="i-lucide-triangle-alert" class="mt-0.5 size-4 shrink-0" aria-hidden="true" />
      <span class="min-w-0 whitespace-pre-wrap wrap-anywhere">{{ safetyLabelText(label) }}</span>
    </li>
    <li v-if="ask" class="flex items-start gap-1.5" data-testid="ask-allergy">
      <UIcon name="i-lucide-triangle-alert" class="mt-0.5 size-4 shrink-0" aria-hidden="true" />{{ ASK_ALLERGY }}
    </li>
  </ul>
</template>
