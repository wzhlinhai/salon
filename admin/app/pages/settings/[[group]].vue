<script setup lang="ts">
import type { components } from '~/utils/api'
import { aiSettingSubgroups, changedCount, currentSection, isRatio, matchSettings, ratioName, settingIntegerError, settingSections, settingValueText } from '~/utils/settingsPages'

definePageMeta({ title: '门店设置', description: '修改从选定的日期开始执行，之前的业务和已经下的单不受影响。', art: 'sign' })

// 所有员工都能查看设置和系统默认做法；修改需要门店设置权限，以后端检查为准。
type Setting = components['schemas']['Setting']

const api = useApi()
const toast = useToast()
const route = useRoute()
const { can } = useMe()

const { businessDate: today, settings, groups, setting: settingOf, error: todayError, load: loadToday } = useStoreToday()
const changes = useCursorList(async (beforeId) => {
  const { data, error } = await api.POST('/api/ops/list_setting_changes', { body: { before_id: beforeId } })
  return { data: data?.changes, error }
})
const settingsGuard = useRequestGuard()

const loadError = ref('')
const loaded = ref(false)

async function load() {
  const request = settingsGuard.next()
  if (can('audit_log.view')) changes.reload()
  const data = await loadToday()
  if (!request()) return
  // 读失败时留着上次读到的设置；一次都没读到过才原地给「重试」，别把设置清空成一张白纸。
  if (!data) {
    if (settings.value.length) toast.add({ title: todayError.value, color: 'error' })
    else loadError.value = todayError.value
    return
  }
  loadError.value = ''
  loaded.value = true
}

onMounted(load)

// 分组目录（照 Notion 设置）：左边一列分组，右边一次只看一组；地址带组，`/settings/ai` 能直接链过去。
// 分组和顺序由后端目录给；门店名在最前，顾客来源和修改记录在后（修改记录只给能看的人）。
const sections = computed(() => settingSections(groups.value, can('audit_log.view'), can('platform.browse'), can('report.view')))
const wanted = computed(() => {
  const group = route.params.group
  return typeof group === 'string' && group ? group : undefined
})
const section = computed(() => currentSection(sections.value, wanted.value))

// 地址里的组不存在时回第一组；后端分组读到之前分不清，读到再判。
watch([wanted, loaded], () => {
  if (loaded.value && wanted.value && section.value?.key !== wanted.value) void navigateTo('/settings', { replace: true })
}, { immediate: true })

// 窄屏目录是一行横向滚动的标签：换组后把当前那个滚进来，别让人看不到自己在哪组。
const nav = useTemplateRef<HTMLElement>('nav')

// 打开时就定了组，后端分组读到后标签还会往后挪，所以挂上时滚一次，组或目录变了再滚。
function revealCurrent() {
  nav.value?.querySelector('[aria-current="page"]')?.scrollIntoView({ block: 'nearest', inline: 'nearest' })
}

onMounted(revealCurrent)
watch([() => section.value?.key, () => sections.value.length], revealCurrent, { flush: 'post' })

function groupItems(key: string) {
  return settings.value.filter(s => s.group === key)
}

const changedBySection = computed(() => Object.fromEntries(groups.value.map(g => [g.key, changedCount(groupItems(g.key))])))

// 一组里的行：业绩比例那几项合成一行小表，放在第一项比例原来的位置。
type Row = { kind: 'setting', setting: Setting } | { kind: 'ratios' }
const rows = computed<Row[]>(() => {
  const out: Row[] = []
  for (const s of groupItems(section.value?.key ?? '')) {
    if (!isRatio(s.key)) out.push({ kind: 'setting', setting: s })
    else if (!out.some(r => r.kind === 'ratios')) out.push({ kind: 'ratios' })
  }
  return out
})
const ratios = computed(() => settings.value.filter(s => isRatio(s.key)))
const aiSubgroups = computed(() => section.value?.key === 'ai' ? aiSettingSubgroups(groupItems('ai')) : [])
// 底层预算/子运行/查询上限参数平时折叠，店主先看到日常开关与时间表；展开后照常修改，搜索也能直接搜到。
const aiPrimarySubgroups = computed(() => aiSubgroups.value.filter(sub => sub.key !== 'budget'))
const aiAdvancedSubgroup = computed(() => aiSubgroups.value.find(sub => sub.key === 'budget') ?? null)
const aiAdvancedOpen = ref(false)
const aiAdvancedChanged = computed(() => aiAdvancedSubgroup.value ? changedCount(aiAdvancedSubgroup.value.items) : 0)

