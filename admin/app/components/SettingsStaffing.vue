<script setup lang="ts">
import type { components } from '~/utils/api'

// 岗位与级别：左边岗位（业绩和提成按它算），右边级别（同一个项目不同级别不同价）。直接改名，停用的变淡。

type LevelOrPosition = components['schemas']['Level'] | components['schemas']['Position']
const api = useApi()
const toast = useToast()

const kinds = [
  { key: 'position', title: '岗位', list: '/api/ops/list_positions', create: '/api/ops/create_position', update: '/api/ops/update_position' },
  { key: 'level', title: '级别', list: '/api/ops/list_levels', create: '/api/ops/create_level', update: '/api/ops/update_level' }
] as const

const items = reactive<Record<string, LevelOrPosition[]>>({ level: [], position: [] })
const draft = reactive<Record<string, string>>({ level: '', position: '' })

const saving = reactive<Record<string, boolean>>({})
const actionGuard = useRequestGuard()
const loadGuard = useRequestGuard()

// 第一次读到时停用的排后面；之后保持原位不跳，新添加的放最前，一眼看得到。
function arrange(before: LevelOrPosition[], fresh: LevelOrPosition[]) {
  if (!before.length) return [...fresh].sort((a, b) => Number(b.active) - Number(a.active))
  const at = new Map(before.map((o, index) => [o.id, index]))
  return [...fresh].sort((a, b) => (at.get(a.id) ?? -1) - (at.get(b.id) ?? -1))
}

async function load() {
  const request = loadGuard.next()
  for (const k of kinds) {
    const { data, error } = await api.POST(k.list, { body: {} })
    if (!request()) return
    if (!data) {
      toast.add({ title: errorText(error), color: 'error' })
      continue
    }
    items[k.key] = arrange(items[k.key]!, data.items)
  }
}

onMounted(load)

async function runKeyed<R extends { data?: unknown, error?: unknown }>(
  bag: Record<string, boolean>,
  key: string,
  call: () => Promise<R>,
  reload: () => void,
  onSuccess?: () => void
) {
  if (bag[key]) return
  const current = actionGuard.hold()
  bag[key] = true
  try {
    const { data, error } = await call()
    if (!current()) return
    if (data) onSuccess?.()
    else toast.add({ title: errorText(error), color: 'error' })
    reload()
  } finally {
    if (current()) bag[key] = false
  }
}

function add(k: typeof kinds[number]) {
  const name = draft[k.key] ?? ''
  return runKeyed(saving, k.key, () => api.POST(k.create, { body: { name } }), load, () => {
    if (draft[k.key] === name) draft[k.key] = ''
  })
}

function save(k: typeof kinds[number], o: LevelOrPosition) {
  return runKeyed(saving, o.id, () => api.POST(k.update, { body: { id: o.id, name: o.name, active: o.active } }), load)
}

// 长了先列几条。
const SHORT = 10
const all = reactive<Record<string, boolean>>({ level: false, position: false })

function shown(key: string) {
  const list = items[key] ?? []
  return all[key] ? list : list.slice(0, SHORT)
}
</script>

<template>
  <div>
    <SettingsHead title="岗位与级别" />
    <div class="grid items-start gap-12 lg:grid-cols-2">
      <section v-for="k in kinds" :key="k.key" :data-kind="k.key">
        <h3 class="mb-1 text-lead font-semibold">{{ k.title }}</h3>
        <div v-for="o in shown(k.key)" :key="o.id" class="flex min-h-13 items-center gap-6 border-b border-line last-of-type:border-0">
          <UInput v-model="o.name" variant="none" :aria-label="`${k.title}名称`" :disabled="saving[o.id]" class="min-w-0 flex-1" :ui="{ base: `px-0 text-base! font-medium ${o.active ? '' : 'text-dimmed'}` }" @change="save(k, o)" />
          <USwitch v-model="o.active" :loading="saving[o.id]" :aria-label="`${o.name}启用`" @update:model-value="save(k, o)" />
        </div>
        <ShowAll v-model="all[k.key]" :total="items[k.key]?.length ?? 0" :short="SHORT" unit="个" />
        <form class="mt-3 flex items-center gap-2" @submit.prevent="add(k)">
          <UInput v-model="draft[k.key]" :placeholder="`新${k.title}`" :aria-label="`新${k.title}`" class="w-56" />
          <UButton v-if="draft[k.key] || saving[k.key]" :loading="saving[k.key]" type="submit" color="neutral" variant="ghost">添加</UButton>
        </form>
      </section>
    </div>
  </div>
</template>
