<script setup lang="ts">
import type { components } from '~/utils/api'
import type { MoreAction } from '~/components/MoreMenu.vue'
import type { PositionRow } from '~/components/PositionRows.vue'
import { settingIntegerError } from '~/utils/settingsPages'

// 项目与价格：按类别排，每类一块；点类别名改它的名字和业绩比例，点项目改这个项目。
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
  keep: { name: 'settings-items', refs: { items, levels, positions, cardTypes, categories } },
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

// 经营页的「项目收入」按报表分类汇总，预约占多久看时长：这两样没定的先提出来，一个弹窗里补完。
const { unsure, load: loadKinds } = useItemKinds()
const basics = useTemplateRef('basics')
const services = computed(() => items.value.filter(i => i.active && i.kind === 'service'))
const missing = computed(() => [
  { count: services.value.filter(i => !i.duration_minutes).length, text: '未填时长，按 30 分钟计' },
  { count: services.value.filter(i => unsure.value.has(i.id)).length, text: '未选报表分类' }
].filter(part => part.count).map(part => `${part.count} 个${part.text}`).join('；'))
// 没设岗位的服务，开单时选不了做的人，业绩没处记：单独提醒，一次设完。
const positionsModal = useTemplateRef('positionsModal')
const noPosition = computed(() => services.value.filter(i => !i.positions.length))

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
const positionRows = ref<PositionRow[]>([])
const memberRows = ref<{ _key: number, target_id: string, price: string }[]>([])
const memberOptions = computed(() => cardTypes.value.filter(t => t.active || editing.value?.member_prices.some(p => p.card_type_id === t.id)).map(t => ({ label: t.name + (t.active ? '' : '（停用）'), value: t.id })))
const levelRows = ref<{ _key: number, target_id: string, price: string }[]>([])
const levelOptions = computed(() => levels.value.filter(l => l.active || editing.value?.level_prices.some(p => p.level_id === l.id)).map(l => ({ label: l.name + (l.active ? '' : '（停用）'), value: l.id })))
const categoryOptions = computed(() => [
  { label: '无分类', value: 'none' },
  ...categories.value.filter(c => c.active || c.id === categoryId.value).map(c => ({ label: c.name + (c.active ? '' : '（停用）'), value: c.id }))
])

