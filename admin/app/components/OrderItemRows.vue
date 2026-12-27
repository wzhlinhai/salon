<script setup lang="ts">
import type { components } from '~/utils/api'
import { staffCandidates, type StaffStatus } from '~/utils/staffFloor'

// 开单的「项目」和「谁来做」：常用的 6 个直接摆出来，点一下挑上、再点一下去掉；其余在上面打字搜。
// 下面一项一行：项目名、按岗位选做的人、标价。收银开单和修改开单草稿共用。
// 给了在岗状态（floor）时，下拉先列能做这个岗位的人、按轮牌顺序，每人后面写此刻在干什么，其他人放在最后；
// 只是排顺序、标状态，不推举谁、不替前台选（设计审查 P0-4）。
type Item = components['schemas']['Item']
export interface OrderItemRow { item_id: string, staff: Record<number, string> }

const rows = defineModel<OrderItemRow[]>({ required: true })
const props = defineProps<{
  items: Item[]
  staffItems: { label: string, value: string }[]
  floor?: components['schemas']['StaffFloor'] | null
  statusOf?: (staffID: string) => StaffStatus | null
}>()

const api = useApi()
const { can } = useMe()
const positionNames = ref(new Map<string, string>())
onMounted(async () => {
  const { data } = await api.POST('/api/ops/list_positions', { body: {} })
  if (data) positionNames.value = new Map(data.items.map(p => [p.id, p.name]))
})

const itemOf = (id: string) => props.items.find(i => i.id === id)
const picked = computed(() => rows.value.filter(r => r.item_id))

function isPicked(id: string) {
  return picked.value.some(r => r.item_id === id)
}

// 再点一下只去掉这个项目的最后一行：同一项目搜进来两次时，另一行和已选的人留着。
function toggle(id: string) {
  const last = picked.value.findLast(r => r.item_id === id)
  rows.value = last
    ? rows.value.filter(r => r !== last)
    : [...picked.value, { item_id: id, staff: {} }]
}

// 次数只取打开那一刻的：开着的时候才读到也不重排，免得手指下面换了一个项目。
const times = useItemTimes().times.value
const query = ref('')
const shown = computed(() => query.value.trim()
  ? searchItems(props.items, query.value)
  : commonItems(props.items, times, picked.value.map(r => r.item_id)))

function positionsOf(itemID: string) {
  return [...(itemOf(itemID)?.positions ?? [])].sort((a, b) => a.slot - b.slot)
}

function positionLabel(position: components['schemas']['ItemPosition']) {
  return positionNames.value.get(position.position_id) ?? `岗位 ${position.slot}`
}

type StaffSelectItem = { label: string, value: string } | { type: 'label' | 'separator', label?: string }

function slotItems(position: components['schemas']['ItemPosition']): StaffSelectItem[] {
  const { fit, others } = staffCandidates(props.floor, position.position_id, props.staffItems.map(s => ({ id: s.value, name: s.label })))
  if (!fit.length) return props.staffItems
  const toItem = (c: { id: string, name: string }) => ({ label: c.name, value: c.id })
  return [
    ...fit.map(toItem),
    ...(others.length ? [{ type: 'separator' as const }, { type: 'label' as const, label: '其他人' }, ...others.map(toItem)] : [])
  ]
}

let nextRowKey = 1
const rowKeys = new WeakMap<object, number>()

function keyOf(row: OrderItemRow) {
  const raw = toRaw(row)
  let key = rowKeys.get(raw)
  if (key === undefined) {
    key = nextRowKey++
    rowKeys.set(raw, key)
  }
  return key
}

function remove(row: OrderItemRow) {
  rows.value = rows.value.filter(r => r !== row)
}
</script>

