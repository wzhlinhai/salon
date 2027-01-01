<script setup lang="ts">
import type { components } from '~/utils/api'
import type { CommissionValue } from '~/components/CommissionValueEditor.vue'
import { LOG_PAGE_SIZE } from '~/utils/paging'

// 提成方案：现在按哪一版怎么计；历次版本收着，改的时候整套一起改，存成新的一版。
type Schema = components['schemas']
type Source = Schema['Rule']['source']
type Cell = Schema['Cell']
type View = Schema['CommissionSchemeVersionView']
interface GridCell { key: string, dimensions: Cell, value: CommissionValue }
interface RuleForm extends Omit<Schema['Rule'], 'cells'> { enabled: boolean, cells: GridCell[] }
type OverrideTarget = 'staff_item' | 'position_category'
interface OverrideForm { _key: number, source: Source, target: OverrideTarget, staff_id: string, item_id: string, position_id: string, category_id: string, value: CommissionValue }
let nextOverrideKey = 1
const sources: { value: Source, label: string }[] = [
  { value: 'item', label: '项目业绩' }, { value: 'consume', label: '耗卡业绩' },
  { value: 'labor', label: '手工费' }, { value: 'sale', label: '销售业绩' }
]
const bases = [
  { value: 'line_price', label: '项目行价格（原价）' }, { value: 'paid', label: '实收（折后价）' },
  { value: 'performance', label: '业绩' }, { value: 'cash_performance', label: '现金业绩' }, { value: 'card_performance', label: '卡金业绩' }
]
const targets: { value: OverrideTarget, label: string }[] = [
  { value: 'staff_item', label: '员工 / 项目' }, { value: 'position_category', label: '岗位 × 类别' }
]
const api = useApi()
const toast = useToast()
const staffRoster = useStaffRoster()
const { businessDate: today, error: todayError, load: loadToday } = useStoreToday()
const inForce = ref<number>()
const selected = ref<number>()
const detail = ref<View>()
const detailAction = useGuardedAction()
const { busy: detailLoading } = detailAction
let selectionRevision = 0
const todayGuard = useRequestGuard()
const versions = useCursorList(async (beforeId) => {
  const { data, error } = await api.POST('/api/ops/list_commission_scheme_versions', { body: { before_version: beforeId ? Number(beforeId) : undefined, limit: LOG_PAGE_SIZE } })
  return { data: data?.versions.map(v => ({ ...v, id: String(v.version) })), error }
}, { inlineError: true })
// 读失败原地给「重试」：写成「还没有提成方案」，店长会以为方案丢了要重建。
const settingsError = ref('')
const loadError = computed(() => settingsError.value || (versions.items.value.length ? '' : versions.error.value))

async function selectVersion(version: number) {
  selectionRevision++
  selected.value = version
  detail.value = undefined
  await detailAction.post(
    () => api.POST('/api/ops/get_commission_scheme', { body: { version } }),
    (data) => {
      detail.value = data
    }
  )
}

async function reload(version?: number) {
  const selectionAtStart = selectionRevision
  const current = todayGuard.next()
  const [loaded] = await Promise.all([loadToday(), versions.reload()])
  if (!current()) return
  if (!loaded) {
    settingsError.value = todayError.value
    return
  }
  settingsError.value = ''
  const active = await api.POST('/api/ops/get_commission_scheme', { body: { date: today.value } })
  if (!current()) return
  if (active.error && active.response.status !== 404) toast.add({ title: errorText(active.error), color: 'error' })
  inForce.value = active.data?.version
  if (version === undefined && selectionAtStart !== selectionRevision) return
  const target = version ?? inForce.value ?? versions.items.value[0]?.version
  if (target !== undefined) await selectVersion(target)
}

onMounted(() => reload())

const positionName = (id: string) => detail.value?.scheme.rules.flatMap(r => r.cells).find(c => c.position_id === id)?.position?.name ?? '岗位'
const showVersions = ref(false)
// 同一天排了几版的以最后一版为准，所以只提醒最近要执行的那一版。
const scheduled = computed(() => {
  const next = versions.items.value.filter(v => v.effective_from > today.value).toSorted((a, b) => a.effective_from.localeCompare(b.effective_from) || b.version - a.version)[0]
  return next && next.version !== selected.value ? next : undefined
})
const versionState = (v: { version: number, effective_from: string }) => inForce.value === v.version ? '执行中' : v.effective_from > today.value ? '已安排' : ''