// 桌面左栏把 13 个设置分组按业务分成 4 块；窄屏仍保持一行横向滚动的标签，不破坏各组 URL。
const SECTION_CATEGORIES: { key: string, label: string, keys: string[] }[] = [
  { key: 'operations', label: '营业与接待', keys: ['store', 'business', 'booking', 'rotation'] },
  { key: 'finance', label: '收银与账务', keys: ['cashier', 'aftersale', 'performance', 'receipt'] },
  { key: 'growth', label: '客源与营销', keys: ['sources', 'trends', 'platforms'] },
  { key: 'system', label: '系统与 AI', keys: ['ai', 'changes'] }
]
const navCategories = computed(() => {
  const byKey = new Map(sections.value.map(s => [s.key, s]))
  const used = new Set<string>()
  const out: { key: string, label: string, items: typeof sections.value }[] = []
  for (const cat of SECTION_CATEGORIES) {
    const items = cat.keys.map(k => byKey.get(k)).filter((s): s is NonNullable<typeof s> => !!s)
    if (items.length) {
      for (const item of items) used.add(item.key)
      out.push({ key: cat.key, label: cat.label, items })
    }
  }
  const rest = sections.value.filter(s => !used.has(s.key))
  if (rest.length) out.push({ key: 'other', label: '其他', items: rest })
  return out
})

// 搜索：按名字和说明跨组找；有输入时右边换成结果，清空回到当前组。
const term = ref('')
const hits = computed(() => matchSettings(settings.value, term.value))
const searching = computed(() => !!term.value.trim())
const groupLabel = (key: string) => groups.value.find(g => g.key === key)?.label ?? key

function openSection(key: string) {
  term.value = ''
  void navigateTo(`/settings/${key}`)
}

// 全局搜索跳过来时带着 ?item=设置项：滚到那一行，底色亮一下。
const flashKey = ref('')
let flashTimer: ReturnType<typeof setTimeout> | undefined
watch([() => route.query.item, loaded], async ([item]) => {
  if (!loaded.value || typeof item !== 'string' || !item) return
  // 从全局搜索跳过来要看到目标组，不是设置页自己的搜索结果；落在折叠的高级参数里时自动展开。
  term.value = ''
  if (aiAdvancedSubgroup.value?.items.some(s => s.key === item)) aiAdvancedOpen.value = true
  await nextTick()
  document.querySelector(`[data-setting="${CSS.escape(item)}"]`)?.scrollIntoView({ block: 'center' })
  flashKey.value = item
  clearTimeout(flashTimer)
  flashTimer = setTimeout(() => {
    flashKey.value = ''
  }, 2000)
}, { immediate: true })
onBeforeUnmount(() => clearTimeout(flashTimer))

// 编辑中的设置。改的时候要挑生效日期，所以在弹窗里改，行上只写现在的值和「修改」。值按形式分开存，保存时再组装。
const editorGuard = useRequestGuard()
const editing = ref<Setting | null>(null)
const form = reactive({ choice: '', integer: 0 as number | '', time: '', text: '', open: '', close: '', from: '' })
const integerError = computed(() => editing.value?.kind === 'integer' ? settingIntegerError(editing.value, form.integer) : undefined)

const editingDefaultText = computed(() => {
  const s = editing.value
  if (!s) return ''
  if (s.kind === 'integer' && s.key.endsWith('_cents')) {
    const n = Number(s.default)
    return n === 0 ? '0 分（不限）' : `${yuan(n / 100)}（${n} 分）`
  }
  return settingValueText(s, s.default)
})

const editingIntegerHelp = computed(() => {
  const s = editing.value
  if (!s || s.kind !== 'integer' || !s.key.endsWith('_cents')) return undefined
  const n = Number(form.integer)
  return Number.isFinite(n) && n > 0 ? `单位：分（当前相当于 ${yuan(n / 100)}），0 为不限` : '单位：分，0 为不限'
})

function openEditor(s: Setting) {
  editorGuard.next()
  editing.value = s
  if (s.kind === 'time_range') {
    const r = s.value as { open: string, close: string }
    form.open = r.open
    form.close = r.close
  } else if (s.kind === 'choice') {
    form.choice = s.value as string
  } else if (s.kind === 'integer') {
    form.integer = typeof s.value === 'number' ? s.value : ''
  } else if (s.kind === 'text') {
    form.text = String(s.value ?? '')
  } else {
    form.time = s.value as string
  }
  form.from = today.value
}

