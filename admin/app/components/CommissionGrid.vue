<script setup lang="ts" generic="T extends { position_id?: string, designated?: boolean, member?: boolean }">
// 一条提成规则摆成一张表：一行一个岗位，一列一种顾客（指定或非指定、会员或散客）。看和改用同一张，格子里放什么由外面写。
const props = defineProps<{ cells: T[], position: (id: string) => string }>()

const columnOf = (c: T) => [
  c.designated === undefined ? '' : c.designated ? '指定' : '非指定',
  c.member === undefined ? '' : c.member ? '会员' : '散客'
].filter(Boolean).join('，')
const rowOf = (c: T) => c.position_id ? props.position(c.position_id) : ''

const columns = computed(() => ['指定，会员', '指定，散客', '非指定，会员', '非指定，散客', '指定', '非指定', '会员', '散客', '']
  .filter(label => props.cells.some(c => columnOf(c) === label)))
const rows = computed(() => [...new Set(props.cells.map(c => c.position_id ?? ''))]
  .map(id => ({ id, name: id ? props.position(id) : '全部员工' })))
const cellAt = (id: string, column: string) => props.cells.find(c => (c.position_id ?? '') === id && columnOf(c) === column)
const labelOf = (c: T) => [rowOf(c), columnOf(c)].filter(Boolean).join('，') || '全部员工'
</script>

<template>
  <div class="overflow-x-auto">
    <table class="w-full border-collapse text-base tabular-nums">
      <thead v-if="columns.length > 1 || columns[0]">
        <tr class="border-b border-line text-sm text-dimmed">
          <th scope="col" class="py-2 text-start font-normal"><span class="sr-only">岗位</span></th>
          <th v-for="c in columns" :key="c" scope="col" class="py-2 ps-6 text-end font-normal">{{ c }}</th>
        </tr>
      </thead>
      <tbody>
        <tr v-for="r in rows" :key="r.id" class="border-b border-line">
          <th scope="row" class="py-3 text-start align-middle font-medium whitespace-nowrap">{{ r.name }}</th>
          <td v-for="c in columns" :key="c" class="py-3 ps-6 text-end align-middle">
            <slot v-if="cellAt(r.id, c)" :cell="cellAt(r.id, c)!" :label="labelOf(cellAt(r.id, c)!)" />
            <span v-else class="text-dimmed">不计</span>
          </td>
        </tr>
      </tbody>
    </table>
  </div>
</template>
