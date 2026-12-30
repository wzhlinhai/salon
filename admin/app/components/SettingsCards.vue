<script setup lang="ts">
import type { components } from '~/utils/api'

// 卡与储值：卖哪些卡、充到多少升级，下面是用卡、积分和退卡的规则。
type CardType = components['schemas']['CardType']
type DefinitionRow = components['schemas']['CardTypeItemInput'] & { _key: number }
let nextItemKey = 1
const api = useApi()
const { can } = useMe()
const canManage = computed(() => can('settings.manage'))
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
  keep: { name: 'settings-cards', refs: { items, catalog, upgradeRules } },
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

onMounted(() => {
  if (canManage.value) void load()
})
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
const cardValidation = useFieldErrors()
const { errors: fieldErrors } = cardValidation

function addDefinitionRow() {
  cardValidation.clear('items')
  definition.value.push({ _key: nextItemKey++, item_id: '', paid_count: 1, gift_count: 0, unit_price: '0.00' })
}

function removeDefinitionRow(index: number) {
  const removed = definition.value[index]
  definition.value.splice(index, 1)
  if (removed) {
    for (const prefix of ['item', 'paid', 'gift', 'price']) {
      cardValidation.clear(`${prefix}-${removed._key}`)
    }
  }
}

watch(kind, () => {
  cardValidation.clear('discount')
  cardValidation.clear('items')
})

watch(validity, () => {
  cardValidation.clear('date')
  cardValidation.clear('days')
})