// 保存中按钮转圈、不能再点：网慢时连点会发两次修改，修改记录里多出一版。
const settingSaving = ref(false)

async function save(reset: boolean) {
  if (settingSaving.value) return
  settingSaving.value = true
  try {
    await saveSetting(reset)
  } finally {
    settingSaving.value = false
  }
}

async function saveSetting(reset: boolean) {
  const s = editing.value!
  if (!reset && integerError.value) return
  if (!reset && (s.kind === 'time_range' ? timeError(form.open) || timeError(form.close) : !['choice', 'integer', 'text'].includes(s.kind) && timeError(form.time))) return
  const current = editorGuard.hold()
  const value = reset ? null : s.kind === 'time_range' ? { open: form.open, close: form.close } : s.kind === 'choice' ? form.choice : s.kind === 'integer' ? form.integer : s.kind === 'text' ? form.text : form.time
  const { data, error } = await api.POST('/api/ops/change_setting', { body: { key: s.key, value, effective_from: form.from } })
  if (!current()) {
    if (data) load()
    else toast.add({ title: errorText(error), color: 'error' })
    return
  }
  if (data) {
    toast.add({ title: `已保存，${data.effective_from} 起执行`, color: 'success' })
    editing.value = null
    load()
  } else {
    toast.add({ title: errorText(error), color: 'error' })
  }
}

// 业绩比例一起改：一个弹窗、一个生效日期、一次保存，只交改了的那几项（每项各记一条修改记录）。
const ratioOpen = ref(false)
const ratioForm = reactive<Record<string, number | ''>>({})
const ratioFrom = ref('')
const ratioSaving = ref(false)
const ratioGuard = useRequestGuard()
// 一格不合规就不交整批，不能默默跳过这一格。
const ratioError = computed(() => {
  const invalid = ratios.value.find(s => settingIntegerError(s, ratioForm[s.key]))
  if (!invalid) return ''
  return Number.isFinite(ratioForm[invalid.key]) ? '请检查标出的比例' : '有比例未填写'
})
const ratioChanges = computed(() => {
  if (ratioError.value) return []
  return ratios.value
    .filter(s => ratioForm[s.key] !== s.value)
    .map(s => ({ key: s.key, value: ratioForm[s.key] }))
})

function openRatios() {
  ratioGuard.next()
  for (const s of ratios.value) ratioForm[s.key] = typeof s.value === 'number' ? s.value : ''
  ratioFrom.value = today.value
  ratioOpen.value = true
}

async function saveRatios() {
  if (ratioSaving.value || !ratioChanges.value.length) return
  ratioSaving.value = true
  const current = ratioGuard.hold()
  try {
    const { data, error } = await api.POST('/api/ops/change_settings', { body: { effective_from: ratioFrom.value, changes: ratioChanges.value } })
    if (!current()) {
      if (data) load()
      return
    }
    if (!data) {
      toast.add({ title: errorText(error), color: 'error' })
      return
    }
    toast.add({ title: `已保存 ${ratioChanges.value.length} 项，${ratioFrom.value} 起执行`, color: 'success' })
    ratioOpen.value = false
    load()
  } finally {
    ratioSaving.value = false
  }
}

// 门店名：侧栏顶上显示的就是它（app.vue 读的同一份状态）。
const storeName = useState('store-name', () => '')
const renameForm = useModalForm()
const { open: renameOpen, saving: renaming } = renameForm
const newName = ref('')

function editName() {
  renameForm.begin(() => {
    newName.value = storeName.value
  })
}

async function rename() {
  const name = newName.value.trim()
  await renameForm.save(async (current) => {
    const { data, error } = await api.POST('/api/ops/rename_store', { body: { name } })
    if (!current()) return
    if (!data) {
      toast.add({ title: errorText(error), color: 'error' })
      return
    }
    storeName.value = data.name
    renameOpen.value = false
    toast.add({ title: '门店名已改', color: 'success' })
  })
}

// 顾客来源
const sources = ref<components['schemas']['CustomerSource'][]>([])
const sourceName = ref('')
const sourcesGuard = useRequestGuard()

