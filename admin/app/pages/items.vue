<script setup lang="ts">
import type { components } from '~/utils/api'

definePageMeta({ permission: 'settings.manage', title: '项目与价格', description: '价格按员工级别分，没列的级别用标准价。' })
type Item = components['schemas']['Item']
type Level = components['schemas']['Level']
type Position = components['schemas']['Position']
type ItemCategory = components['schemas']['ItemCategory']
const api = useApi()
const toast = useToast()
const { can } = useMe()
const items = ref<Item[]>([])
const levels = ref<Level[]>([])
const cardTypes = ref<components['schemas']['CardType'][]>([])
const positions = ref<Position[]>([])
const categories = ref<ItemCategory[]>([])
// 一次都没读到过时原地给「重试」，别写成「还没有…」让人以为要重新建；已经有数据（刷新失败）时弹提示就够（usePageLoad）。
const { loading, error: loadError, load } = usePageLoad({
  refreshOn: ['catalog'],
  fetch: () => [
    api.POST('/api/ops/list_items', { body: {} }),
    api.POST('/api/ops/list_levels', { body: {} }),
    api.POST('/api/ops/list_positions', { body: {} }),
    api.POST('/api/ops/list_card_types', { body: {} }),
    api.POST('/api/ops/list_item_categories', { body: {} })
  ],
  apply: ([i, l, p, t, c]) => {
    items.value = i.data!.items
    levels.value = l.data!.items
    positions.value = p.data!.items
    cardTypes.value = t.data!.items
    categories.value = c.data!.items
  },
  hasData: () => items.value.length > 0
})

// 本月每个项目做了几次（要 report.view）：补充信息，取不到就不写。
const times = ref(new Map<string, number>())

const storeToday = useStoreToday()

async function loadTimes() {
  if (!can('report.view')) return
  const today = (await storeToday.load())?.business_date
  if (!today) return
  const r = await api.POST('/api/ops/get_item_report', { body: { from: monthStart(today), to: today } })
  if (r.data) times.value = new Map(r.data.rows.map(row => [row.item_id, row.times]))
}

// 「今天」的色块按颜色和时长画：这两样没定的先提出来，一个弹窗里补完。
const { unsure, load: loadKinds } = useItemKinds()
const basics = useTemplateRef('basics')
const services = computed(() => items.value.filter(i => i.active && i.kind === 'service'))
const missing = computed(() => [
  { count: services.value.filter(i => !i.duration_minutes).length, text: '没填时长，按半小时画' },
  { count: services.value.filter(i => unsure.value.has(i.id)).length, text: '颜色还没定' }
].filter(part => part.count).map(part => `${part.count} 个${part.text}`).join('；'))

onMounted(() => {
  load()
  loadTimes()
})

const editor = useModalForm()
const { open, saving } = editor
const editing = ref<Item | null>(null)
const name = ref('')
const kind = ref<Item['kind']>('service')
const price = ref('0.00')
const discountable = ref(true)
const durationMinutes = ref('0')
const bookable = ref(true)
const active = ref(true)
const categoryId = ref('none')
const aliases = ref<string[]>([])
let nextRowKey = 1
const positionRows = ref<{ _key: number, position_id: string, required: boolean, share_percent: string }[]>([])
const memberRows = ref<{ _key: number, target_id: string, price: string }[]>([])
const memberOptions = computed(() => cardTypes.value.filter(t => t.active || editing.value?.member_prices.some(p => p.card_type_id === t.id)).map(t => ({ label: t.name + (t.active ? '' : '（停用）'), value: t.id })))
const levelRows = ref<{ _key: number, target_id: string, price: string }[]>([])
const levelOptions = computed(() => levels.value.filter(l => l.active || editing.value?.level_prices.some(p => p.level_id === l.id)).map(l => ({ label: l.name + (l.active ? '' : '（停用）'), value: l.id })))
const categoryOptions = computed(() => [
  { label: '无分类', value: 'none' },
  ...categories.value.filter(c => c.active || c.id === categoryId.value).map(c => ({ label: c.name + (c.active ? '' : '（停用）'), value: c.id }))
])

function positionOptions(index: number) {
  return positions.value.filter(p => p.active || editing.value?.positions[index]?.position_id === p.id).map(p => ({ label: p.name + (p.active ? '' : '（停用）'), value: p.id }))
}

