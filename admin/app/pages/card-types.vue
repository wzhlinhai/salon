<script setup lang="ts">
import type { components } from '~/utils/api'

definePageMeta({ permission: 'settings.manage', title: '卡类型', art: 'card' })
type CardType = components['schemas']['CardType']
type DefinitionRow = components['schemas']['CardTypeItemInput'] & { _key: number }
let nextItemKey = 1
const api = useApi()
const toast = useToast()
const items = ref<CardType[]>([])
const upgradeRules = ref<components['schemas']['CardUpgradeRule'][]>([])
const catalog = ref<components['schemas']['Item'][]>([])
const kind = ref<'stored_value' | 'count' | 'package'>('stored_value')
const kindItems = [{ label: '储值卡', value: 'stored_value' }, { label: '次卡', value: 'count' }, { label: '套餐', value: 'package' }]
const definition = ref<DefinitionRow[]>([])
// 每项最多 9999 次、单次金额最多 99999999.99 元，最多 20 项的分值总和仍小于 2^53，Number 可精确累加。
const countsPrice = computed(() => definition.value.reduce((sum, x) => sum + Math.round(Number(x.unit_price) * 100) * Number(x.paid_count), 0) / 100)
// 一次都没读到过时原地给「重试」，别写成「还没有…」让人以为要重新建；已经有数据（刷新失败）时弹提示就够（usePageLoad）。
// 项目和升级规则是可选的：读不到照样列卡类型，各弹一条提示（以前项目没读到什么都不说）。
// 卡类型本身没读到时整页原地重试，这次读到的项目和规则也不写（重试会一起再读）。
const { loading, error: loadError, load } = usePageLoad({
  refreshOn: ['catalog'],
  fetch: () => [
    api.POST('/api/ops/list_card_types', { body: {} }),
    api.POST('/api/ops/list_items', { body: {} }),
    api.POST('/api/ops/list_card_upgrade_rules', { body: {} })
  ],
  apply: ([types, projects, rules]) => {
    items.value = types.data!.items
    if (projects.data) catalog.value = projects.data.items
    if (rules.data) upgradeRules.value = rules.data.items
  },
  hasData: () => items.value.length > 0,
  optional: [1, 2]
})

onMounted(load)
const editor = useModalForm()
const { open, saving } = editor
const editing = ref<CardType | null>(null)
const name = ref('')
const active = ref(true)
const discount = ref('')
const validity = ref<'none' | 'fixed_date' | 'days_after_open'>('none')
const date = ref('')
const days = ref(30)
const validityItems = [
  { label: '不限', value: 'none' },
  { label: '固定日期', value: 'fixed_date' },
  { label: '开卡后 N 天', value: 'days_after_open' }
]
const MONEY_8 = /^\d{1,8}(\.\d{1,2})?$/
const cardFormEl = useTemplateRef<HTMLElement>('cardFormEl')
const fieldErrors = reactive<Record<string, string>>({})

function clearFieldErrors(target: Record<string, string>) {
  for (const key of Object.keys(target)) Reflect.deleteProperty(target, key)
}

function clearFieldError(target: Record<string, string>, key: string) {
  if (target[key]) Reflect.deleteProperty(target, key)
}

function focusField(container: HTMLElement | null | undefined, field: string) {
  void nextTick(() => {
    const host = container?.querySelector<HTMLElement>(`[data-field="${field}"]`)
    const focusable = host?.matches('input, button, select, textarea')
      ? host
      : host?.querySelector<HTMLElement>('input, button, select, textarea')
    focusable?.focus()
  })
}

function addDefinitionRow() {
  clearFieldError(fieldErrors, 'items')
  definition.value.push({ _key: nextItemKey++, item_id: '', paid_count: 1, gift_count: 0, unit_price: '0.00' })
}

function removeDefinitionRow(index: number) {
  const removed = definition.value[index]
  definition.value.splice(index, 1)
  if (removed) {
    for (const prefix of ['item', 'paid', 'gift', 'price']) {
      clearFieldError(fieldErrors, `${prefix}-${removed._key}`)
    }
  }
}

watch(kind, () => {
  clearFieldError(fieldErrors, 'discount')
  clearFieldError(fieldErrors, 'items')
})

watch(validity, () => {
  clearFieldError(fieldErrors, 'date')
  clearFieldError(fieldErrors, 'days')
})

