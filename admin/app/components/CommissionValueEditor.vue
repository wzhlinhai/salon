<script setup lang="ts">
import type { components } from '~/utils/api'

export interface CommissionValue {
  kind: 'none' | 'percent' | 'fixed_amount' | 'tiers'
  amount: string
  mode: 'whole' | 'progressive'
  levels: components['schemas']['TierLevel'][]
}

const value = defineModel<CommissionValue>({ required: true })
const props = defineProps<{ tiers?: boolean }>()
const kinds = computed(() => [
  ...(props.tiers ? [{ label: '不计', value: 'none' }] : []),
  { label: '比例', value: 'percent' },
  { label: '固定金额', value: 'fixed_amount' },
  ...(props.tiers ? [{ label: '阶梯', value: 'tiers' }] : [])
])
</script>

<template>
  <div class="space-y-2 text-start">
    <div class="flex items-center gap-2">
      <USelect v-model="value.kind" aria-label="数值类型" :items="kinds" class="w-26" />
      <UInput v-if="value.kind === 'percent' || value.kind === 'fixed_amount'" v-model="value.amount" :aria-label="value.kind === 'percent' ? '比例' : '固定金额'" inputmode="decimal" class="w-20">
        <template #trailing>{{ value.kind === 'percent' ? '%' : '元' }}</template>
      </UInput>
      <USelect v-if="value.kind === 'tiers'" v-model="value.mode" aria-label="阶梯方式" :items="[{ label: '整笔跳档', value: 'whole' }, { label: '超额累进', value: 'progressive' }]" class="w-28" />
    </div>
    <template v-if="value.kind === 'tiers'">
      <div v-for="(level, index) in value.levels" :key="index" class="flex items-center gap-2 text-sm" data-testid="tier-level">
        <span class="text-muted">满</span>
        <UInput v-model="level.from" :disabled="index === 0" aria-label="起点" inputmode="decimal" class="w-24"><template #trailing>元</template></UInput>
        <UInput v-model="level.percent" aria-label="档比例" inputmode="decimal" class="w-20"><template #trailing>%</template></UInput>
        <UButton v-if="index > 0" icon="i-lucide-x" color="neutral" variant="ghost" size="sm" aria-label="删除" @click="value.levels.splice(index, 1)" />
      </div>
      <UButton color="neutral" variant="ghost" size="sm" @click="value.levels.push({ from: '', percent: '' })">添加档位</UButton>
    </template>
  </div>
</template>