function openEditor(item: Item | null) {
  editor.begin(() => {
    editing.value = item
    name.value = item?.name ?? ''
    kind.value = item?.kind ?? 'service'
    price.value = item?.price ?? '0.00'
    discountable.value = item?.discountable ?? true
    durationMinutes.value = String(item?.duration_minutes ?? 0)
    bookable.value = item?.bookable ?? true
    active.value = item?.active ?? true
    categoryId.value = item?.category?.id ?? 'none'
    aliases.value = [...(item?.aliases ?? [])]
    positionRows.value = item?.positions.map(p => ({ _key: nextRowKey++, position_id: p.position_id, required: p.required, share_percent: p.share_percent == null ? '' : String(p.share_percent) })) ?? []
    memberRows.value = item?.member_prices.map(m => ({ _key: nextRowKey++, target_id: m.card_type_id, price: m.price })) ?? []
    levelRows.value = item?.level_prices.map(l => ({ _key: nextRowKey++, target_id: l.level_id, price: l.price })) ?? []
  })
}

function addPositionRow() {
  positionRows.value.push({ _key: nextRowKey++, position_id: positions.value.find(p => p.active)?.id ?? '', required: false, share_percent: '' })
}

function addPriceRow(rows: { _key: number, target_id: string, price: string }[], list: { id: string, active: boolean }[]) {
  rows.push({ _key: nextRowKey++, target_id: list.find(x => x.active)?.id ?? '', price: '0.00' })
}

function move(index: number, offset: number) {
  const rows = positionRows.value
  const target = index + offset
  if (target < 0 || target >= rows.length) return
  ;[rows[index], rows[target]] = [rows[target]!, rows[index]!]
}

async function save() {
  const body = {
    name: name.value, kind: kind.value, price: price.value, discountable: discountable.value,
    duration_minutes: Number(durationMinutes.value), bookable: bookable.value,
    category_id: categoryId.value === 'none' ? null : categoryId.value,
    // 手工费本店不用（美管加里也没有），界面不显示；编辑时原样带回已有的值，新建为无。
    labor_fee_amount: editing.value?.labor_fee_amount ?? null,
    labor_fee_percent: editing.value?.labor_fee_percent ?? null,
    positions: positionRows.value.map(p => ({ position_id: p.position_id, required: p.required, share_percent: p.share_percent === '' ? null : Number(p.share_percent) })),
    member_prices: memberRows.value.map(m => ({ card_type_id: m.target_id, price: m.price })),
    level_prices: levelRows.value.map(l => ({ level_id: l.target_id, price: l.price })),
    aliases: [...aliases.value]
  }
  await editor.save(async (current) => {
    const verb = editing.value ? '已改好' : '已新建'
    const result = editing.value
      ? await api.POST('/api/ops/update_item', { body: { ...body, id: editing.value.id, active: active.value } })
      : await api.POST('/api/ops/create_item', { body })
    if (!current()) return
    if (result.data) {
      open.value = false
      toast.add({ title: `${verb}项目「${body.name}」，开单和预约都能选`, color: 'success' })
      await Promise.all([load(), loadKinds()])
    } else toast.add({ title: errorText(result.error), color: 'error' })
  })
}

// 名册：页签是类别，按类别分组，类别按设置里的顺序，未归类放最后；停用的收在最底下一行。
const tab = ref('all')
const search = ref('')
const showInactive = ref(false)
const levelNames = computed(() => new Map(levels.value.map(l => [l.id, l.name])))
const matches = (item: Item) => {
  const term = search.value.trim()
  return !term || item.name.includes(term) || item.aliases.some(a => a.includes(term))
}
const inactive = computed(() => items.value.filter(i => !i.active && matches(i)))

// 在用的项目按类别分组。
function grouped(keep: (item: Item, category: string) => boolean) {
  const order = new Map(categories.value.map((c, index) => [c.id, index]))
  const map = new Map<string, { key: string, name: string, rank: number, items: Item[] }>()
  for (const item of items.value) {
    const key = item.category?.id ?? 'none'
    if (!keep(item, key)) continue
    if (!map.has(key)) map.set(key, { key, name: item.category?.name ?? '未归类', rank: order.get(key) ?? Number.MAX_SAFE_INTEGER, items: [] })
    map.get(key)!.items.push(item)
  }
  return [...map.values()].sort((a, b) => a.rank - b.rank)
}

const groups = computed(() => grouped((item, key) => item.active && matches(item) && (tab.value === 'all' || tab.value === key)))
const serviceGroups = computed(() => grouped(item => item.active && item.kind === 'service'))