function edit(item: CardType | null) {
  editor.begin(() => {
    clearFieldErrors(fieldErrors)
    editing.value = item
    name.value = item?.name ?? ''
    discount.value = item?.discount_percent ? String(Number(item.discount_percent) / 10) : ''
    kind.value = item?.kind as typeof kind.value ?? 'stored_value'
    definition.value = item?.items.map(x => ({ _key: nextItemKey++, item_id: x.item_id, paid_count: x.paid_count, gift_count: x.gift_count, unit_price: x.unit_price })) ?? []
    active.value = item?.active ?? true
    validity.value = item?.validity_kind as typeof validity.value ?? 'none'
    date.value = item?.validity_date ?? ''
    days.value = item?.validity_days ?? 30
  })
}

function validateCardType() {
  clearFieldErrors(fieldErrors)
  let first = ''
  const setErr = (key: string, message: string) => {
    fieldErrors[key] = message
    if (!first) first = key
  }
  if (!name.value.trim()) setErr('name', '请填写卡类型名称')
  if (kind.value !== 'count' && discount.value !== '' && (!/^[0-9](\.[0-9])?$/.test(String(discount.value)) || Number(discount.value) <= 0)) {
    setErr('discount', '折扣率须大于 0 折、小于 10 折，最多一位小数')
  }
  if (kind.value !== 'stored_value') {
    if (!definition.value.length) {
      setErr('items', '次卡和套餐至少要添加一个项目')
    }
    const seen = new Set<string>()
    for (const row of definition.value) {
      if (!row.item_id) {
        setErr(`item-${row._key}`, '请选择项目')
      } else if (seen.has(row.item_id)) {
        setErr(`item-${row._key}`, '项目不能重复')
      } else {
        seen.add(row.item_id)
      }
      const paid = Number(row.paid_count)
      if (String(row.paid_count).trim() === '' || !Number.isInteger(paid) || paid < 1 || paid > 9999) {
        setErr(`paid-${row._key}`, '购买次数须为正整数')
      }
      const gift = Number(row.gift_count)
      if (String(row.gift_count).trim() === '' || !Number.isInteger(gift) || gift < 0 || gift > 9999) {
        setErr(`gift-${row._key}`, '赠送次数须为非负整数')
      }
      if (!MONEY_8.test(String(row.unit_price).trim())) {
        setErr(`price-${row._key}`, '单次金额格式不正确')
      }
    }
  }
  if (validity.value === 'fixed_date' && !/^\d{4}-\d{2}-\d{2}$/.test(date.value.trim())) {
    setErr('date', '请选择有效期日期')
  }
  if (validity.value === 'days_after_open') {
    const d = Number(days.value)
    if (String(days.value).trim() === '' || !Number.isInteger(d) || d < 1 || d > 36500) {
      setErr('days', '天数须为 1–36500 的整数')
    }
  }
  return first
}

async function save() {
  const firstInvalid = validateCardType()
  if (firstInvalid) {
    focusField(cardFormEl.value, firstInvalid)
    return
  }
  const body = {
    name: name.value.trim(), kind: kind.value, validity_kind: validity.value,
    discount_percent: kind.value === 'count' || discount.value === '' ? null : (Number(discount.value) * 10).toFixed(2),
    items: kind.value === 'stored_value'
      ? []
      : definition.value.map(x => ({
          item_id: x.item_id,
          paid_count: Number(x.paid_count),
          gift_count: Number(x.gift_count),
          unit_price: String(x.unit_price).trim()
        })),
    validity_date: validity.value === 'fixed_date' ? date.value : undefined,
    validity_days: validity.value === 'days_after_open' ? Number(days.value) : undefined
  }
  await editor.save(async (current) => {
    const { data, error } = editing.value
      ? await api.POST('/api/ops/update_card_type', { body: { ...body, id: editing.value.id, active: active.value } })
      : await api.POST('/api/ops/create_card_type', { body })
    if (!current()) return
    if (data) {
      open.value = false
      await load()
    } else toast.add({ title: errorText(error), color: 'error' })
  })
}

const kindFilter = ref<'all' | 'stored_value' | 'count' | 'package'>('all')
const search = ref('')
const filterTabs = computed(() => [
  { key: 'all' as const, label: '全部', count: items.value.length || undefined },
  ...kindItems.map(k => ({
    key: k.value as 'stored_value' | 'count' | 'package',
    label: k.label,
    count: items.value.filter(i => i.kind === k.value).length || undefined
  }))
])
const shownItems = computed(() => {
  const term = search.value.trim().toLowerCase()
  return items.value.filter(i => (kindFilter.value === 'all' || i.kind === kindFilter.value) && (!term || i.name.toLowerCase().includes(term)))
})