const editor = useModalForm()
const { open, loading, saving } = editor
const ready = ref(false)
const effectiveFrom = ref('')
const minDate = ref('')
const positions = ref<Schema['Ref'][]>([])
const categories = ref<Schema['ItemCategoryRef'][]>([])
const staff = ref<Schema['StaffOption'][]>([])
const items = ref<Schema['Item'][]>([])
const rules = ref<RuleForm[]>([])
const overrides = ref<OverrideForm[]>([])
const excludedStaff = ref<string[]>([])
// 手工费本店不用，来源默认不显示；已有方案开着手工费时照常显示，保存时原样带回。
const laborInUse = ref(false)
const shownSources = (labor: boolean) => sources.filter(s => s.value !== 'labor' || labor)
const editRules = computed(() => rules.value.filter(r => r.source !== 'labor' || laborInUse.value))
const editPositionName = (id: string) => positions.value.find(p => p.id === id)?.name ?? '岗位'
// 表格按维度平铺，格子里再拿回那一格的值。
const gridCells = (rule: RuleForm) => rule.cells.map(c => ({ ...c.dimensions, grid: c }))
const enabledSources = computed(() => sources.filter(s => rules.value.some(r => r.source === s.value && r.enabled)))
const staffOptions = computed(() => staffSelectItems(staff.value))
const categoryOptions = computed(() => categories.value.map(c => ({ value: c.id, label: c.name })))

function formValue(cell?: Cell): CommissionValue {
  return {
    kind: cell?.tiers ? 'tiers' : cell?.percent !== undefined ? 'percent' : cell?.fixed_amount !== undefined ? 'fixed_amount' : 'none',
    amount: cell?.percent ?? cell?.fixed_amount ?? '', mode: cell?.tiers?.mode ?? 'whole',
    levels: cell?.tiers?.levels.map(l => ({ ...l })) ?? [{ from: '0.00', percent: '' }, { from: '', percent: '' }]
  }
}

function key(cell: Cell) {
  return JSON.stringify([cell.position_id, cell.designated, cell.member])
}

function rebuild(rule: RuleForm) {
  const previous = new Map(rule.cells.map(c => [c.key, c.value]))
  let dimensions: Cell[] = [{}]
  if (rule.by_position) dimensions = dimensions.flatMap(c => positions.value.map(p => ({ ...c, position_id: p.id })))
  if (rule.by_designated) dimensions = dimensions.flatMap(c => [true, false].map(designated => ({ ...c, designated })))
  if (rule.by_member) dimensions = dimensions.flatMap(c => [true, false].map(member => ({ ...c, member })))
  rule.cells = dimensions.map(d => ({ key: key(d), dimensions: d, value: previous.get(key(d)) ?? formValue() }))
}

function toggleRule(rule: RuleForm) {
  if (!rule.enabled) overrides.value = overrides.value.filter(o => o.source !== rule.source)
}

// 打开时记下是新建还是修改：保存后列表会先清空再读，弹窗关闭那一下标题不跟着闪。
const creating = ref(false)
const noScheme = computed(() => !versions.loading.value && !loadError.value && !versions.items.value.length)