function openEditor(item: Item | null) {
  editor.begin(() => {
    itemCheck.clear()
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

function addPriceRow(rows: { _key: number, target_id: string, price: string }[], list: { id: string, active: boolean }[]) {
  rows.push({ _key: nextRowKey++, target_id: list.find(x => x.active)?.id ?? '', price: '0.00' })
}

// 逐格报错：哪一格不对写在哪一格下面，光标落到第一格；岗位比例的合计由后端算。
const itemForm = useTemplateRef<HTMLElement>('itemForm')
const itemCheck = useFieldErrors()
const { errors: itemErrors } = itemCheck
const PRICE = /^\d{1,8}(\.\d{1,2})?$/

function invalidField() {
  itemCheck.clear()
  const minutes = Number(durationMinutes.value)
  if (!name.value.trim()) itemErrors.name = '请填写项目名称'
  if (!PRICE.test(String(price.value).trim())) itemErrors.price = '请填写金额，最多两位小数'
  if (String(durationMinutes.value).trim() === '' || !Number.isInteger(minutes) || minutes < 0 || minutes > 600) itemErrors.duration = '时长须为 0–600 的整数，0 为未设置'
  for (const row of positionRows.value) if (!row.position_id) itemErrors[`position-${row._key}`] = '请选择岗位'
  for (const [rows, what] of [[levelRows.value, '级别'], [memberRows.value, '卡类型']] as const) {
    const seen = new Set<string>()
    for (const row of rows) {
      if (!row.target_id) itemErrors[`price-${row._key}`] = `请选择${what}`
      else if (seen.has(row.target_id)) itemErrors[`price-${row._key}`] = `${what}不能重复`
      else if (!PRICE.test(String(row.price).trim())) itemErrors[`price-${row._key}`] = '请填写金额，最多两位小数'
      seen.add(row.target_id)
    }
  }
  return Object.keys(itemErrors)[0]
}

// 改了哪一行，那一行的错就收起。
watch([positionRows, levelRows, memberRows], () => {
  for (const key of Object.keys(itemErrors)) if (/^(position|price)-/.test(key)) itemCheck.clear(key)
}, { deep: true })

async function save() {
  const invalid = invalidField()
  if (invalid) return itemCheck.focus(itemForm.value, invalid)
  const body = {
    name: name.value.trim(), kind: kind.value, price: String(price.value).trim(), discountable: discountable.value,
    duration_minutes: Number(durationMinutes.value), bookable: bookable.value,
    category_id: categoryId.value === 'none' ? null : categoryId.value,
    // 手工费本店不用（美管加里也没有），界面不显示；编辑时原样带回已有的值，新建为无。
    labor_fee_amount: editing.value?.labor_fee_amount ?? null,
    labor_fee_percent: editing.value?.labor_fee_percent ?? null,
    positions: positionInputs(positionRows.value),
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
      // 刚存的那个可能排在后面，展开这一类让人看得到。
      expanded[categoryId.value] = true
      toast.add({ title: `${verb}项目「${body.name}」，可用于开单和预约`, color: 'success' })
      await Promise.all([load(), loadKinds()])
    } else toast.add({ title: errorText(result.error), color: 'error' })
  })
}

// 列表：按类别分块，类别照后端给的顺序，未归类放最后；每类先列几条，停用的收在最底下。
const SHORT = 8
const search = ref('')
const showInactive = ref(false)
const expanded = reactive<Record<string, boolean>>({})
const levelNames = computed(() => new Map(levels.value.map(l => [l.id, l.name])))
const matches = (item: Item) => {
  const term = search.value.trim()
  return !term || item.name.includes(term) || item.aliases.some(a => a.includes(term))
}
const inactive = computed(() => items.value.filter(i => !i.active && matches(i)))

interface Group { key: string, name: string, category?: ItemCategory, items: Item[] }

function grouped(keep: (item: Item) => boolean, withEmpty = false): Group[] {
  const kept = items.value.filter(keep)
  const out: Group[] = categories.value
    .map(category => ({ key: category.id, name: category.name, category, items: kept.filter(i => i.category?.id === category.id) }))
    .filter(g => g.items.length || (withEmpty && g.category.active))
  const loose = kept.filter(i => !i.category || !categories.value.some(c => c.id === i.category!.id))
  // 空类别排到最后，不把有项目的隔开。
  out.sort((a, b) => Number(!a.items.length) - Number(!b.items.length))
  if (loose.length) out.push({ key: 'none', name: '未归类', items: loose })
  return out
}

const groups = computed(() => grouped(item => item.active && matches(item), !search.value.trim()))
const serviceGroups = computed(() => grouped(item => item.active && item.kind === 'service'))
const stoppedCategories = computed(() => categories.value.filter(c => !c.active && !groups.value.some(g => g.key === c.id)))
const listed = (group: Group) => expanded[group.key] || search.value.trim() ? group.items : group.items.slice(0, SHORT)

// 名字下一行只写和别人不一样的：级别价、卖品、不可预约、无折扣。
function itemMeta(item: Item) {
  return [
    ...item.level_prices.map(l => `${levelNames.value.get(l.level_id) ?? '级别'} ${yuan(l.price)}`),
    item.kind === 'goods' ? '卖品' : '',
    item.kind === 'service' && !item.bookable ? '不可预约' : '',
    item.discountable ? '' : '无折扣',
    item.active ? '' : '停用'
  ].filter(Boolean).join('，')
}

// 类别：就在这一页改名字、业绩比例和启停，不用去别处。
const categoryForm = useModalForm()
const { open: categoryOpen, saving: categorySaving } = categoryForm
const categoryEditing = ref<ItemCategory | null>(null)
const categoryDraft = reactive({ name: '', ratio: 100 as number | '', active: true })
const ratioError = computed(() => settingIntegerError({ min: 0, max: 100 }, categoryDraft.ratio))

function editCategory(category: ItemCategory | null) {
  if (categoryOpen.value && categoryEditing.value?.id === category?.id) {
    categoryOpen.value = false
    return
  }
  categoryForm.begin(() => {
    categoryEditing.value = category
    Object.assign(categoryDraft, { name: category?.name ?? '', ratio: category?.performance_ratio ?? 100, active: category?.active ?? true })
  })
}

async function saveCategory() {
  const name = categoryDraft.name.trim()
  if (!name || ratioError.value) return
  const target = categoryEditing.value
  const performance_ratio = Number(categoryDraft.ratio)
  await categoryForm.post(
    () => target
      ? api.POST('/api/ops/update_item_category', { body: { id: target.id, name, performance_ratio, active: categoryDraft.active } })
      : api.POST('/api/ops/create_item_category', { body: { name, performance_ratio } }),
    () => {
      categoryOpen.value = false
      toast.add({ title: target ? '类别已更新' : `已新建类别「${name}」`, color: 'success' })
    },
    { onSaved: () => void load() }
  )
}

const restoreAction = useGuardedAction()

async function restoreCategory(category: ItemCategory) {
  await restoreAction.post(
    () => api.POST('/api/ops/update_item_category', { body: { id: category.id, name: category.name, performance_ratio: category.performance_ratio, active: true } }),
    () => void load(),
    { mode: 'hold', key: category.id }
  )
}

const moreItems = computed<MoreAction[]>(() => [
  { label: '新建类别', run: () => editCategory(null) },
  ...(services.value.length ? [{ label: '报表分类和时长', run: () => basics.value?.start() }] : [])
])
</script>

<template>
  <div>
    <SettingsHead title="项目与价格">
      <UInput v-model="search" icon="i-lucide-search" placeholder="项目名" aria-label="搜索项目" class="w-44" :ui="{ base: 'rounded-full' }" />
      <MoreMenu :items="moreItems" label="更多" />
      <PrimaryAction><UButton @click="openEditor(null)">新建项目</UButton></PrimaryAction>
    </SettingsHead>
    <div v-if="missing" class="mb-6 flex flex-wrap items-center gap-3 text-sm text-muted" role="status" data-testid="items-missing">
      <span>{{ missing }}</span>
      <UButton size="sm" color="neutral" variant="ghost" @click="basics?.start()">批量填写</UButton>
    </div>
    <div v-if="noPosition.length" class="mb-6 flex flex-wrap items-center gap-3 text-sm" role="status" data-testid="items-no-position">
      <span>{{ noPosition.length }} 个项目未设置岗位，开单时不能选择服务人员</span>
      <UButton size="sm" color="neutral" variant="ghost" @click="positionsModal?.start()">设置岗位</UButton>
    </div>
    <FoldBox>
      <form v-if="categoryOpen && !categoryEditing" class="edit-panel my-2" aria-label="新建类别" @submit.prevent="saveCategory" @keydown.esc.stop.prevent="categoryOpen = false">
        <div class="flex flex-wrap items-start gap-4">
          <UFormField label="类别名称" class="w-64"><UInput v-model="categoryDraft.name" :maxlength="40" class="w-full" aria-label="类别名称" /></UFormField>
          <UFormField label="业绩比例" :error="ratioError" class="w-32"><UInput v-model.number="categoryDraft.ratio" type="number" min="0" max="100" class="w-full" aria-label="业绩比例"><template #trailing>%</template></UInput></UFormField>
        </div>
        <div class="flex items-center justify-end gap-2">
          <UButton size="sm" color="neutral" variant="ghost" @click="categoryOpen = false">取消</UButton>
          <UButton type="submit" size="sm" :loading="categorySaving" :disabled="!categoryDraft.name.trim() || !!ratioError">保存</UButton>
        </div>
      </form>
    </FoldBox>
    <ListView :loading="loading" :error="loadError" :empty="!items.length && !categories.length" error-title="项目加载失败" empty-title="暂无项目" @retry="load()">
      <EmptyState v-if="!groups.length && search.trim()" title="未找到项目" />
      <div class="space-y-6">
        <BoxSection v-for="group in groups" :key="group.key" flush :data-category="group.name">
          <template #title>
            <button v-if="group.category" type="button" class="group/cat -mx-3 flex min-h-9 items-center gap-2 rounded-md px-3 text-start hover:bg-row-hover" :aria-expanded="categoryOpen && categoryEditing?.id === group.key" :aria-label="`修改类别 ${group.name}`" @click="editCategory(group.category)">
              <h3 class="text-base font-semibold">{{ group.name }}</h3>
              <span class="text-sm text-dimmed tabular-nums empty:hidden">{{ [group.category.performance_ratio === 100 ? '' : `业绩按 ${group.category.performance_ratio}% 计`, group.category.active ? '' : '类别已停用'].filter(Boolean).join('，') }}</span>
              <UIcon name="i-lucide-pencil" class="size-3.5 text-dimmed opacity-0 transition-opacity group-hover/cat:opacity-100 group-focus-visible/cat:opacity-100 any-pointer-coarse:opacity-100" aria-hidden="true" />
            </button>
            <h3 v-else class="text-base font-semibold">{{ group.name }}</h3>
          </template>
          <FoldBox>
            <form v-if="categoryOpen && categoryEditing?.id === group.key" class="edit-panel mx-5 my-3" :aria-label="categoryEditing ? `修改类别 ${categoryEditing.name}` : '新建类别'" @submit.prevent="saveCategory" @keydown.esc.stop.prevent="categoryOpen = false">
              <div class="flex flex-wrap items-start gap-4">
                <UFormField label="类别名称" class="w-64"><UInput v-model="categoryDraft.name" :maxlength="40" class="w-full" aria-label="类别名称" /></UFormField>
                <UFormField label="业绩比例" :error="ratioError" class="w-32"><UInput v-model.number="categoryDraft.ratio" type="number" min="0" max="100" class="w-full" aria-label="业绩比例"><template #trailing>%</template></UInput></UFormField>
              </div>
              <div class="flex items-center justify-end gap-2">
                <USwitch v-if="categoryEditing" v-model="categoryDraft.active" label="启用类别" class="me-auto" />
                <UButton size="sm" color="neutral" variant="ghost" @click="categoryOpen = false">取消</UButton>
                <UButton type="submit" size="sm" :loading="categorySaving" :disabled="!categoryDraft.name.trim() || !!ratioError">保存</UButton>
              </div>
            </form>
          </FoldBox>
          <table v-if="group.items.length" class="roster lines">
            <thead class="sr-only"><tr><th scope="col">项目</th><th scope="col">时长</th><th scope="col">本月</th><th scope="col">标准价</th></tr></thead>
            <tbody>
              <tr v-for="item in listed(group)" :key="item.id" :data-item="item.name" class="person" @click="openEditor(item)">
                <td>
                  <button type="button" class="block max-w-full truncate text-start font-medium" @click.stop="openEditor(item)">{{ item.name }}</button>
                  <p v-if="itemMeta(item)">{{ itemMeta(item) }}</p>
                </td>
                <td class="whitespace-nowrap" :class="!item.duration_minutes && 'text-dimmed'">{{ item.duration_minutes ? `${item.duration_minutes} 分钟` : item.kind === 'service' ? '未填时长' : '' }}</td>
                <td class="text-right whitespace-nowrap text-muted">{{ times.get(item.id) ? `本月 ${countText(times.get(item.id)!)} 次` : '' }}</td>
                <td class="text-right font-medium whitespace-nowrap" :class="zeroText(item.price) && 'text-dimmed'">{{ priceText(item.price, yuanFixed) }}</td>
              </tr>
            </tbody>
          </table>
          <div class="px-5 pb-2 empty:hidden"><ShowAll v-if="!search.trim()" v-model="expanded[group.key]" :total="group.items.length" :short="SHORT" unit="个" /></div>
        </BoxSection>
        <section v-if="inactive.length || stoppedCategories.length" data-testid="inactive-items">
          <button type="button" class="unfold" :aria-expanded="showInactive" @click="showInactive = !showInactive">{{ showInactive ? '收起已停用' : `已停用 ${[inactive.length && `${inactive.length} 个项目`, stoppedCategories.length && `${stoppedCategories.length} 个类别`].filter(Boolean).join('，')}` }}</button>
          <FoldBox>
            <div v-if="showInactive" class="table-box mt-3">
              <div v-for="category in stoppedCategories" :key="category.id" class="flex min-h-11 items-center border-b border-line px-5 last:border-0 text-base" :data-stopped-category="category.name">
                <span class="flex-1">{{ category.name }}<span class="ms-2 text-meta text-dimmed">类别</span></span>
                <UButton size="sm" color="neutral" variant="ghost" :aria-label="`启用类别 ${category.name}`" @click="restoreCategory(category)">启用</UButton>
              </div>
              <table v-if="inactive.length" class="roster lines">
                <tbody class="text-dimmed">
                  <tr v-for="item in inactive" :key="item.id" :data-item="item.name" class="person" @click="openEditor(item)">
                    <td>
                      <button type="button" class="block max-w-full truncate text-start font-medium" @click.stop="openEditor(item)">{{ item.name }}</button>
                      <p v-if="itemMeta(item)">{{ itemMeta(item) }}</p>
                    </td>
                    <td class="whitespace-nowrap" :class="!item.duration_minutes && 'text-dimmed'">{{ item.duration_minutes ? `${item.duration_minutes} 分钟` : item.kind === 'service' ? '未填时长' : '' }}</td>
                    <td class="text-right whitespace-nowrap text-muted">{{ times.get(item.id) ? `本月 ${countText(times.get(item.id)!)} 次` : '' }}</td>
                    <td class="text-right font-medium whitespace-nowrap" :class="zeroText(item.price) && 'text-dimmed'">{{ priceText(item.price, yuanFixed) }}</td>
                  </tr>
                </tbody>
              </table>
            </div>
          </FoldBox>
        </section>
      </div>
    </ListView>
    <ItemPositionsModal ref="positionsModal" :items="noPosition" :positions="positions" @saved="load()" />
    <ItemBasicsModal ref="basics" :groups="serviceGroups" @saved="load()" />
    <FormModal v-model:open="open" :title="editing ? '编辑项目' : '新建项目'" :ui="{ content: 'sm:max-w-[600px]' }" submit-label="保存" :loading="saving" @submit="save">
      <div ref="itemForm" class="space-y-5">
        <UFormField label="项目名称" :error="itemErrors.name" data-field="name"><UInput v-model="name" aria-label="项目名称" :maxlength="40" class="w-full" @update:model-value="itemCheck.clear('name')" /></UFormField>
        <AliasField v-model="aliases" placeholder="例如：大波浪" />
        <div class="grid grid-cols-2 gap-3">
          <UFormField label="种类"><MethodPicker v-model="kind" label="种类" :items="[{ label: '服务', value: 'service' as const }, { label: '卖品', value: 'goods' as const }]" /></UFormField>
          <UFormField label="类别"><USelect v-model="categoryId" aria-label="类别" :items="categoryOptions" class="w-full" /></UFormField>
        </div>
        <div class="grid grid-cols-2 gap-3">
          <UFormField label="标准价" :error="itemErrors.price" data-field="price"><UInput v-model="price" aria-label="标准价" inputmode="decimal" class="w-full" @update:model-value="itemCheck.clear('price')" /></UFormField>
          <UFormField label="服务时长（分钟）" :error="itemErrors.duration" data-field="duration"><UInput v-model="durationMinutes" type="number" min="0" max="600" aria-label="服务时长（分钟）" class="w-full" @update:model-value="itemCheck.clear('duration')" /></UFormField>
        </div>
        <div class="flex items-center gap-6">
          <USwitch v-model="bookable" label="可预约" />
          <USwitch v-model="discountable" label="可打折" />
        </div>
        <FieldGroup label="项目岗位"><PositionRows v-model="positionRows" :positions="positions" :errors="itemErrors" /></FieldGroup>
        <PriceRowsField label="级别价" :errors="itemErrors" :rows="levelRows" :options="levelOptions" row-testid="level-row" select-prefix="级别" select-placeholder="选择级别" price-prefix="级别价" remove-label="移除级别价" add-label="添加级别价" @add="addPriceRow(levelRows, levels)" @remove="levelRows.splice($event, 1)" />
        <PriceRowsField label="会员价" :errors="itemErrors" :rows="memberRows" :options="memberOptions" row-testid="member-row" select-prefix="卡类型" select-placeholder="选择卡类型" price-prefix="会员价" remove-label="移除会员价" add-label="添加会员价" @add="addPriceRow(memberRows, cardTypes)" @remove="memberRows.splice($event, 1)" />
        <USwitch v-if="editing" v-model="active" label="启用项目" />
      </div>
    </FormModal>
  </div>
</template>

<style scoped>
.lines { table-layout: fixed; }
.lines :is(th, td):nth-child(2) { width: 130px; }
.lines :is(th, td):nth-child(3) { width: 90px; }
.lines :is(th, td):nth-child(4) { width: 120px; }
</style>