function validityText(item: CardType) {
  return item.validity_kind === 'fixed_date' ? item.validity_date : item.validity_kind === 'days_after_open' ? `开卡后 ${item.validity_days} 天` : '不限'
}

const ruleEditor = useModalForm()
const { open: ruleOpen, saving: ruleSaving } = ruleEditor
const ruleEditing = ref<components['schemas']['CardUpgradeRule'] | null>(null)
const ruleFrom = ref('')
const ruleTo = ref('')
// 按钮为什么点不了（DESIGN.md 按钮），写在按钮栏左边。
const ruleBlocked = computed(() => {
  if (!ruleFrom.value) return '先选原卡类型'
  if (!ruleTo.value) return '先选目标卡类型'
  return ''
})
const ruleCondition = ref<'single_recharge' | 'total_recharge'>('single_recharge')
const ruleThreshold = ref('0.00')
const ruleActive = ref(true)
const ruleConditions = [{ label: '单次充值本金 ≥', value: 'single_recharge' }, { label: '累计充值本金 ≥', value: 'total_recharge' }]
const storedTypes = computed(() => items.value.filter(t => t.kind === 'stored_value'))
const ruleFormEl = useTemplateRef<HTMLElement>('ruleFormEl')
const ruleErrors = reactive<Record<string, string>>({})

function editRule(rule: components['schemas']['CardUpgradeRule'] | null) {
  ruleEditor.begin(() => {
    clearFieldErrors(ruleErrors)
    ruleEditing.value = rule
    ruleFrom.value = rule?.from_type_id ?? ''
    ruleTo.value = rule?.to_type_id ?? ''
    ruleCondition.value = rule?.condition_kind ?? 'single_recharge'
    ruleThreshold.value = rule?.threshold ?? '0.00'
    ruleActive.value = rule?.active ?? true
  })
}

async function saveRule() {
  clearFieldErrors(ruleErrors)
  const threshold = String(ruleThreshold.value).trim()
  if (!MONEY_8.test(threshold) || Number(threshold) <= 0) {
    ruleErrors.threshold = '门槛须大于 0，最多两位小数'
    focusField(ruleFormEl.value, 'threshold')
    return
  }
  await ruleEditor.save(async (current) => {
    const { data, error } = ruleEditing.value
      ? await api.POST('/api/ops/update_card_upgrade_rule', { body: { id: ruleEditing.value.id, threshold, active: ruleActive.value } })
      : await api.POST('/api/ops/create_card_upgrade_rule', { body: { from_type_id: ruleFrom.value, to_type_id: ruleTo.value, condition_kind: ruleCondition.value, threshold } })
    if (!current()) return
    if (data) {
      ruleOpen.value = false
      await load()
    } else toast.add({ title: errorText(error), color: 'error' })
  })
}
</script>

