<script setup lang="ts">
import { DEFAULT_MINUTES, ITEM_KIND_LABELS, ITEM_KINDS, kindOf, type ItemKind } from '~/utils/colorDay'
import type { components } from '~/utils/api'

// 一次补好全部服务项目的颜色和时长：「今天」的色块、报表构成、预约占多久都照这两样。
// 颜色拿不准的那几个不替店里选，空着等人选；只提交改过的行。
type Group = { key: string, name: string, items: components['schemas']['Item'][] }
const props = defineProps<{ groups: Group[] }>()
const emit = defineEmits<{ saved: [] }>()

const api = useApi()
const toast = useToast()
const { kinds, unsure, load: loadKinds, set } = useItemKinds()
const editor = useModalForm()
const { open, saving, loading } = editor
const rows = ref<Record<string, { color: ItemKind | undefined, minutes: string }>>({})
const fill = ref<Record<string, string>>({})
const colorOptions = ITEM_KINDS.map(kind => ({ label: ITEM_KIND_LABELS[kind], value: kind }))
const items = computed(() => props.groups.flatMap(group => group.items))
const colorBefore = (id: string) => unsure.value.has(id) ? undefined : kindOf(kinds.value, id)

function reset() {
  fill.value = {}
  rows.value = Object.fromEntries(items.value.map(item => [item.id, { color: colorBefore(item.id), minutes: item.duration_minutes ? String(item.duration_minutes) : '' }]))
}

function start() {
  editor.begin(reset)
  // 先照手上这份画，再读一次最新的归类。
  void editor.load(async (current) => {
    await loadKinds()
    if (current()) reset()
  })
}

const minutesOf = (text: string) => Number(text || 0)
const badMinutes = (text: string) => !Number.isInteger(minutesOf(text)) || minutesOf(text) < 0 || minutesOf(text) > 600
const changes = computed(() => items.value.flatMap((item) => {
  const row = rows.value[item.id]
  if (!row) return []
  const color = row.color === colorBefore(item.id) ? undefined : row.color
  const minutes = minutesOf(row.minutes) === item.duration_minutes ? undefined : minutesOf(row.minutes)
  return color || minutes !== undefined ? [{ id: item.id, color, duration_minutes: minutes }] : []
}))
const blocked = computed(() => {
  if (items.value.some(item => badMinutes(rows.value[item.id]?.minutes ?? ''))) return '时长填 0 到 600 的整分钟'
  return changes.value.length ? '' : '暂无改动'
})
const emptyIn = (group: Group) => group.items.filter(item => !minutesOf(rows.value[item.id]?.minutes ?? ''))

function fillGroup(group: Group) {
  for (const item of emptyIn(group)) rows.value[item.id]!.minutes = String(fill.value[group.key])
}

const save = () => editor.post(
  () => api.POST('/api/ops/set_item_basics', { body: { items: changes.value } }),
  (_, current) => {
    if (current()) open.value = false
  },
  {
    onSaved: (data) => {
      toast.add({ title: `已更新 ${changes.value.length} 个项目`, color: 'success' })
      set(data.items)
      emit('saved')
    }
  }
)

defineExpose({ start })
</script>

<template>
  <FormModal
    v-model:open="open"
    title="颜色和时长"
    :description="`未填时长按 ${DEFAULT_MINUTES} 分钟计；修改颜色会同步到历史报表。`"
    :ui="{ content: 'sm:max-w-[600px]' }"
    submit-label="保存"
    :loading="saving"
    :disabled="loading"
    :blocked="blocked"
    @submit="save"
  >
    <section v-for="group in groups" :key="group.key" :aria-label="group.name" :data-basics-group="group.name">
      <div class="flex flex-wrap items-center gap-2">
        <h3 class="me-auto text-sm font-semibold text-highlighted">{{ group.name }}</h3>
        <form v-if="emptyIn(group).length > 1" class="flex items-center gap-2 text-meta text-muted" @submit.prevent="fillGroup(group)">
          <span>{{ emptyIn(group).length }} 个未填，统一设为</span>
          <UInput v-model="fill[group.key]" type="number" min="1" max="600" size="sm" class="w-20" :aria-label="`${group.name}未填项目统一时长（分钟）`" />
          <UButton type="submit" size="sm" color="neutral" variant="ghost" icon="i-lucide-check" :disabled="!minutesOf(fill[group.key] ?? '') || badMinutes(fill[group.key] ?? '')">填入</UButton>
        </form>
      </div>
      <div class="mt-2 row-list">
        <div v-for="item in group.items" :key="item.id" class="-mx-3 flex flex-wrap items-center gap-2 px-3 py-2" :data-basics-item="item.name">
          <span class="min-w-0 flex-1 text-sm max-sm:basis-full">{{ item.name }}</span>
          <template v-if="rows[item.id]">
            <USelect v-model="rows[item.id]!.color" :items="colorOptions" placeholder="未选" class="w-28 max-sm:flex-1" :aria-label="`${item.name}的颜色`">
              <template #leading><span class="size-3 rounded-full" :class="!rows[item.id]!.color && 'border border-accented'" :style="rows[item.id]!.color && { background: `var(--color-${rows[item.id]!.color})` }" /></template>
            </USelect>
            <UInput v-model="rows[item.id]!.minutes" type="number" min="0" max="600" placeholder="未填" class="w-24 max-sm:flex-1" :aria-label="`${item.name}的时长（分钟）`">
              <template #trailing><span class="text-meta text-muted">分</span></template>
            </UInput>
          </template>
        </div>
      </div>
    </section>
  </FormModal>
</template>
