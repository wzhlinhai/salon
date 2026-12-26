<script setup lang="ts">
import type { components } from '~/utils/api'

definePageMeta({ permission: 'staff.manage', title: '级别与岗位' })

type LevelOrPosition = components['schemas']['Level'] | components['schemas']['Position']
type ItemCategory = components['schemas']['ItemCategory']
const api = useApi()
const toast = useToast()
const { can } = useMe()
const canManageSettings = computed(() => can('settings.manage'))

const kinds = [
  { key: 'level', title: '级别', list: '/api/ops/list_levels', create: '/api/ops/create_level', update: '/api/ops/update_level' },
  { key: 'position', title: '岗位', list: '/api/ops/list_positions', create: '/api/ops/create_position', update: '/api/ops/update_position' }
] as const

const items = reactive<Record<string, LevelOrPosition[]>>({ level: [], position: [] })
const draft = reactive<Record<string, string>>({ level: '', position: '' })

const categories = ref<ItemCategory[]>([])
const categoryDraft = reactive({ name: '', performance_ratio: 100 })
const categorySaving = reactive<Record<string, boolean>>({})
const categoryAdd = useGuardedAction()
const { busy: categoryAddSaving } = categoryAdd
const categoryLoad = useGuardedAction()
const { busy: categoryLoading } = categoryLoad

const saving = reactive<Record<string, boolean>>({})
const actionGuard = useRequestGuard()
const loadGuard = useRequestGuard()

async function load() {
  const request = loadGuard.next()
  for (const k of kinds) {
    const { data, error } = await api.POST(k.list, { body: {} })
    if (!request()) return
    if (!data) {
      toast.add({ title: errorText(error), color: 'error' })
      continue
    }
    items[k.key] = data?.items ?? []
  }
}

async function loadCategories() {
  await categoryLoad.post(
    () => api.POST('/api/ops/list_item_categories', { body: {} }),
    (data) => {
      categories.value = data.items
    }
  )
}

onMounted(() => {
  load()
  loadCategories()
})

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

async function addCategory() {
  if (categoryAddSaving.value || !canManageSettings.value) return
  const name = categoryDraft.name
  const ratio = Number(categoryDraft.performance_ratio)
  await categoryAdd.post(
    () => api.POST('/api/ops/create_item_category', { body: { name, performance_ratio: ratio } }),
    () => {
      if (categoryDraft.name === name) {
        categoryDraft.name = ''
        categoryDraft.performance_ratio = 100
      }
      loadCategories()
    },
    { mode: 'hold', onError: () => loadCategories() }
  )
}

function saveCategory(category: ItemCategory) {
  if (!canManageSettings.value) return
  return runKeyed(
    categorySaving,
    category.id,
    () => api.POST('/api/ops/update_item_category', {
      body: { id: category.id, name: category.name, performance_ratio: Number(category.performance_ratio), active: category.active }
    }),
    loadCategories
  )
}
</script>