<template>
  <div class="space-y-4">
    <PageActions>
      <UButton @click="edit(null)">新建卡类型</UButton>
    </PageActions>
    <section aria-label="卡类型" class="space-y-3">
      <div v-if="items.length" class="flex flex-wrap items-center gap-x-3 gap-y-2">
        <ViewTabs v-model="kindFilter" :items="filterTabs" label="卡类型" />
        <UInput v-model="search" size="sm" icon="i-lucide-search" :placeholder="search ? '' : '搜索卡名'" aria-label="搜索卡类型" class="ms-auto w-40" />
      </div>
      <div class="overflow-x-auto">
        <ListSkeleton v-if="loading && !items.length" :rows="3" />
        <LoadError v-else-if="loadError && !items.length" title="卡类型加载失败" :hint="loadError" @retry="load()" />
        <EmptyState v-else-if="!items.length" art="card" title="还没有卡类型" />
        <EmptyState v-else-if="!shownItems.length" title="没有符合条件的卡类型" />
        <template v-else>
          <div class="hidden items-center gap-x-4 border-b border-default px-3 py-2 text-sm text-muted sm:flex">
            <span class="min-w-40 flex-1">名称</span>
            <span class="w-24">折扣</span>
            <span class="w-36">有效期</span>
            <span class="w-12" />
          </div>
          <div
            v-for="item in shownItems"
            :key="item.id"
            :data-card-type="item.name"
            class="group/row flex cursor-pointer flex-wrap items-center gap-x-4 gap-y-1 border-b border-default px-3 py-2 text-sm hover:bg-hover"
            :class="item.active ? '' : 'text-dimmed'"
            @click="edit(item)"
          >
            <div class="flex min-w-40 flex-1 items-center gap-2">
              <button type="button" class="text-start font-medium hover:underline" @click.stop="edit(item)">{{ item.name }}</button>
              <span class="tag bg-tag-gray">{{ kindItems.find(k => k.value === item.kind)?.label }}</span>
              <span v-if="!item.active" class="tag bg-tag-gray">停用</span>
            </div>
            <span class="w-24" :class="item.discount_percent ? 'text-muted' : 'text-dimmed'">{{ item.discount_percent ? `${Number(item.discount_percent) / 10} 折` : '不打折' }}</span>
            <span class="w-36" :class="item.validity_kind === 'none' ? 'text-dimmed' : 'text-muted'">{{ validityText(item) }}</span>
            <div class="flex w-12 justify-end">
              <UButton size="sm" color="neutral" variant="ghost" class="opacity-0 group-hover/row:opacity-100 focus-visible:opacity-100 any-pointer-coarse:opacity-100" @click.stop="edit(item)">编辑</UButton>
            </div>
          </div>
        </template>
      </div>
    </section>
    <section aria-label="升级规则">
      <div class="sec">
        <h2>升级规则</h2><span class="ms-2 font-normal text-muted">{{ upgradeRules.length }}</span>
        <UButton size="xs" color="neutral" variant="ghost" class="ms-auto" @click="editRule(null)">新建升级规则</UButton>
      </div>
      <div class="overflow-x-auto">
        <EmptyState v-if="!loading && !upgradeRules.length" class="px-3" title="还没有升级规则。" hint="储值卡累计充值或消费到门槛后，可以自动升到更高的卡。" />
        <div
          v-for="rule in upgradeRules"
          :key="rule.id"
          data-testid="upgrade-rule"
          class="group/row flex cursor-pointer flex-wrap items-center gap-x-4 gap-y-1 border-t border-default px-3 py-2 text-sm first:border-t-0 hover:bg-hover"
          :class="rule.active ? '' : 'text-dimmed'"
          @click="editRule(rule)"
        >
          <button type="button" class="flex-1 text-start font-medium hover:underline" @click.stop="editRule(rule)">{{ rule.from_type_name }} → {{ rule.to_type_name }}</button>
          <span class="text-muted tabular-nums">{{ ruleConditions.find(c => c.value === rule.condition_kind)?.label }} {{ rule.threshold }}</span>
          <span v-if="!rule.active" class="tag bg-tag-gray">停用</span>
          <UButton size="sm" color="neutral" variant="ghost" class="opacity-0 group-hover/row:opacity-100 focus-visible:opacity-100 any-pointer-coarse:opacity-100" @click.stop="editRule(rule)">编辑升级规则</UButton>
        </div>
      </div>
    </section>
    <UModal v-model:open="ruleOpen" :title="ruleEditing ? '编辑升级规则' : '新建升级规则'">
      <template #body>
        <div ref="ruleFormEl" class="space-y-5">
          <div class="grid grid-cols-2 gap-4">
            <UFormField label="原卡类型"><USelect v-model="ruleFrom" :disabled="!!ruleEditing" :items="storedTypes.map(t => ({ label: t.name, value: t.id }))" class="w-full" /></UFormField>
            <UFormField label="目标卡类型"><USelect v-model="ruleTo" :disabled="!!ruleEditing" :items="storedTypes.filter(t => t.active && t.id !== ruleFrom).map(t => ({ label: t.name, value: t.id }))" class="w-full" /></UFormField>
          </div>
          <div class="grid grid-cols-2 gap-4">
            <UFormField label="条件"><USelect v-model="ruleCondition" :disabled="!!ruleEditing" :items="ruleConditions" class="w-full" /></UFormField>
            <UFormField label="门槛" :error="ruleErrors.threshold" data-field="threshold"><UInput v-model="ruleThreshold" inputmode="decimal" class="w-full" @update:model-value="clearFieldError(ruleErrors, 'threshold')" /></UFormField>
          </div>
          <USwitch v-if="ruleEditing" v-model="ruleActive" label="启用升级规则" />
        </div>
      </template>
      <template #footer>
        <ModalActions @cancel="ruleOpen = false">
          <template v-if="ruleBlocked" #leading><span class="text-meta text-muted">{{ ruleBlocked }}</span></template>
          <UButton :loading="ruleSaving" :disabled="!!ruleBlocked" :title="ruleBlocked || undefined" @click="saveRule">保存</UButton>
        </ModalActions>
      </template>
    </UModal>
    <UModal v-model:open="open" :title="editing ? '编辑卡类型' : '新建卡类型'">
      <template #body>
        <div ref="cardFormEl" class="space-y-5">
          <UFormField label="卡类型名称" :error="fieldErrors.name" data-field="name"><UInput v-model="name" class="w-full" @update:model-value="clearFieldError(fieldErrors, 'name')" /></UFormField>
          <div class="grid grid-cols-2 gap-4">
            <UFormField label="种类"><USelect v-model="kind" :items="kindItems" class="w-full" /></UFormField>
            <UFormField v-if="kind !== 'count'" label="折扣率" :error="fieldErrors.discount" data-field="discount"><UInput v-model="discount" type="number" :min="0.1" :max="9.9" :step="0.1" placeholder="比如 8.8，空着不打折" class="w-full" @update:model-value="clearFieldError(fieldErrors, 'discount')" /></UFormField>
          </div>
          <div v-if="kind !== 'stored_value'" class="space-y-3">
            <div v-for="(row, index) in definition" :key="row._key" data-testid="card-type-item" class="space-y-2 rounded-card bg-side p-3">
              <UFormField label="项目" :error="fieldErrors[`item-${row._key}`]" :data-field="`item-${row._key}`"><USelect v-model="row.item_id" :items="catalog.filter(i => i.active || definition.some(x => x.item_id === i.id)).map(i => ({ label: i.name, value: i.id }))" class="w-full" @update:model-value="clearFieldError(fieldErrors, `item-${row._key}`)" /></UFormField>
              <div class="grid grid-cols-1 gap-3 sm:grid-cols-3">
                <UFormField label="购买次数" :error="fieldErrors[`paid-${row._key}`]" :data-field="`paid-${row._key}`"><UInput v-model="row.paid_count" type="number" :min="1" @update:model-value="clearFieldError(fieldErrors, `paid-${row._key}`)" /></UFormField>
                <UFormField label="赠送次数" :error="fieldErrors[`gift-${row._key}`]" :data-field="`gift-${row._key}`"><UInput v-model="row.gift_count" type="number" :min="0" @update:model-value="clearFieldError(fieldErrors, `gift-${row._key}`)" /></UFormField>
                <UFormField label="单次金额" :error="fieldErrors[`price-${row._key}`]" :data-field="`price-${row._key}`"><UInput v-model="row.unit_price" inputmode="decimal" @update:model-value="clearFieldError(fieldErrors, `price-${row._key}`)" /></UFormField>
              </div>
              <UButton color="error" variant="ghost" class="-ms-2" @click="removeDefinitionRow(index)">移除项目</UButton>
            </div>
            <div data-field="items">
              <UButton color="neutral" class="-ms-2 self-start text-muted hover:text-default" :disabled="definition.length >= 20" variant="ghost" @click="addDefinitionRow">添加项目</UButton>
              <p v-if="fieldErrors.items" role="alert" class="mt-1 text-meta text-error">{{ fieldErrors.items }}</p>
            </div>
            <p class="text-meta text-muted">次数售价 {{ countsPrice.toFixed(2) }}。编辑项目只影响以后开卡，已开卡保留原次数和单次金额。</p>
          </div>
          <div class="grid grid-cols-1 gap-4 sm:grid-cols-2">
            <UFormField label="有效期"><USelect v-model="validity" :items="validityItems" class="w-full" /></UFormField>
            <UFormField v-if="validity === 'fixed_date'" label="固定日期" :error="fieldErrors.date" data-field="date"><DateInput v-model="date" @update:model-value="clearFieldError(fieldErrors, 'date')" /></UFormField>
            <UFormField v-if="validity === 'days_after_open'" label="天数" :error="fieldErrors.days" data-field="days"><UInput v-model="days" type="number" :min="1" @update:model-value="clearFieldError(fieldErrors, 'days')" /></UFormField>
          </div>
          <USwitch v-if="editing" v-model="active" label="启用卡类型" />
        </div>
      </template>
      <template #footer>
        <ModalActions @cancel="open = false">
          <UButton :loading="saving" @click="save">保存</UButton>
        </ModalActions>
      </template>
    </UModal>
  </div>
</template>
