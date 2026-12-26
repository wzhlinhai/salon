<script setup lang="ts">
import type { components } from '~/utils/api'

definePageMeta({ permission: 'settings.manage', title: '项目与价格' })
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
  { count: services.value.filter(i => !i.duration_minutes).length, text: '未填时长，按 30 分钟计' },
  { count: services.value.filter(i => unsure.value.has(i.id)).length, text: '未设置颜色' }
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
    const verb = editing.value ? '已更新' : '已新建'
    const result = editing.value
      ? await api.POST('/api/ops/update_item', { body: { ...body, id: editing.value.id, active: active.value } })
      : await api.POST('/api/ops/create_item', { body })
    if (!current()) return
    if (result.data) {
      open.value = false
      toast.add({ title: `${verb}项目「${body.name}」，可用于开单和预约`, color: 'success' })
      await Promise.all([load(), loadKinds()])
    } else toast.add({ title: errorText(result.error), color: 'error' })
  })
}

// 名册：页签是类别，按类别分组，类别按设置里的顺序，未归类放最后；停用的收在最底下一行。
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
const tab = useQueryChoice('tab', () => tabs.value.map(t => t.key), 'all')

// 名字下一行只写和别人不一样的：卖品、不可预约、无折扣。
function itemMeta(item: Item) {
  return [
    item.kind === 'goods' ? '卖品' : '',
    item.kind === 'service' && !item.bookable ? '不可预约' : '',
    item.discountable ? '' : '无折扣'
  ].filter(Boolean).join('，')
}

const levelText = (item: Item) => item.level_prices.map(l => `${levelNames.value.get(l.level_id) ?? '级别'} ${yuan(l.price)}`).join('，')
const sections = computed(() => [
  ...groups.value.map(g => ({ ...g, title: `${g.name} ${g.items.length} 个`, off: false })),
  ...(showInactive.value && inactive.value.length ? [{ key: 'off', name: '已停用', title: '已停用', items: inactive.value, off: true }] : [])
])
</script>

