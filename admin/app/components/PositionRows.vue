<script setup lang="ts">
import type { components } from '~/utils/api'

// 一个项目由哪些岗位做：按顺序一行一个，第一个是主做。编辑项目和批量设置岗位共用。
export interface PositionRow { _key: number, position_id: string, required: boolean, share_percent: string }
type Position = components['schemas']['Position']
const rows = defineModel<PositionRow[]>({ required: true })
const props = defineProps<{ positions: Position[], errors?: Record<string, string> }>()

// 停用的岗位只在已经选着它的那一行里还能看到。
const options = (row: PositionRow) => props.positions
  .filter(p => p.active || p.id === row.position_id)
  .map(p => ({ label: p.name + (p.active ? '' : '（停用）'), value: p.id }))

function add() {
  const key = Math.max(0, ...rows.value.map(row => row._key)) + 1
  rows.value = [...rows.value, { _key: key, position_id: props.positions.find(p => p.active)?.id ?? '', required: false, share_percent: '' }]
}

function move(index: number, offset: number) {
  const next = [...rows.value]
  const target = index + offset
  if (target < 0 || target >= next.length) return
  ;[next[index], next[target]] = [next[target]!, next[index]!]
  rows.value = next
}
</script>

<template>
  <div v-for="(row, index) in rows" :key="row._key" class="flex flex-wrap items-center gap-2" data-testid="position-row" :data-field="`position-${row._key}`">
    <USelect v-model="row.position_id" :aria-label="`岗位${index + 1}`" :items="options(row)" placeholder="选择岗位" class="min-w-36 flex-1" />
    <UCheckbox v-model="row.required" label="必填" />
    <UInput v-model="row.share_percent" type="number" min="0" max="100" placeholder="比例 %" class="w-24" :aria-label="`岗位${index + 1}比例`" />
    <UButton :disabled="index === 0" icon="i-lucide-arrow-up" color="neutral" variant="ghost" aria-label="上移" @click="move(index, -1)" />
    <UButton :disabled="index === rows.length - 1" icon="i-lucide-arrow-down" color="neutral" variant="ghost" aria-label="下移" @click="move(index, 1)" />
    <UButton color="error" variant="ghost" icon="i-lucide-x" aria-label="移除岗位" @click="rows = rows.filter(r => r !== row)" />
    <p v-if="errors?.[`position-${row._key}`]" role="alert" class="basis-full text-meta text-error">{{ errors[`position-${row._key}`] }}</p>
  </div>
  <UButton color="neutral" class="self-start text-muted hover:text-default" variant="ghost" @click="add">添加岗位</UButton>
</template>