async function edit() {
  creating.value = noScheme.value
  editor.begin(() => {
    ready.value = false
    rules.value = []
    overrides.value = []
    excludedStaff.value = []
  })
  await editor.load(async (current) => {
    const [p, s, i, latest, cat] = await Promise.all([
      api.POST('/api/ops/list_positions', { body: {} }), staffRoster.load({ force: true }),
      api.POST('/api/ops/list_items', { body: {} }), api.POST('/api/ops/list_commission_scheme_versions', { body: { limit: 1 } }),
      api.POST('/api/ops/list_item_categories', { body: {} })
    ])
    if (!current()) return
    for (const result of [p, s, i, latest, cat]) {
      if (result.error) {
        toast.add({ title: errorText(result.error), color: 'error' })
        return
      }
    }
    categories.value = [...(cat.data?.items ?? [])]
    const last = latest.data?.versions[0]
    const response = last ? await api.POST('/api/ops/get_commission_scheme', { body: { version: last.version } }) : undefined
    if (!current()) return
    if (response?.error) {
      toast.add({ title: errorText(response.error), color: 'error' })
      return
    }
    const scheme = response?.data?.scheme
    positions.value = [...(p.data?.items ?? [])]
    for (const cell of scheme?.rules.flatMap(r => r.cells) ?? []) {
      if (cell.position && !positions.value.some(p => p.id === cell.position!.id)) positions.value.push(cell.position)
    }
    staff.value = s.data?.staff ?? []
    items.value = i.data?.items ?? []
    for (const override of scheme?.overrides ?? []) {
      if (override.position && !positions.value.some(p => p.id === override.position!.id)) positions.value.push(override.position)
      if (override.category && !categories.value.some(c => c.id === override.category!.id)) categories.value.push(override.category)
    }
    minDate.value = last && last.effective_from > today.value ? last.effective_from : today.value
    effectiveFrom.value = minDate.value
    rules.value = sources.map(({ value: source }) => {
      const existing = scheme?.rules.find(r => r.source === source)
      const rule: RuleForm = {
        source, enabled: !!existing, base: existing?.base ?? 'performance',
        by_position: existing?.by_position ?? false, by_designated: existing?.by_designated ?? false, by_member: existing?.by_member ?? false,
        cells: existing?.cells.map(c => ({ key: key(c), dimensions: { position_id: c.position_id, designated: c.designated, member: c.member }, value: formValue(c) })) ?? []
      }
      rebuild(rule)
      return rule
    })
    laborInUse.value = rules.value.some(r => r.source === 'labor' && r.enabled)
    overrides.value = scheme?.overrides.map(o => ({
      _key: nextOverrideKey++,
      source: o.source,
      target: o.position_id ? 'position_category' : 'staff_item',
      staff_id: o.staff_id ?? '__all__', item_id: o.item_id ?? '__all__',
      position_id: o.position_id ?? '__all__', category_id: o.category_id ?? '__all__',
      value: formValue(o)
    })) ?? []
    excludedStaff.value = scheme?.excluded_staff.map(s => s.staff_id) ?? []
    ready.value = true
  })
}

function payloadValue(value: CommissionValue): Cell {
  if (value.kind === 'tiers') return { tiers: { mode: value.mode, levels: value.levels.map(l => ({ from: String(l.from), percent: String(l.percent) })) } }
  if (value.kind === 'none') return {}
  return { [value.kind]: String(value.amount) }
}

async function save() {
  const scheme: Schema['CommissionScheme'] = {
    rules: rules.value.filter(r => r.enabled).map(r => ({
      source: r.source, base: r.source === 'item' ? r.base : 'performance',
      by_position: r.by_position, by_designated: r.by_designated, by_member: r.by_member,
      cells: r.cells.filter(c => c.value.kind !== 'none').map(c => ({ ...c.dimensions, ...payloadValue(c.value) }))
    })),
    overrides: overrides.value.map(o => o.target === 'position_category'
      ? { source: o.source, position_id: o.position_id === '__all__' ? undefined : o.position_id, category_id: o.category_id === '__all__' ? undefined : o.category_id, ...payloadValue(o.value) }
      : { source: o.source, staff_id: o.staff_id === '__all__' ? undefined : o.staff_id, item_id: o.source === 'sale' || o.item_id === '__all__' ? undefined : o.item_id, ...payloadValue(o.value) }),
    excluded_staff: excludedStaff.value
  }
  await editor.post(
    () => api.POST('/api/ops/save_commission_scheme', { body: { effective_from: effectiveFrom.value, scheme } }),
    async (data) => {
      toast.add({ title: `已保存版本 ${data.version}，${data.effective_from} 起执行`, color: 'success' })
      open.value = false
      await reload(data.version)
    }
  )
}

function changeTarget(o: OverrideForm) {
  if (o.target === 'position_category') {
    o.staff_id = '__all__'
    o.item_id = '__all__'
    if (o.source === 'sale') o.source = enabledSources.value.find(s => s.value !== 'sale')?.value ?? 'item'
  } else {
    o.position_id = '__all__'
    o.category_id = '__all__'
  }
}

function addOverride() {
  if (!enabledSources.value.length) return
  overrides.value.push({
    _key: nextOverrideKey++,
    source: enabledSources.value[0]!.value,
    target: 'staff_item',
    staff_id: '__all__',
    item_id: '__all__',
    position_id: '__all__',
    category_id: '__all__',
    value: formValue({ percent: '' })
  })
}

function changeSource(o: OverrideForm) {
  if (o.target === 'position_category' && o.source === 'sale') o.source = enabledSources.value.find(s => s.value !== 'sale')?.value ?? 'item'
  if (o.source === 'sale') o.item_id = '__all__'
}
</script>