<template>
  <div class="space-y-6">
    <PageActions>
      <UButton v-if="services.length && !missing" color="neutral" variant="ghost" @click="basics?.start()">颜色和时长</UButton>
      <PrimaryAction>
        <UButton @click="openEditor(null)">新建项目</UButton>
      </PrimaryAction>
    </PageActions>
    <div class="flex flex-wrap items-center gap-x-3 gap-y-3">
      <ViewTabs v-model="tab" :items="tabs" label="项目类别" />
      <UInput v-model="search" icon="i-lucide-search" placeholder="项目名" aria-label="搜索项目" class="ms-auto w-56 max-sm:ms-0 max-sm:w-full" :ui="{ base: 'rounded-full' }" />
    </div>
    <div v-if="missing" class="flex flex-wrap items-center gap-3 text-sm text-muted" role="status" data-testid="items-missing">
      <span>{{ missing }}</span>
      <UButton size="sm" color="neutral" variant="ghost" @click="basics?.start()">批量填写</UButton>
    </div>
    <ListView :loading="loading" :error="loadError" :empty="!items.length" error-title="项目加载失败" empty-title="暂无项目" @retry="load()">
      <EmptyState v-if="!groups.length && search.trim()" title="未找到项目" />
      <div class="items">
        <div v-if="groups.length" class="line head" aria-hidden="true">
          <span>项目</span><span class="wide">级别价</span><span>时长</span><span class="wide text-right">本月</span><span class="text-right">标准价</span>
        </div>
        <section v-for="group in sections.filter(g => !g.off)" :key="group.key" :data-category="group.name">
          <h2 class="pt-5 pb-1 text-meta text-dimmed">{{ group.title }}</h2>
          <button v-for="item in group.items" :key="item.id" type="button" :data-item="item.name" class="line item" :class="group.off && 'text-dimmed'" @click="openEditor(item)">
            <span class="min-w-0">
              <span class="block truncate font-medium">{{ item.name }}</span>
              <span v-if="group.off || itemMeta(item)" class="block truncate text-meta text-dimmed">{{ [group.off ? '停用' : '', itemMeta(item)].filter(Boolean).join('，') }}</span>
            </span>
            <span class="wide truncate text-sm text-muted">{{ levelText(item) || '—' }}</span>
            <span :class="!item.duration_minutes && 'text-dimmed'">{{ item.duration_minutes ? `约 ${item.duration_minutes} 分钟` : item.kind === 'service' ? '未填时长' : '—' }}</span>
            <span class="wide text-right" :class="!times.get(item.id) && 'text-dimmed'">{{ times.get(item.id) ? `${times.get(item.id)} 次` : '—' }}</span>
            <span class="text-right font-medium" :class="zeroText(item.price) && 'text-dimmed'">{{ yuan(item.price) }}</span>
          </button>
        </section>
        <section v-if="inactive.length" data-testid="inactive-items" class="pt-6">
          <UButton color="neutral" variant="ghost" size="sm" class="mx-3" :aria-expanded="showInactive" @click="showInactive = !showInactive">已停用 {{ inactive.length }} 个</UButton>
          <template v-for="group in sections.filter(g => g.off)" :key="group.key">
            <button v-for="item in group.items" :key="item.id" type="button" :data-item="item.name" class="line item" :class="group.off && 'text-dimmed'" @click="openEditor(item)">
              <span class="min-w-0">
                <span class="block truncate font-medium">{{ item.name }}</span>
                <span v-if="group.off || itemMeta(item)" class="block truncate text-meta text-dimmed">{{ [group.off ? '停用' : '', itemMeta(item)].filter(Boolean).join('，') }}</span>
              </span>
              <span class="wide truncate text-sm text-muted">{{ levelText(item) || '—' }}</span>
              <span :class="!item.duration_minutes && 'text-dimmed'">{{ item.duration_minutes ? `约 ${item.duration_minutes} 分钟` : item.kind === 'service' ? '未填时长' : '—' }}</span>
              <span class="wide text-right" :class="!times.get(item.id) && 'text-dimmed'">{{ times.get(item.id) ? `${times.get(item.id)} 次` : '—' }}</span>
              <span class="text-right font-medium" :class="zeroText(item.price) && 'text-dimmed'">{{ yuan(item.price) }}</span>
            </button>
          </template>
        </section>
      </div>
    </ListView>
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
        <USwitch v-model="bookable" label="可预约" />
        <USwitch v-model="discountable" label="可打折" />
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
        <UButton color="neutral" class="self-start text-muted hover:text-default" variant="ghost" @click="addPositionRow">添加岗位</UButton>
      </FieldGroup>
      <PriceRowsField label="级别价" :rows="levelRows" :options="levelOptions" row-testid="level-row" select-prefix="级别" select-placeholder="选择级别" price-prefix="级别价" remove-label="移除级别价" add-label="添加级别价" @add="addPriceRow(levelRows, levels)" @remove="levelRows.splice($event, 1)" />
      <PriceRowsField label="会员价" :rows="memberRows" :options="memberOptions" row-testid="member-row" select-prefix="卡类型" select-placeholder="选择卡类型" price-prefix="会员价" remove-label="移除会员价" add-label="添加会员价" @add="addPriceRow(memberRows, cardTypes)" @remove="memberRows.splice($event, 1)" />
      <USwitch v-if="editing" v-model="active" label="启用项目" />
    </FormModal>
  </div>
</template>

<style scoped>
.items { margin: 0 -12px; }
.items h2 { padding-inline: 12px; }
.line { display: grid; width: 100%; grid-template-columns: minmax(0, 1.2fr) minmax(0, 1fr) 110px 70px 110px; align-items: center; gap: 20px; padding: 12px; font-size: 15px; text-align: start; font-variant-numeric: tabular-nums; }
.head { padding-block: 0; font-size: 13px; color: var(--ui-text-dimmed); }
.item { min-height: 56px; border-bottom: 1px solid var(--color-line); }
.item:hover { background: var(--color-row-hover); }
@media (width < 1000px) {
  .line { grid-template-columns: minmax(0, 1fr) auto 76px; gap: 12px; }
  .wide { display: none; }
}
</style>