<template>
  <div class="space-y-4">
    <div>
      <p class="mb-2 text-meta text-muted">项目</p>
      <EmptyState v-if="!items.length" title="暂无项目，请在「项目与价格」中新建" />
      <div v-else class="space-y-2" data-testid="item-picker">
        <!-- 搜索框里回车不提交整张单。 -->
        <UInput v-if="items.length > COMMON_ITEMS" v-model="query" icon="i-lucide-search" placeholder="搜全部项目" aria-label="搜索项目" class="w-full" @keydown.enter.prevent />
        <!-- 高度留够三行：边打字边变少时，下面的内容不跟着跳。 -->
        <div class="-mx-3 grid max-h-72 content-start gap-x-2 gap-y-0.5 overflow-y-auto p-0.5 sm:grid-cols-2" :class="items.length > COMMON_ITEMS && 'sm:min-h-29'" role="group" aria-label="选择项目">
          <ItemOption v-for="(item, index) in shown" :key="item.id" :item="item" :checked="isPicked(item.id)" :data-first-field="index === 0 ? '' : undefined" @toggle="toggle(item.id)">{{ yuan(item.price) }}</ItemOption>
          <EmptyState v-if="!shown.length" class="px-3" title="未找到该项目" />
        </div>
      </div>
    </div>

    <div v-if="picked.length">
      <p class="mb-1 text-meta text-muted">服务人员</p>
      <div class="divide-y divide-default border-b border-default">
        <template v-for="(row, index) in picked" :key="keyOf(row)">
          <!-- 宽屏一行：项目名 · 各岗位选人 · 标价 · ×；手机宽度（设计审查 P2-20）项目名、标价、× 一行，选人折到第二行占满。 -->
          <div class="grid grid-cols-[minmax(0,1fr)_auto_auto] items-center gap-x-4 gap-y-2 py-2 sm:grid-cols-[8rem_minmax(0,1fr)_auto_auto]" data-testid="order-item-row" :data-item="itemOf(row.item_id)?.name">
            <span class="truncate font-medium">{{ itemOf(row.item_id)?.name }}</span>
            <div class="order-last col-span-3 flex min-w-0 flex-wrap items-center gap-x-4 gap-y-2 sm:order-none sm:col-span-1">
              <span v-if="!positionsOf(row.item_id).length && itemOf(row.item_id)?.kind === 'goods'" class="text-meta text-dimmed">无需指定</span>
              <!-- 服务没设岗位是漏配，不是不用选人：照实说，管设置的人能另开一页去补，单子不丢。 -->
              <span v-else-if="!positionsOf(row.item_id).length" class="flex items-center gap-2 text-meta" data-testid="no-position">未设置岗位，业绩不计入员工<UButton v-if="can('settings.manage')" to="/settings/items" target="_blank" size="xs" color="neutral" variant="ghost">去设置</UButton></span>
              <span v-for="position in positionsOf(row.item_id)" :key="position.slot" class="flex max-w-full min-w-0 items-center gap-2">
                <span class="max-w-32 min-w-0 truncate whitespace-nowrap text-meta text-muted" :title="positionLabel(position)">{{ positionLabel(position) }}</span>
                <USelect
                  v-model="row.staff[position.slot]"
                  :items="slotItems(position)"
                  variant="ghost"
                  size="sm"
                  class="w-42 shrink-0"
                  :ui="{ content: 'min-w-60' }"
                  :aria-label="`项目${index + 1}岗位${position.slot}员工`"
                  :placeholder="position.required ? '选择员工（必填）' : '选择员工'"
                >
                  <template v-if="statusOf" #item-trailing="{ item }">
                    <template v-if="typeof item === 'object' && 'value' in item && item.value && statusOf(String(item.value))">
                      <!-- 读屏时名字和状态之间停一下。 -->
                      <span class="sr-only">，</span>
                      <StaffStatusLabel :status="statusOf(String(item.value))" />
                    </template>
                  </template>
                </USelect>
              </span>
            </div>
            <span class="tabular-nums">{{ yuanFixed(itemOf(row.item_id)?.price ?? 0) }}</span>
            <UButton size="sm" variant="ghost" color="neutral" icon="i-lucide-x" :aria-label="`移除${itemOf(row.item_id)?.name ?? ''}`" @click="remove(row)" />
          </div>
        </template>
      </div>
    </div>
  </div>
</template>