async function loadSources() {
  const request = sourcesGuard.next()
  const { data, error } = await api.POST('/api/ops/list_customer_sources', { body: {} })
  if (!request()) return
  if (data) {
    sources.value = data.items
  } else {
    toast.add({ title: errorText(error), color: 'error' })
  }
}

// 新建等上一次回来再发，回车连按不会建出两个同名来源。
const sourceSaving = ref(false)

async function addSource() {
  if (sourceSaving.value) return
  sourceSaving.value = true
  try {
    const { data, error } = await api.POST('/api/ops/create_customer_source', {
      body: { name: sourceName.value }
    })
    if (data) {
      sourceName.value = ''
    } else {
      toast.add({ title: errorText(error), color: 'error' })
    }
  } finally {
    sourceSaving.value = false
  }
  loadSources()
}

async function saveSource(source: components['schemas']['CustomerSource']) {
  const { data, error } = await api.POST('/api/ops/update_customer_source', { body: source })
  if (!data) {
    toast.add({ title: errorText(error), color: 'error' })
  }
  loadSources()
}

onMounted(loadSources)
</script>

<!-- 照 Notion 设置：左边一列分组目录（上面是搜索框），右边一次一组属性行（样稿 16）；窄屏目录变成顶上一行横向滚动的分组标签。 -->
<template>
  <div>
    <PageDescriptionTail v-if="today">今天是营业日 {{ today }}。</PageDescriptionTail>

    <div class="md:grid md:grid-cols-[192px_minmax(0,720px)] md:gap-12">
      <aside class="mb-6 space-y-3 md:sticky md:top-4 md:mb-0 md:self-start">
        <UInput v-model="term" icon="i-lucide-search" placeholder="搜索设置" aria-label="搜索设置" size="sm" class="w-full" data-testid="settings-search" />
        <div class="relative -mx-4 md:mx-0">
          <nav
            ref="nav"
            aria-label="设置分组"
            class="settings-strip flex scroll-px-4 gap-1 overflow-x-auto ps-4 pe-8 md:flex-col md:gap-0 md:scroll-px-0 md:overflow-visible md:px-0"
            data-testid="settings-sections"
          >
            <div
              v-for="cat in navCategories"
              :key="cat.key"
              class="contents md:mt-4 md:flex md:flex-col md:gap-0.5 md:first:mt-0"
            >
              <p class="hidden px-2 pb-1 text-xs font-medium text-dimmed md:block">{{ cat.label }}</p>
              <button
                v-for="s in cat.items"
                :key="s.key"
                type="button"
                class="inline-flex min-h-8 shrink-0 items-center gap-2 rounded-md px-2 py-1 text-sm whitespace-nowrap transition-colors"
                :class="!searching && section?.key === s.key ? 'bg-selected font-medium text-default' : 'text-muted hover:bg-hover hover:text-default'"
                :aria-current="!searching && section?.key === s.key ? 'page' : undefined"
                :data-testid="`settings-section-${s.key}`"
                @click="openSection(s.key)"
              >
                <span>{{ s.label }}</span>
                <span
                  v-if="changedBySection[s.key]"
                  class="ms-auto text-meta tabular-nums"
                  :class="!searching && section?.key === s.key ? 'text-toned' : 'text-dimmed'"
                  :data-testid="`settings-section-count-${s.key}`"
                >{{ changedBySection[s.key] }}</span>
              </button>
            </div>
          </nav>
          <div aria-hidden="true" class="pointer-events-none absolute inset-y-0 right-0 w-8 bg-gradient-to-l from-page to-transparent md:hidden" />
        </div>
      </aside>

      <div class="min-w-0">
        <LoadError v-if="loadError && !settings.length" title="门店设置加载失败" :hint="loadError" @retry="load()" />

        <section v-else-if="searching" data-testid="settings-results">
          <h2 class="sec mt-0! min-h-7">搜索结果<span class="ms-auto font-normal text-dimmed tabular-nums">{{ hits.length }} 项</span></h2>
          <EmptyState v-if="!hits.length" :title="`没有找到和「${term.trim()}」有关的设置`" />
          <div v-else class="divide-y divide-default border-y border-default">
            <SettingRow v-for="s in hits" :key="s.key" :setting="s" :group-label="groupLabel(s.group)" :editable="can('settings.manage')" @edit="openEditor(s)" />
          </div>
        </section>

        <section v-else-if="section?.key === 'store'" data-setting="store_name">
          <h2 class="sec mt-0! min-h-7">门店</h2>
          <div class="border-y border-default">
            <div class="flex flex-wrap items-start gap-x-6 gap-y-1 py-3 text-sm">
              <div class="min-w-0 flex-1 basis-full md:basis-0">
                <p class="font-medium">门店名</p>
                <p class="text-meta text-muted">显示在侧栏顶上和小票上，改了立即生效</p>
              </div>
              <p class="flex-1 md:w-64 md:flex-none md:text-right">{{ storeName }}</p>
              <div v-if="can('settings.manage')" class="flex w-14 justify-end">
                <UButton v-if="storeName" size="sm" color="neutral" variant="ghost" aria-label="修改门店名" @click="editName">修改</UButton>
              </div>
            </div>
          </div>
        </section>

        <section v-else-if="section?.key === 'sources'" data-setting="customer_sources">
          <h2 class="sec mt-0! min-h-7">顾客来源</h2>
          <p class="-mt-1 mb-2 text-meta text-muted">新建顾客时选的「从哪儿来」</p>
          <div class="divide-y divide-default border-y border-default">
            <div v-for="source in sources" :key="source.id" class="flex min-h-12 items-center gap-2 px-2 py-2 hover:bg-hover">
              <template v-if="can('settings.manage')">
                <UInput v-model="source.name" :aria-label="`顾客来源 ${source.name}`" class="min-w-0 flex-1" :ui="{ base: source.active ? '' : 'text-muted' }" @change="saveSource(source)" />
                <USwitch v-model="source.active" size="sm" :label="source.active ? '启用' : '停用'" :ui="{ label: source.active ? 'sr-only' : 'text-muted' }" @update:model-value="saveSource(source)" />
              </template>
              <template v-else>
                <span class="px-3">{{ source.name }}</span>
                <span v-if="!source.active" class="tag bg-tag-gray">停用</span>
              </template>
            </div>
            <form v-if="can('settings.manage')" class="flex min-h-12 items-center gap-2 px-2 py-2" @submit.prevent="addSource">
              <UInput v-model="sourceName" icon="i-lucide-plus" aria-label="新顾客来源" placeholder="新顾客来源" class="min-w-0 flex-1" />
              <UButton v-if="sourceName || sourceSaving" type="submit" size="sm" color="neutral" variant="ghost" :loading="sourceSaving">添加</UButton>
            </form>
          </div>
        </section>

        <TrendLists v-else-if="section?.key === 'trends'" />

        <PlatformConnections v-else-if="section?.key === 'platforms'" />

        <section v-else-if="section?.key === 'changes'" data-testid="settings-changes">
          <h2 class="sec mt-0! min-h-7">修改记录</h2>
          <div class="overflow-x-auto">
            <EmptyState v-if="!changes.items.value.length" title="还没有修改过设置" />
            <table v-else class="data-table">
              <thead class="text-left">
                <tr><th scope="col">时间</th><th scope="col">修改人</th><th scope="col">设置</th><th scope="col">改前</th><th scope="col">改后</th><th scope="col">生效日期</th></tr>
              </thead>
              <tbody>
                <tr v-for="c in changes.items.value" :key="c.id">
                  <td class="tabular-nums whitespace-nowrap">{{ storeDateTimeCell(c.changed_at) }}</td>
                  <td>{{ c.changed_by.name }}</td>
                  <td>{{ c.label }}</td>
                  <td>{{ settingValueText(settingOf(c.key), c.old_value) }}{{ c.old_is_default ? '（默认）' : '' }}</td>
                  <td>{{ settingValueText(settingOf(c.key), c.value) }}{{ c.is_default ? '（恢复默认）' : '' }}</td>
                  <td class="tabular-nums whitespace-nowrap">{{ c.effective_from }}</td>
                </tr>
              </tbody>
            </table>
            <UButton v-if="changes.hasMore.value" :loading="changes.loading.value" size="sm" color="neutral" variant="ghost" class="mt-2" @click="changes.loadMore">加载更多</UButton>
          </div>
        </section>

        <template v-else-if="section">
          <section :data-setting-group="section.label">
            <h2 class="sec mt-0! min-h-7">
              {{ section.label }}
              <span class="ms-auto font-normal text-dimmed tabular-nums" data-testid="settings-changed">{{ changedBySection[section.key] ? `改过 ${changedBySection[section.key]} 项` : '都是系统默认' }}</span>
            </h2>
            <div v-if="section.key === 'ai'" class="space-y-6">
              <div v-for="sub in aiPrimarySubgroups" :key="sub.key" :data-ai-subgroup="sub.key">
                <h3 class="mb-2 text-meta font-medium text-muted">{{ sub.label }}</h3>
                <div class="divide-y divide-default border-y border-default">
                  <SettingRow v-for="s in sub.items" :key="s.key" :setting="s" :editable="can('settings.manage')" :class="flashKey === s.key ? 'bg-hover' : ''" @edit="openEditor(s)" />
                </div>
              </div>
              <div v-if="aiAdvancedSubgroup" data-ai-subgroup="budget">
                <button
                  type="button"
                  class="flex w-full items-center gap-2 rounded-md py-2 text-start text-meta font-medium text-muted transition-colors hover:text-default"
                  :aria-expanded="aiAdvancedOpen"
                  data-testid="ai-advanced-toggle"
                  @click="aiAdvancedOpen = !aiAdvancedOpen"
                >
                  <UIcon
                    name="i-lucide-chevron-right"
                    class="size-4 shrink-0 text-dimmed transition-transform"
                    :class="aiAdvancedOpen ? 'rotate-90' : ''"
                    aria-hidden="true"
                  />
                  <span>高级参数（一般不用改）</span>
                  <span class="ms-auto font-normal text-dimmed tabular-nums">
                    {{ aiAdvancedSubgroup.items.length }} 项<template v-if="aiAdvancedChanged"> · 改过 {{ aiAdvancedChanged }} 项</template>
                  </span>
                </button>
                <div v-if="aiAdvancedOpen" class="mt-1 divide-y divide-default border-y border-default">
                  <SettingRow v-for="s in aiAdvancedSubgroup.items" :key="s.key" :setting="s" :editable="can('settings.manage')" :class="flashKey === s.key ? 'bg-hover' : ''" @edit="openEditor(s)" />
                </div>
              </div>
            </div>
            <div v-else class="divide-y divide-default border-y border-default">
              <template v-for="row in rows" :key="row.kind === 'setting' ? row.setting.key : 'ratios'">
                <SettingRow v-if="row.kind === 'setting'" :setting="row.setting" :editable="can('settings.manage')" :class="flashKey === row.setting.key ? 'bg-hover' : ''" @edit="openEditor(row.setting)" />
                <div v-else data-setting="performance_ratios" class="py-3 text-sm">
                  <div class="flex items-start gap-6">
                    <div class="min-w-0 flex-1">
                      <p class="font-medium">各支付方式业绩比例</p>
                      <p class="text-meta text-pretty text-muted">每种支付方式付的钱按百分之几计入业绩；次卡按单次金额的百分之几计入耗卡业绩</p>
                    </div>
                    <div v-if="can('settings.manage')" class="flex w-14 justify-end">
                      <UButton size="sm" color="neutral" variant="ghost" aria-label="修改各支付方式业绩比例" @click="openRatios">修改</UButton>
                    </div>
                  </div>
                  <div class="mt-2 overflow-x-auto">
                    <table class="data-table w-full" data-testid="ratio-table">
                      <thead class="text-left">
                        <tr><th scope="col">支付方式</th><th scope="col" class="text-right">比例</th><th scope="col">生效日期</th></tr>
                      </thead>
                      <tbody>
                        <tr v-for="s in ratios" :key="s.key" :data-setting="s.key" :class="flashKey === s.key ? 'bg-hover' : ''">
                          <td>{{ ratioName(s.label) }}</td>
                          <td class="text-right tabular-nums">{{ s.value }}%</td>
                          <td class="text-muted">
                            {{ s.is_default ? '系统默认' : `${s.effective_from} 起` }}
                            <span v-for="u in s.upcoming" :key="u.effective_from" class="ms-2 whitespace-nowrap">
                              <span class="tag bg-tag-yellow">已安排</span> {{ u.effective_from }} 起改为 {{ u.value }}%{{ u.is_default ? '（系统默认）' : '' }}
                            </span>
                          </td>
                        </tr>
                      </tbody>
                    </table>
                  </div>
                </div>
              </template>
            </div>
          </section>
          <AiUsage v-if="section.key === 'ai' && can('settings.manage')" />
        </template>
      </div>
    </div>

    <UModal v-model:open="renameOpen" title="修改门店名">
      <template #body>
        <UFormField label="门店名" required><UInput v-model="newName" :maxlength="100" class="w-full" aria-label="门店名" /></UFormField>
      </template>
      <template #footer>
        <ModalActions @cancel="renameOpen = false">
          <template #leading>
            <span v-if="!newName.trim()" class="text-meta text-muted">填写新门店名后再保存</span>
            <span v-else-if="newName.trim() === storeName" class="text-meta text-muted">门店名未改动</span>
          </template>
          <UButton :loading="renaming" :disabled="!newName.trim() || newName.trim() === storeName" @click="rename">保存</UButton>
        </ModalActions>
      </template>
    </UModal>

    <UModal :open="!!editing" :title="`修改${editing?.label ?? ''}`" :description="editing ? `系统默认：${editingDefaultText}` : undefined" @update:open="v => { if (!v) editing = null }">
      <template #body>
        <div v-if="editing" class="space-y-5">
          <div v-if="editing.kind === 'time_range'" class="grid grid-cols-1 gap-4 sm:grid-cols-2">
            <UFormField label="开门" :error="timeError(form.open)"><TimeInput v-model="form.open" class="w-full" /></UFormField>
            <UFormField label="关门" :error="timeError(form.close)"><TimeInput v-model="form.close" class="w-full" /></UFormField>
          </div>
          <UFormField v-else-if="editing.kind === 'choice'" label="选项"><USelect v-model="form.choice" aria-label="选项" :items="editing.options" value-key="value" label-key="label" class="w-full" /></UFormField>
          <UFormField v-else-if="editing.kind === 'integer'" :label="editing.label" :error="integerError" :help="editingIntegerHelp ?? (form.integer === 0 ? editing.hint : undefined)">
            <UInput v-model.number="form.integer" type="number" :min="editing.min" :max="editing.max" :step="1" class="w-full" />
          </UFormField>
          <UFormField v-else-if="editing.kind === 'text'" :label="editing.label"><UInput v-model="form.text" :maxlength="editing.max" :aria-label="editing.label" class="w-full" /></UFormField>
          <UFormField v-else label="时间" :error="timeError(form.time)"><TimeInput v-model="form.time" class="w-full" /></UFormField>
          <UFormField label="生效日期"><DateInput v-model="form.from" :min="today" /></UFormField>
        </div>
      </template>
      <template #footer>
        <ModalActions @cancel="editing = null">
          <template #leading>
            <UButton color="neutral" variant="ghost" :disabled="settingSaving" @click="save(true)">恢复系统默认</UButton>
          </template>
          <UButton :loading="settingSaving" :disabled="!!integerError" @click="save(false)">保存</UButton>
        </ModalActions>
      </template>
    </UModal>

    <UModal v-model:open="ratioOpen" title="修改各支付方式业绩比例">
      <template #body>
        <div class="space-y-5">
          <div class="overflow-x-auto">
            <table class="data-table w-full">
              <thead class="text-left">
                <tr><th scope="col">支付方式</th><th scope="col" class="text-right">比例（%）</th><th scope="col">系统默认</th></tr>
              </thead>
              <tbody>
                <tr v-for="s in ratios" :key="s.key" :data-ratio="s.key">
                  <td>{{ ratioName(s.label) }}</td>
                  <td class="text-right">
                    <UFormField :error="settingIntegerError(s, ratioForm[s.key])">
                      <UInput v-model.number="ratioForm[s.key]" type="number" :min="s.min" :max="s.max" :step="1" size="sm" class="w-24" :aria-label="`${ratioName(s.label)}比例`" />
                    </UFormField>
                  </td>
                  <td class="text-muted tabular-nums">{{ s.default }}%</td>
                </tr>
              </tbody>
            </table>
          </div>
          <UFormField label="生效日期"><DateInput v-model="ratioFrom" :min="today" /></UFormField>
        </div>
      </template>
      <template #footer>
        <ModalActions @cancel="ratioOpen = false">
          <template #leading>
            <span class="text-meta text-muted" data-testid="ratio-dirty">{{ ratioError || (ratioChanges.length ? `已修改 ${ratioChanges.length} 项` : '没有修改') }}</span>
          </template>
          <UButton :loading="ratioSaving" :disabled="!ratioChanges.length" @click="saveRatios">保存</UButton>
        </ModalActions>
      </template>
    </UModal>
  </div>
</template>

<style scoped>
.settings-strip {
  scrollbar-width: none;
}
.settings-strip::-webkit-scrollbar {
  display: none;
}
</style>