function edit(item: CardType | null) {
  editor.begin(() => {
    cardValidation.clear()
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
  cardValidation.clear()
  let first = ''
  const setErr = (key: string, message: string) => {
    fieldErrors[key] = message
    if (!first) first = key
  }
  const checkInt = (key: string, raw: unknown, min: number, max: number, message: string) => {
    const n = Number(raw)
    if (String(raw).trim() === '' || !Number.isInteger(n) || n < min || n > max) setErr(key, message)
  }
  if (!name.value.trim()) setErr('name', '请填写卡类型名称')
  if (kind.value !== 'count' && discount.value !== '' && (!/^[0-9](\.[0-9])?$/.test(String(discount.value)) || Number(discount.value) <= 0)) {
    setErr('discount', '折扣率须大于 0 折、小于 10 折，最多一位小数')
  }
  if (kind.value !== 'stored_value') {
    if (!definition.value.length) setErr('items', '次卡和套餐至少要添加一个项目')
    const seen = new Set<string>()
    for (const row of definition.value) {
      if (!row.item_id) setErr(`item-${row._key}`, '请选择项目')
      else if (seen.has(row.item_id)) setErr(`item-${row._key}`, '项目不能重复')
      else seen.add(row.item_id)
      checkInt(`paid-${row._key}`, row.paid_count, 1, 9999, '购买次数须为正整数')
      checkInt(`gift-${row._key}`, row.gift_count, 0, 9999, '赠送次数须为非负整数')
      if (!MONEY_8.test(String(row.unit_price).trim())) setErr(`price-${row._key}`, '单次金额格式不正确')
    }
  }
  if (validity.value === 'fixed_date' && !/^\d{4}-\d{2}-\d{2}$/.test(date.value.trim())) setErr('date', '请选择有效期日期')
  if (validity.value === 'days_after_open') checkInt('days', days.value, 1, 36500, '天数须为 1–36500 的整数')
  return first
}

async function save() {
  const firstInvalid = validateCardType()
  if (firstInvalid) {
    cardValidation.focus(cardFormEl.value, firstInvalid)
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
  await editor.post(
    () => editing.value
      ? api.POST('/api/ops/update_card_type', { body: { ...body, id: editing.value.id, active: active.value } })
      : api.POST('/api/ops/create_card_type', { body }),
    async () => {
      open.value = false
      // 刚存的那张可能排在后面，展开这一组让人看得到。
      expanded[kind.value] = true
      await load()
    }
  )
}

const SHORT = 8
const expanded = reactive<Record<string, boolean>>({})
const showStopped = ref(false)
const groups = computed(() => kindItems.map(k => ({ key: k.value, label: k.label, items: items.value.filter(i => i.active && i.kind === k.value) })).filter(g => g.items.length))
const stopped = computed(() => items.value.filter(i => !i.active))

function validityText(item: CardType) {
  return item.validity_kind === 'fixed_date' ? item.validity_date : item.validity_kind === 'days_after_open' ? `开卡后 ${item.validity_days} 天` : ''
}

// 储值卡都写明几折：卡名里带几折的也照写，名字是名字，收银按这里设的打折。
function discountText(item: CardType) {
  if (item.discount_percent) return `${Number(item.discount_percent) / 10} 折`
  return item.kind === 'stored_value' ? '无折扣' : ''
}

// 次卡、套餐里有什么：「剪发 10 次、护理 2 次」。
const itemNames = computed(() => new Map(catalog.value.map(i => [i.id, i.name])))
const contentText = (item: CardType) => item.items.map(x => `${itemNames.value.get(x.item_id) ?? '项目'} ${x.paid_count + x.gift_count} 次`).join('、')

const ruleEditor = useModalForm()
const { open: ruleOpen, saving: ruleSaving } = ruleEditor
const ruleEditing = ref<components['schemas']['CardUpgradeRule'] | null>(null)
const ruleFrom = ref('')
const ruleTo = ref('')
// 按钮为什么点不了（DESIGN.md 按钮），写在按钮栏左边。
const ruleBlocked = computed(() => {
  if (!ruleFrom.value) return '请选择原卡类型'
  if (!ruleTo.value) return '请选择目标卡类型'
  return ''
})
const ruleCondition = ref<'single_recharge' | 'total_recharge'>('single_recharge')
const ruleThreshold = ref('0.00')
const ruleActive = ref(true)
const ruleConditions = [{ label: '单次充值本金 ≥', value: 'single_recharge' }, { label: '累计充值本金 ≥', value: 'total_recharge' }]
const storedTypes = computed(() => items.value.filter(t => t.kind === 'stored_value'))
const ruleFormEl = useTemplateRef<HTMLElement>('ruleFormEl')
const ruleValidation = useFieldErrors()
const { errors: ruleErrors } = ruleValidation

function editRule(rule: components['schemas']['CardUpgradeRule'] | null) {
  ruleEditor.begin(() => {
    ruleValidation.clear()
    ruleEditing.value = rule
    ruleFrom.value = rule?.from_type_id ?? ''
    ruleTo.value = rule?.to_type_id ?? ''
    ruleCondition.value = rule?.condition_kind ?? 'single_recharge'
    ruleThreshold.value = rule?.threshold ?? '0.00'
    ruleActive.value = rule?.active ?? true
  })
}

async function saveRule() {
  ruleValidation.clear()
  const threshold = String(ruleThreshold.value).trim()
  if (!MONEY_8.test(threshold) || Number(threshold) <= 0) {
    ruleValidation.fail('threshold', '门槛须大于 0，最多两位小数', ruleFormEl.value)
    return
  }
  await ruleEditor.post(
    () => ruleEditing.value
      ? api.POST('/api/ops/update_card_upgrade_rule', { body: { id: ruleEditing.value.id, threshold, active: ruleActive.value } })
      : api.POST('/api/ops/create_card_upgrade_rule', { body: { from_type_id: ruleFrom.value, to_type_id: ruleTo.value, condition_kind: ruleCondition.value, threshold } }),
    async () => {
      ruleOpen.value = false
      await load()
    }
  )
}
</script>

<template>
  <div>
    <SettingsHead title="卡与储值">
      <PrimaryAction v-if="canManage"><UButton @click="edit(null)">新建卡类型</UButton></PrimaryAction>
    </SettingsHead>
    <div v-if="canManage" class="mb-12">
      <ListView :loading="loading" :error="loadError" :empty="!items.length" :rows="3" error-title="卡类型加载失败" empty-title="暂无卡类型" @retry="load()">
        <div class="space-y-12">
          <section v-for="group in groups" :key="group.key" :data-card-kind="group.key">
            <h3 class="flex min-h-8 items-center gap-2 text-lead font-semibold">{{ group.label }}</h3>
            <table class="roster lines">
              <thead class="sr-only"><tr><th scope="col">名称</th><th scope="col">有效期</th><th scope="col">折扣</th></tr></thead>
              <tbody>
                <tr v-for="item in expanded[group.key] ? group.items : group.items.slice(0, SHORT)" :key="item.id" :data-card-type="item.name" class="person" @click="edit(item)">
                  <td>
                    <button type="button" class="block text-start font-medium" @click.stop="edit(item)">{{ item.name }}</button>
                    <p v-if="contentText(item)">{{ contentText(item) }}</p>
                  </td>
                  <td class="text-right whitespace-nowrap text-muted">{{ validityText(item) }}</td>
                  <td class="text-right font-medium whitespace-nowrap" :class="!item.discount_percent && 'text-dimmed'">{{ discountText(item) }}</td>
                </tr>
              </tbody>
            </table>
            <ShowAll v-model="expanded[group.key]" :total="group.items.length" :short="SHORT" unit="种" />
          </section>
          <section v-if="stopped.length">
            <button type="button" class="unfold" :aria-expanded="showStopped" @click="showStopped = !showStopped">{{ showStopped ? '收起已停用' : `已停用 ${stopped.length} 种` }}</button>
            <FoldBox>
              <div v-if="showStopped">
                <table class="roster lines">
                  <tbody class="text-dimmed">
                    <tr v-for="item in stopped" :key="item.id" :data-card-type="item.name" class="person" @click="edit(item)">
                      <td>
                        <button type="button" class="block text-start font-medium" @click.stop="edit(item)">{{ item.name }}</button>
                        <p v-if="contentText(item)">{{ contentText(item) }}</p>
                      </td>
                      <td class="text-right whitespace-nowrap text-muted">{{ validityText(item) }}</td>
                      <td class="text-right font-medium whitespace-nowrap" :class="!item.discount_percent && 'text-dimmed'">{{ discountText(item) }}</td>
                    </tr>
                  </tbody>
                </table>
              </div>
            </FoldBox>
          </section>
          <section aria-label="升级规则">
            <header class="flex min-h-8 items-center gap-2">
              <h3 class="me-auto text-lead font-semibold">充值升级</h3>
              <UButton size="sm" color="neutral" variant="ghost" @click="editRule(null)">新建升级规则</UButton>
            </header>
            <EmptyState v-if="!upgradeRules.length" title="暂无升级规则" />
            <button v-for="rule in upgradeRules" :key="rule.id" type="button" data-testid="upgrade-rule" class="-mx-3 flex min-h-11 w-[calc(100%+24px)] items-center gap-6 border-b border-line last:border-0 px-3 py-2.5 text-start text-base hover:bg-row-hover" :class="!rule.active && 'text-dimmed'" @click="editRule(rule)">
              <span class="min-w-0 flex-1 font-medium">{{ rule.from_type_name }} 升 {{ rule.to_type_name }}</span>
              <span class="tabular-nums">{{ rule.condition_kind === 'single_recharge' ? '单次' : '累计' }}充值满 {{ yuan(rule.threshold) }}{{ rule.active ? '' : '，停用' }}</span>
            </button>
          </section>
        </div>
      </ListView>
    </div>
    <div class="space-y-12">
      <SettingBlock section="card-types" block="use" title="用卡与积分" />
      <SettingBlock section="card-types" block="refund" title="退卡" />
    </div>
    <FormModal v-model:open="ruleOpen" :title="ruleEditing ? '编辑升级规则' : '新建升级规则'" body-class="" submit-label="保存" :loading="ruleSaving" :blocked="ruleBlocked" @submit="saveRule">
      <div ref="ruleFormEl" class="space-y-5">
        <div class="grid grid-cols-2 gap-4">
          <UFormField label="原卡类型"><USelect v-model="ruleFrom" :disabled="!!ruleEditing" :items="storedTypes.map(t => ({ label: t.name, value: t.id }))" class="w-full" /></UFormField>
          <UFormField label="目标卡类型"><USelect v-model="ruleTo" :disabled="!!ruleEditing" :items="storedTypes.filter(t => t.active && t.id !== ruleFrom).map(t => ({ label: t.name, value: t.id }))" class="w-full" /></UFormField>
        </div>
        <div class="grid grid-cols-2 gap-4">
          <UFormField label="条件"><USelect v-model="ruleCondition" :disabled="!!ruleEditing" :items="ruleConditions" class="w-full" /></UFormField>
          <UFormField label="门槛" :error="ruleErrors.threshold" data-field="threshold"><UInput v-model="ruleThreshold" inputmode="decimal" class="w-full" @update:model-value="ruleValidation.clear('threshold')" /></UFormField>
        </div>
        <USwitch v-if="ruleEditing" v-model="ruleActive" label="启用升级规则" />
      </div>
    </FormModal>
    <FormModal v-model:open="open" :title="editing ? '编辑卡类型' : '新建卡类型'" body-class="" submit-label="保存" :loading="saving" @submit="save">
      <div ref="cardFormEl" class="space-y-5">
        <UFormField label="卡类型名称" :error="fieldErrors.name" data-field="name"><UInput v-model="name" class="w-full" @update:model-value="cardValidation.clear('name')" /></UFormField>
        <div class="grid grid-cols-2 gap-4">
          <UFormField label="种类"><USelect v-model="kind" :items="kindItems" class="w-full" /></UFormField>
          <UFormField v-if="kind !== 'count'" label="折扣率" :error="fieldErrors.discount" data-field="discount"><UInput v-model="discount" type="number" :min="0.1" :max="9.9" :step="0.1" placeholder="例如 8.8，留空无折扣" class="w-full" @update:model-value="cardValidation.clear('discount')" /></UFormField>
        </div>
        <div v-if="kind !== 'stored_value'" class="space-y-3">
          <div v-for="(row, index) in definition" :key="row._key" data-testid="card-type-item" class="space-y-3 border-b border-line last:border-0 pb-4">
            <UFormField label="项目" :error="fieldErrors[`item-${row._key}`]" :data-field="`item-${row._key}`"><USelect v-model="row.item_id" :items="catalog.filter(i => i.active || definition.some(x => x.item_id === i.id)).map(i => ({ label: i.name, value: i.id }))" class="w-full" @update:model-value="cardValidation.clear(`item-${row._key}`)" /></UFormField>
            <div class="grid grid-cols-1 gap-3 sm:grid-cols-3">
              <UFormField label="购买次数" :error="fieldErrors[`paid-${row._key}`]" :data-field="`paid-${row._key}`"><UInput v-model="row.paid_count" type="number" :min="1" @update:model-value="cardValidation.clear(`paid-${row._key}`)" /></UFormField>
              <UFormField label="赠送次数" :error="fieldErrors[`gift-${row._key}`]" :data-field="`gift-${row._key}`"><UInput v-model="row.gift_count" type="number" :min="0" @update:model-value="cardValidation.clear(`gift-${row._key}`)" /></UFormField>
              <UFormField label="单次金额" :error="fieldErrors[`price-${row._key}`]" :data-field="`price-${row._key}`"><UInput v-model="row.unit_price" inputmode="decimal" @update:model-value="cardValidation.clear(`price-${row._key}`)" /></UFormField>
            </div>
            <UButton color="error" variant="ghost" @click="removeDefinitionRow(index)">移除项目</UButton>
          </div>
          <div data-field="items">
            <UButton color="neutral" class="self-start text-muted hover:text-default" :disabled="definition.length >= 20" variant="ghost" @click="addDefinitionRow">添加项目</UButton>
            <p v-if="fieldErrors.items" role="alert" class="mt-1 text-meta text-error">{{ fieldErrors.items }}</p>
          </div>
          <p class="text-meta text-muted">次数售价 {{ countsPrice.toFixed(2) }}。修改仅影响后续开卡。</p>
        </div>
        <div class="grid grid-cols-1 gap-4 sm:grid-cols-2">
          <UFormField label="有效期"><USelect v-model="validity" :items="validityItems" class="w-full" /></UFormField>
          <UFormField v-if="validity === 'fixed_date'" label="固定日期" :error="fieldErrors.date" data-field="date"><DateInput v-model="date" @update:model-value="cardValidation.clear('date')" /></UFormField>
          <UFormField v-if="validity === 'days_after_open'" label="天数" :error="fieldErrors.days" data-field="days"><UInput v-model="days" type="number" :min="1" @update:model-value="cardValidation.clear('days')" /></UFormField>
        </div>
        <USwitch v-if="editing" v-model="active" label="启用卡类型" />
      </div>
    </FormModal>
  </div>
</template>

<style scoped>
.lines { table-layout: fixed; }
.lines :is(th, td):nth-child(2) { width: 160px; }
.lines :is(th, td):nth-child(3) { width: 100px; }
</style>
