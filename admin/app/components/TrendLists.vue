<script setup lang="ts">
// 行业趋势的两份名单（#641）：搜小红书、抖音用的关键词，和要读的美业公众号。
// 写法照「顾客来源」：一行一项，最后一行就地添加；有门店设置权限的人才能增删，其余人只看。
// 第一版由门店 AI 按本店项目起草，确认后出现在这里；对外只发这两份名单，不发顾客和员工的任何信息。
type Kind = 'keywords' | 'accounts'
interface Row { id: string, name: string }

const api = useApi()
const toast = useToast()
const { can } = useMe()
const canEdit = computed(() => can('settings.manage'))

const LISTS: { kind: Kind, title: string, hint: string, placeholder: string }[] = [
  { kind: 'keywords', title: '关键词', hint: '每周日晚上拿这些词去小红书、抖音搜，看相关内容的热度在不在涨', placeholder: '新关键词，如「奶茶色」' },
  { kind: 'accounts', title: '公众号', hint: '每周读这些美业公众号的新文章，挑和本店有关的写进简报', placeholder: '新公众号名字' }
]

const rows = reactive<Record<Kind, Row[]>>({ keywords: [], accounts: [] })
const limits = reactive<Record<Kind, number>>({ keywords: 0, accounts: 0 })
const drafts = reactive<Record<Kind, string>>({ keywords: '', accounts: '' })
const saving = reactive<Record<Kind, boolean>>({ keywords: false, accounts: false })
const error = ref('')
const loaded = ref(false)

async function load() {
  const [k, a] = await Promise.all([
    api.POST('/api/ops/list_trend_keywords', { body: {} }),
    api.POST('/api/ops/list_trend_accounts', { body: {} })
  ])
  if (!k.data || !a.data) {
    error.value = errorText(k.error ?? a.error)
    return
  }
  error.value = ''
  rows.keywords = k.data.items.map(i => ({ id: i.id, name: i.keyword }))
  rows.accounts = a.data.items.map(i => ({ id: i.id, name: i.name }))
  limits.keywords = k.data.limit
  limits.accounts = a.data.limit
  loaded.value = true
}

onMounted(load)

async function add(kind: Kind) {
  const name = drafts[kind].trim()
  if (!name) return
  saving[kind] = true
  try {
    const { error: e } = kind === 'keywords'
      ? await api.POST('/api/ops/add_trend_keywords', { body: { keywords: [name] } })
      : await api.POST('/api/ops/add_trend_accounts', { body: { names: [name] } })
    if (e) {
      toast.add({ title: errorText(e), color: 'error' })
      return
    }
    drafts[kind] = ''
    await load()
  } finally {
    saving[kind] = false
  }
}

const removing = ref('')

async function remove(kind: Kind, row: Row) {
  removing.value = row.id
  try {
    const { error: e } = kind === 'keywords'
      ? await api.POST('/api/ops/delete_trend_keyword', { body: { id: row.id } })
      : await api.POST('/api/ops/delete_trend_account', { body: { id: row.id } })
    if (e) {
      toast.add({ title: errorText(e), color: 'error' })
      return
    }
    await load()
  } finally {
    removing.value = ''
  }
}
</script>

<template>
  <div class="space-y-8" data-testid="trend-lists">
    <LoadError v-if="error" title="行业趋势名单没有读出来" :hint="error" @retry="load()" />
    <ListSkeleton v-else-if="!loaded" :rows="3" />
    <section v-for="(list, index) in LISTS" v-else :key="list.kind" :data-setting="`trend_${list.kind}`">
      <h2 class="sec flex items-baseline gap-2" :class="index === 0 ? 'mt-0! min-h-7' : ''">
        {{ list.title }}
        <span class="text-meta font-normal text-dimmed tabular-nums">{{ rows[list.kind].length }} / {{ limits[list.kind] }}</span>
      </h2>
      <p class="-mt-1 mb-2 text-meta text-muted text-pretty">{{ list.hint }}</p>
      <div class="divide-y divide-default border-y border-default">
        <EmptyState v-if="!rows[list.kind].length" class="px-3" title="还没有。" :hint="`门店 AI 会按本店项目起草第一版，确认后出现在这里${canEdit ? '；也可以直接在下面添加' : ''}。`" />
        <div v-for="row in rows[list.kind]" :key="row.id" class="group flex min-h-12 items-center gap-2 px-2 py-2 hover:bg-hover" data-testid="trend-list-row">
          <span class="min-w-0 flex-1 px-3">{{ row.name }}</span>
          <UButton
            v-if="canEdit"
            color="neutral"
            variant="ghost"
            size="xs"
            icon="i-lucide-x"
            :aria-label="`删除 ${row.name}`"
            :loading="removing === row.id"
            class="opacity-0 group-hover:opacity-100 focus-visible:opacity-100 any-pointer-coarse:opacity-100"
            @click="remove(list.kind, row)"
          />
        </div>
        <form v-if="canEdit && rows[list.kind].length < limits[list.kind]" class="flex min-h-12 items-center gap-2 px-2 py-2" @submit.prevent="add(list.kind)">
          <UInput v-model="drafts[list.kind]" icon="i-lucide-plus" :aria-label="`新${list.title}`" :placeholder="list.placeholder" class="min-w-0 flex-1" />
          <UButton v-if="drafts[list.kind] || saving[list.kind]" type="submit" size="sm" color="neutral" variant="ghost" :loading="saving[list.kind]">添加</UButton>
        </form>
        <p v-else-if="canEdit" class="px-3 py-3 text-meta text-muted">已到上限 {{ limits[list.kind] }} 个，删掉一个才能再加。</p>
      </div>
    </section>
  </div>
</template>
