<script setup lang="ts">
import type { SkillProposal } from '~/utils/storeSkills'

// 门店流程的一行：收着时是名称和什么时候用，点开在原处看流程；样子和今天页的待处理一致。
defineProps<{ item: SkillProposal, open: boolean, meta?: string }>()
defineEmits<{ toggle: [] }>()
</script>

<template>
  <li class="-mx-3 rounded-md" :class="open ? 'bg-row-hover' : 'hover:bg-row-hover'" :data-skill-proposal="item.id" :data-skill-status="item.status">
    <button type="button" class="flex w-full cursor-pointer items-start gap-4 px-3 py-2.5 text-start" :aria-expanded="open" data-testid="skill-toggle" @click="$emit('toggle')">
      <span class="min-w-0 flex-1">
        <strong class="block text-base font-medium text-pretty">{{ item.title }}</strong>
        <span class="block text-meta text-muted text-pretty">{{ item.summary }}</span>
      </span>
      <span v-if="meta" class="shrink-0 pt-0.5 text-meta text-muted tabular-nums">{{ meta }}</span>
      <UIcon name="i-lucide-chevron-down" class="mt-1 size-4 shrink-0 text-dimmed transition-transform motion-reduce:transition-none" :class="open && 'rotate-180'" aria-hidden="true" />
    </button>
    <FoldBox>
      <div v-if="open" class="space-y-3 px-3 pt-1 pb-4">
        <p class="text-sm break-words whitespace-pre-wrap" data-testid="skill-body">{{ item.body }}</p>
        <slot />
        <div v-if="$slots.actions" class="flex flex-wrap items-center gap-2">
          <slot name="actions" />
        </div>
      </div>
    </FoldBox>
  </li>
</template>