// 页签：全部 + 有在用项目的类别。
const tabs = computed(() => {
  const used = new Map<string, string>()
  for (const item of items.value) if (item.active) used.set(item.category?.id ?? 'none', item.category?.name ?? '未归类')
  const order = new Map(categories.value.map((c, index) => [c.id, index]))
  return [
    { key: 'all', label: '全部' },
    ...[...used].sort((a, b) => (order.get(a[0]) ?? Number.MAX_SAFE_INTEGER) - (order.get(b[0]) ?? Number.MAX_SAFE_INTEGER)).map(([key, label]) => ({ key, label }))
  ]
})
watch(tabs, (list) => {
  if (!list.some(t => t.key === tab.value)) tab.value = 'all'
})

// 名字下一句话：时长、各级别价、卖品和不常见的设置、本月做了几次。
function itemMeta(item: Item) {
  const count = times.value.get(item.id)
  return [
    item.duration_minutes ? `约 ${item.duration_minutes} 分钟` : item.kind === 'service' ? '未填时长' : '',
    ...item.level_prices.map(l => `${levelNames.value.get(l.level_id) ?? '级别'} ${yuan(l.price)}`),
    item.kind === 'goods' ? '卖品' : '',
    item.kind === 'service' && !item.bookable ? '不能预约' : '',
    item.discountable ? '' : '不打折',
    count ? `本月${item.kind === 'goods' ? '售出' : '服务'} ${count} 次` : ''
  ].filter(Boolean).join(' · ')
}
</script>