<template>
  <div>
    <SettingsHead title="业绩与提成">
      <PrimaryAction>
        <UButton :disabled="!today" @click="edit">{{ noScheme ? '新建方案' : '修改方案' }}</UButton>
      </PrimaryAction>
    </SettingsHead>
    <LoadError v-if="loadError" title="提成方案加载失败" :hint="loadError" @retry="reload()" />
    <BoxSection v-else-if="noScheme" title="提成方案" rows sub><EmptyState title="暂无提成方案，当前不计提成" /></BoxSection>
    <template v-else>
      <ListSkeleton v-if="!detail" :rows="6" />
      <BoxSection v-else title="提成方案" sub data-testid="scheme-detail" :class="detailLoading && 'opacity-60'">
        <template #aside>版本 {{ detail.version }}，{{ detail.effective_from }} 起执行</template>
        <div v-for="source in shownSources(detail.scheme.rules.some(r => r.source === 'labor'))" :key="source.value" class="not-first:mt-6" :data-source="source.value">
          <template v-for="rule in detail.scheme.rules.filter(r => r.source === source.value)" :key="rule.source">
            <h4 class="flex items-baseline gap-2 text-base font-semibold">{{ source.label }}<span class="text-sm font-normal text-dimmed">按{{ bases.find(b => b.value === rule.base)?.label }}计</span></h4>
            <CommissionGrid v-if="rule.cells.length" v-slot="{ cell }" :cells="rule.cells" :position="positionName"><CommissionValue :value="cell" /></CommissionGrid>
          </template>
          <p v-if="!detail.scheme.rules.some(r => r.source === source.value)" class="flex items-baseline justify-between border-b border-line pb-3 text-base font-semibold">{{ source.label }}<span class="font-normal text-dimmed">不计提成</span></p>
        </div>
        <div v-if="detail.scheme.overrides.length" class="mt-6">
          <h4 class="text-base font-semibold">单独约定</h4>
          <ul>
            <li v-for="(o, index) in detail.scheme.overrides" :key="index" class="flex items-start justify-between gap-6 border-b border-line last:border-0 py-2.5 text-base">
              <span class="font-medium">
                <template v-if="o.position_id">{{ o.position?.name }} × {{ o.category?.name }}</template>
                <template v-else>{{ o.staff?.name ?? '全部员工' }}，{{ o.item?.name ?? '全部项目' }}</template>
                <span class="ms-2 text-meta font-normal text-dimmed">{{ sources.find(s => s.value === o.source)?.label }}</span>
              </span>
              <span class="text-end tabular-nums"><CommissionValue :value="o" /></span>
            </li>
          </ul>
        </div>
        <p v-if="detail.scheme.excluded_staff.length" class="flex items-start justify-between gap-6 border-b border-line py-2.5 text-base"><span class="font-medium whitespace-nowrap">不计提成的员工</span><span class="text-end">{{ detail.scheme.excluded_staff.map(s => s.staff.name).join('、') }}</span></p>
      </BoxSection>

      <div class="mt-3">
        <p v-if="scheduled" class="text-sm text-muted tabular-nums">版本 {{ scheduled.version }} 已安排，{{ scheduled.effective_from }} 起执行</p>
        <button v-if="versions.items.value.length > 1" type="button" class="unfold" :aria-expanded="showVersions" data-testid="versions-toggle" @click="showVersions = !showVersions">{{ showVersions ? '收起历次版本' : '历次版本' }}</button>
        <FoldBox>
          <ul v-if="showVersions || !detail">
            <li v-for="v in versions.items.value" :key="v.version" :data-version="v.version">
              <button type="button" class="-mx-3 flex min-h-11 w-[calc(100%+24px)] items-center gap-6 border-b border-line px-3 text-start text-base hover:bg-row-hover" :aria-current="selected === v.version || undefined" :aria-label="`版本 ${v.version}`" @click="selectVersion(v.version)">
                <span class="w-32" :class="selected === v.version && 'font-semibold'">版本 {{ v.version }}<span v-if="versionState(v)" class="ms-2 text-sm font-normal text-muted">{{ versionState(v) }}</span></span>
                <span class="flex-1 tabular-nums">{{ v.effective_from }} 起</span>
                <span class="text-meta text-dimmed tabular-nums">{{ v.saved_by.name }}，{{ storeDateTimeCell(v.saved_at) }} 保存</span>
              </button>
            </li>
          </ul>
        </FoldBox>
        <UButton v-if="showVersions && versions.hasMore.value" :loading="versions.loading.value" color="neutral" variant="ghost" class="mt-3" @click="versions.loadMore">加载更多</UButton>
      </div>
    </template>

    <FormModal
      v-model:open="open"
      :title="creating ? '新建提成方案' : '修改提成方案'"
      :ui="{ content: 'sm:max-w-5xl' }"
      body-class=""
      submit-label="保存"
      :loading="saving"
      :disabled="loading || !ready"
      :blocked="!loading && !ready ? '方案加载失败，请关闭后重试' : ''"
      @submit="save"
    >
      <ListSkeleton v-if="loading" :rows="2" />
      <div v-if="ready" class="space-y-8">
        <UFormField label="生效日期" class="w-44"><DateInput v-model="effectiveFrom" :min="minDate" class="w-full" /></UFormField>
        <section v-for="rule in editRules" :key="rule.source" :data-rule="rule.source">
          <div class="flex min-h-8 flex-wrap items-center gap-x-6 gap-y-2">
            <h3 class="text-lead font-semibold">{{ sources.find(s => s.value === rule.source)?.label }}</h3>
            <USwitch v-model="rule.enabled" :aria-label="`按${sources.find(s => s.value === rule.source)?.label}计提成`" @update:model-value="toggleRule(rule)" />
            <div v-if="rule.enabled && rule.source === 'item'" class="ms-auto flex items-center gap-3">
              <span class="text-sm text-muted">计提基数</span>
              <USelect v-model="rule.base" :items="bases" aria-label="计提基数" class="w-48" />
            </div>
          </div>
          <template v-if="rule.enabled">
            <div v-if="rule.source !== 'sale'" class="mt-2 flex flex-wrap items-center gap-x-6 gap-y-2">
              <span class="text-sm text-muted">分开设置</span>
              <UCheckbox v-model="rule.by_position" label="按岗位" @update:model-value="rebuild(rule)" />
              <UCheckbox v-model="rule.by_designated" label="按指定或非指定" @update:model-value="rebuild(rule)" />
              <UCheckbox v-model="rule.by_member" label="按会员或散客" @update:model-value="rebuild(rule)" />
            </div>
            <CommissionGrid v-slot="{ cell, label }" class="mt-2" :cells="gridCells(rule)" :position="editPositionName">
              <div role="group" :aria-label="label" data-testid="rule-cell" :data-position="cell.position_id" class="flex justify-end">
                <CommissionValueEditor v-model="cell.grid.value" tiers />
              </div>
            </CommissionGrid>
          </template>
        </section>
        <section>
          <div class="flex min-h-8 items-center gap-2">
            <h3 class="me-auto text-lead font-semibold">单独约定</h3>
            <UButton color="neutral" variant="ghost" size="sm" :disabled="!enabledSources.length" @click="addOverride">添加约定</UButton>
          </div>
          <div v-for="(o, index) in overrides" :key="o._key" data-testid="override-row" class="flex flex-wrap items-start gap-3 border-b border-line last:border-0 py-3">
            <USelect v-model="o.target" :items="targets" aria-label="目标" class="w-32" @update:model-value="changeTarget(o)" />
            <USelect v-model="o.source" :items="o.target === 'position_category' ? enabledSources.filter(s => s.value !== 'sale') : enabledSources" aria-label="来源" class="w-32" @update:model-value="changeSource(o)" />
            <template v-if="o.target === 'position_category'">
              <USelect v-model="o.position_id" :items="[{ label: '选岗位', value: '__all__' }, ...positions.map(p => ({ label: p.name, value: p.id }))]" aria-label="岗位" class="w-36" />
              <USelect v-model="o.category_id" :items="[{ label: '选类别', value: '__all__' }, ...categoryOptions]" aria-label="类别" class="w-36" />
            </template>
            <template v-else>
              <USelect v-model="o.staff_id" :items="[{ label: '全部员工', value: '__all__' }, ...staffOptions]" aria-label="员工" class="w-36" />
              <USelect v-if="o.source !== 'sale'" v-model="o.item_id" :items="[{ label: '全部项目', value: '__all__' }, ...items.map(i => ({ label: i.name, value: i.id }))]" aria-label="项目" class="w-36" />
            </template>
            <CommissionValueEditor v-model="o.value" />
            <UButton color="neutral" variant="ghost" class="ms-auto" @click="overrides.splice(index, 1)">删除</UButton>
          </div>
        </section>
        <UFormField label="不计提成的员工" class="max-w-md"><USelect v-model="excludedStaff" multiple :items="staffOptions" class="w-full" /></UFormField>
      </div>
    </FormModal>
  </div>
</template>
