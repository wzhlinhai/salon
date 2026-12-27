<script setup lang="ts">
import type { components } from '~/utils/api'

// 一格提成写成什么：几成、每次几元，或者分档。
const props = defineProps<{ value: components['schemas']['Cell'] }>()
const plain = computed(() => {
  if (props.value.percent !== undefined) return `${Number(props.value.percent)}%`
  if (props.value.fixed_amount !== undefined) return `固定 ${yuan(props.value.fixed_amount)}`
  return props.value.tiers ? '' : '不计'
})
</script>

<template>
  <span v-if="plain" class="font-medium">{{ plain }}</span>
  <span v-else class="block">
    <span v-for="level in value.tiers!.levels" :key="level.from" class="block font-medium"><span class="font-normal text-muted">满 {{ yuan(level.from) }}</span> {{ Number(level.percent) }}%</span>
    <span class="block text-meta text-dimmed">{{ value.tiers!.mode === 'whole' ? '整笔按到达的档算' : '每段按各自的档算' }}</span>
  </span>
</template>