<template>
  <div class="home-two items-start pt-2">
    <div class="space-y-11">
      <section v-for="k in kinds.filter(x => x.key === 'level')" :key="k.key">
        <h2 class="text-lead font-semibold">{{ k.title }}<span class="ms-2 text-sm font-normal text-dimmed">{{ items[k.key]?.length ?? 0 }}</span></h2>
        <div v-for="o in items[k.key]" :key="o.id" class="flex min-h-13 items-center gap-3 border-b border-line">
          <UInput v-model="o.name" variant="none" :aria-label="`${k.title}名称`" :disabled="saving[o.id]" class="min-w-0 flex-1" :ui="{ base: `px-0 text-base font-medium ${o.active ? '' : 'text-dimmed'}` }" @change="save(k, o)" />
          <USwitch v-model="o.active" size="sm" :loading="saving[o.id]" :label="o.active ? '启用' : '停用'" :ui="{ label: o.active ? 'sr-only' : 'text-dimmed' }" @update:model-value="save(k, o)" />
        </div>
        <form class="mt-3 flex items-center gap-2" @submit.prevent="add(k)">
          <UInput v-model="draft[k.key]" :placeholder="`新${k.title}`" :aria-label="`新${k.title}`" class="w-56" />
          <UButton v-if="draft[k.key] || saving[k.key]" :loading="saving[k.key]" type="submit" color="neutral" variant="ghost">添加</UButton>
        </form>
      </section>
      <section data-category="item_categories">
        <header class="flex items-baseline justify-between">
          <h2 class="text-lead font-semibold">项目类别<span class="ms-2 text-sm font-normal text-dimmed">{{ categories.length }}</span></h2>
          <span class="me-12 text-meta text-dimmed">业绩比例</span>
        </header>
        <ListSkeleton v-if="categoryLoading && !categories.length" :rows="3" />
        <div v-for="category in categories" :key="category.id" data-category-row :data-category-name="category.name" class="flex min-h-13 items-center gap-3 border-b border-line">
          <UInput v-model="category.name" variant="none" :disabled="categorySaving[category.id] || !canManageSettings" :aria-label="`类别 ${category.name}`" class="min-w-0 flex-1" :ui="{ base: `px-0 text-base font-medium ${category.active ? '' : 'text-dimmed'}` }" @change="saveCategory(category)" />
          <span class="flex items-center gap-1.5 text-sm text-dimmed">
            <UInput v-model.number="category.performance_ratio" type="number" min="0" max="100" size="sm" class="w-16" :ui="{ base: 'text-right' }" :disabled="categorySaving[category.id] || !canManageSettings" :aria-label="`${category.name}业绩比例`" @change="saveCategory(category)" />%
          </span>
          <USwitch v-if="canManageSettings" v-model="category.active" size="sm" :loading="categorySaving[category.id]" :label="category.active ? '启用' : '停用'" :ui="{ label: category.active ? 'sr-only' : 'text-dimmed' }" @update:model-value="saveCategory(category)" />
          <span v-else-if="!category.active" class="text-sm text-dimmed">停用</span>
        </div>
        <form v-if="canManageSettings" class="mt-3 flex flex-wrap items-center gap-2" @submit.prevent="addCategory">
          <UInput v-model="categoryDraft.name" placeholder="新类别" aria-label="新类别" class="w-56" />
          <template v-if="categoryDraft.name || categoryAddSaving">
            <span class="flex items-center gap-1.5 text-sm text-dimmed">业绩比例 <UInput v-model.number="categoryDraft.performance_ratio" type="number" min="0" max="100" class="w-18" aria-label="新类别业绩比例" />%</span>
            <UButton :loading="categoryAddSaving" type="submit" color="neutral" variant="ghost">添加</UButton>
          </template>
        </form>
      </section>
    </div>
    <div>
      <section v-for="k in kinds.filter(x => x.key === 'position')" :key="k.key">
        <h2 class="text-lead font-semibold">{{ k.title }}<span class="ms-2 text-sm font-normal text-dimmed">{{ items[k.key]?.length ?? 0 }}</span></h2>
        <div v-for="o in items[k.key]" :key="o.id" class="flex min-h-13 items-center gap-3 border-b border-line">
          <UInput v-model="o.name" variant="none" :aria-label="`${k.title}名称`" :disabled="saving[o.id]" class="min-w-0 flex-1" :ui="{ base: `px-0 text-base font-medium ${o.active ? '' : 'text-dimmed'}` }" @change="save(k, o)" />
          <USwitch v-model="o.active" size="sm" :loading="saving[o.id]" :label="o.active ? '启用' : '停用'" :ui="{ label: o.active ? 'sr-only' : 'text-dimmed' }" @update:model-value="save(k, o)" />
        </div>
        <form class="mt-3 flex items-center gap-2" @submit.prevent="add(k)">
          <UInput v-model="draft[k.key]" :placeholder="`新${k.title}`" :aria-label="`新${k.title}`" class="w-56" />
          <UButton v-if="draft[k.key] || saving[k.key]" :loading="saving[k.key]" type="submit" color="neutral" variant="ghost">添加</UButton>
        </form>
      </section>
    </div>
  </div>
</template>