<template>
  <div class="space-y-4">
    <PageActions>
      <UButton v-if="services.length && !missing" color="neutral" variant="ghost" icon="i-lucide-palette" @click="basics?.start()">颜色和时长</UButton>
      <PrimaryAction>
        <UButton @click="openEditor(null)">新建项目</UButton>
      </PrimaryAction>
    </PageActions>
    <div v-if="missing" class="flex flex-wrap items-center gap-2 rounded-card bg-notice px-4 py-2 text-sm text-default" role="status" data-testid="items-missing">
      <span class="me-auto">{{ missing }}</span>
      <UButton size="sm" color="neutral" variant="ghost" icon="i-lucide-list-checks" @click="basics?.start()">一起补上</UButton>
    </div>
    <div class="flex flex-wrap items-center gap-x-3 gap-y-2">
      <ViewTabs v-model="tab" :items="tabs" label="项目类别" />
      <UInput v-model="search" variant="ghost" size="sm" icon="i-lucide-search" :placeholder="search ? '' : '项目名'" aria-label="搜索项目" class="ms-auto w-40" />
    </div>
    <ListView :loading="loading" :error="loadError" :empty="!items.length" error-title="项目加载失败" empty-title="还没有项目" @retry="load()">
      <EmptyState v-if="!groups.length && search.trim()" title="没有找到这个项目" />
      <section v-for="group in groups" :key="group.key" :data-category="group.name">
        <h2 class="mb-1 text-meta text-muted">{{ group.name }}<span class="ms-2">{{ group.items.length }} 个</span></h2>
        <div class="row-list">
          <button
            v-for="item in group.items"
            :key="item.id"
            type="button"
            :data-item="item.name"
            class="-mx-3 flex w-[calc(100%+1.5rem)] items-center gap-3 rounded-card px-3 py-3 text-start hover:bg-hover"
            @click="openEditor(item)"
          >
            <ItemMark :ids="[item.id]" :goods="item.kind === 'goods'" class="sm:hidden" />
            <span class="block min-w-0 flex-1 sm:w-56 sm:flex-none">
              <span class="block font-medium">{{ item.name }}</span>
              <span v-if="itemMeta(item)" class="block truncate text-meta text-muted">{{ itemMeta(item) }}</span>
            </span>
            <!-- 颜色是哪类项目，长度是做多久（一分钟一个像素，最长画四小时）。 -->
            <span class="flex min-w-0 flex-1 overflow-hidden max-sm:hidden"><ItemMark :ids="[item.id]" :goods="item.kind === 'goods'" :minutes="item.duration_minutes ? Math.min(item.duration_minutes, 240) : undefined" /></span>
            <!-- 价钱就是标准价（页面说明里写了），每行不再重复「标准价」三个字。 -->
            <span class="block shrink-0 text-right tabular-nums" :class="zeroText(item.price) ? 'text-dimmed' : ''">{{ yuan(item.price) }}</span>
          </button>
        </div>
      </section>
    </ListView>
    <section v-if="inactive.length" data-testid="inactive-items">
      <UButton color="neutral" variant="ghost" size="sm" class="-mx-2 text-muted" :trailing-icon="showInactive ? 'i-lucide-chevron-down' : 'i-lucide-chevron-right'" :aria-expanded="showInactive" @click="showInactive = !showInactive">已停用 {{ inactive.length }} 个</UButton>
      <div v-if="showInactive" class="row-list">
        <button
          v-for="item in inactive"
          :key="item.id"
          type="button"
          :data-item="item.name"
          class="-mx-3 flex w-[calc(100%+1.5rem)] items-center gap-3 rounded-card px-3 py-3 text-start text-muted hover:bg-hover"
          @click="openEditor(item)"
        >
          <span class="block min-w-0 flex-1">
            <span class="block">{{ item.name }} <span class="tag bg-tag-gray">停用</span></span>
            <span v-if="itemMeta(item)" class="block truncate text-meta">{{ itemMeta(item) }}</span>
          </span>
          <span class="block shrink-0 tabular-nums" :class="zeroText(item.price) ? 'text-dimmed' : ''">{{ yuan(item.price) }}</span>
        </button>
      </div>
    </section>
    <ItemBasicsModal ref="basics" :groups="serviceGroups" @saved="load()" />
    <FormModal v-model:open="open" :title="editing ? '编辑项目' : '新建项目'" :ui="{ content: 'sm:max-w-[600px]' }" submit-label="保存" :loading="saving" @submit="save">
      <UFormField label="项目名称"><UInput v-model="name" aria-label="项目名称" :maxlength="40" class="w-full" /></UFormField>
      <AliasField v-model="aliases" placeholder="例如：大波浪" />
      <div class="grid grid-cols-2 gap-3">
        <UFormField label="种类"><MethodPicker v-model="kind" label="种类" :items="[{ label: '服务', value: 'service' as const }, { label: '卖品', value: 'goods' as const }]" /></UFormField>
        <UFormField label="类别"><USelect v-model="categoryId" aria-label="类别" :items="categoryOptions" class="w-full" /></UFormField>
      </div>
      <div class="grid grid-cols-2 gap-3">
        <UFormField label="标准价"><UInput v-model="price" aria-label="标准价" inputmode="decimal" class="w-full" /></UFormField>
        <UFormField label="服务时长（分钟）"><UInput v-model="durationMinutes" type="number" min="0" max="600" aria-label="服务时长（分钟）" class="w-full" /></UFormField>
      </div>
      <div class="flex items-center gap-6">
        <USwitch v-model="bookable" label="可以预约" />
        <USwitch v-model="discountable" label="可以打折" />
      </div>
      <FieldGroup label="项目岗位">
        <div v-for="(row, index) in positionRows" :key="row._key" class="flex flex-wrap items-center gap-2" data-testid="position-row">
          <USelect v-model="row.position_id" :aria-label="`岗位${index + 1}`" :items="positionOptions(index)" placeholder="选择岗位" class="min-w-36 flex-1" />
          <UCheckbox v-model="row.required" label="必填" />
          <UInput v-model="row.share_percent" type="number" min="0" max="100" placeholder="比例 %" class="w-24" :aria-label="`岗位${index + 1}比例`" />
          <UButton :disabled="index === 0" icon="i-lucide-arrow-up" color="neutral" variant="ghost" aria-label="上移" @click="move(index, -1)" />
          <UButton :disabled="index === positionRows.length - 1" icon="i-lucide-arrow-down" color="neutral" variant="ghost" aria-label="下移" @click="move(index, 1)" />
          <UButton color="error" variant="ghost" icon="i-lucide-x" aria-label="移除岗位" @click="positionRows.splice(index, 1)" />
        </div>
        <UButton color="neutral" class="-ms-2 self-start text-muted hover:text-default" variant="ghost" @click="addPositionRow">添加岗位</UButton>
      </FieldGroup>
      <PriceRowsField label="级别价" :rows="levelRows" :options="levelOptions" row-testid="level-row" select-prefix="级别" select-placeholder="选择级别" price-prefix="级别价" remove-label="移除级别价" add-label="添加级别价" @add="addPriceRow(levelRows, levels)" @remove="levelRows.splice($event, 1)" />
      <PriceRowsField label="会员价" :rows="memberRows" :options="memberOptions" row-testid="member-row" select-prefix="卡类型" select-placeholder="选择卡类型" price-prefix="会员价" remove-label="移除会员价" add-label="添加会员价" @add="addPriceRow(memberRows, cardTypes)" @remove="memberRows.splice($event, 1)" />
      <USwitch v-if="editing" v-model="active" label="启用项目" />
    </FormModal>
  </div>
</template>
