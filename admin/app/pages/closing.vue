<script setup lang="ts">
import type { components } from '~/utils/api'
import { paymentLabel } from '~/utils/paymentLabels'

// 日结：一页一天，默认昨天（今天还没营业完，后端也只收昨天及以前）。页头「‹ 日期 ›」换日子。
// 顶上一句结论，下面按收款方式对：系统记的、你点的、差，格子就在表里填；对不上的那行标出来，旁边「写个原因」跳到备注。
// 平时只要「确认日结」；封账过几天自动做（设置「自动封账天数」），想早点锁住才用「提前封账」。
definePageMeta({ permission: 'closing.daily', title: '日结' })

type SystemFigures = components['schemas']['SystemFigures']
type DayCloseDetail = components['schemas']['DayCloseDetail']
type Order = components['schemas']['Order']
type Line = components['schemas']['MethodAmount']
type AutoSeal = components['schemas']['AutoSealStatus']

const RECENT = 31
const route = useRoute()
const router = useRouter()
const api = useApi()
const toast = useToast()
const { can } = useMe()
const loadAction = useGuardedAction()
const { busy: loading } = loadAction
const closeAction = useGuardedAction()
const { busy: closing } = closeAction

const { businessDate: today, error: todayError, load: loadToday } = useStoreToday()
const date = ref('')
const sealedThrough = ref<string | null>(null)
const autoSeal = ref<AutoSeal | null>(null)
const pendingDays = ref<string[]>([])
// 没结的日子先列几天，多了再展开。
const PENDING = 4
const allPending = ref(false)
const otherPending = computed(() => pendingDays.value.filter(day => day !== date.value))
const business = ref(false)
const preview = ref<SystemFigures | null>(null)
const detail = ref<DayCloseDetail | null>(null)
const failed = ref(false)
// 列表或保存回执已经证实有日结，重读时不能再把它当成没日结。
const knownVersion = ref(0)

// 四个现场方式各自对应 close_day 的一个字段。
const FIELDS = { cash: 'cash_counted', unionpay: 'unionpay_actual', wechat: 'wechat_actual', alipay: 'alipay_actual' } as const
type Method = keyof typeof FIELDS
const actual = reactive<Record<Method, string>>({ cash: '', unionpay: '', wechat: '', alipay: '' })
const actualFieldErrors = useFieldErrors()
const { errors: actualErrors } = actualFieldErrors
const closeTable = useTemplateRef<HTMLTableElement>('closeTable')
const note = ref('')
const noteBox = useTemplateRef('noteBox')
const MONEY = /^\d{1,9}(\.\d{1,2})?$/

const yesterday = computed(() => today.value ? addDays(today.value, -1) : '')
const sealed = computed(() => !!sealedThrough.value && !!date.value && date.value <= sealedThrough.value)
const saved = computed(() => detail.value?.current ?? null)
// 页头换日子那里写「11月24日 周一」。
const dayLabel = (value: string) => `${shortDate(value)} ${weekdayOf(value)}`

async function start() {
  if (!await loadToday()) {
    failed.value = true
    toast.add({ title: todayError.value, color: 'error' })
    return
  }
  const asked = typeof route.query.date === 'string' && /^\d{4}-\d{2}-\d{2}$/.test(route.query.date) ? route.query.date : ''
  date.value = asked && asked < today.value ? asked : yesterday.value
}

// 一天的账：最近 31 天谁还没日结（提醒用）、这天日结过没有、系统此刻的数。封了账的日子只看当时存下的快照。
async function load() {
  const day = date.value
  if (!day) return
  failed.value = false
  // 单子可能因撤单、补录变了，折叠区下次点开重新取。
  ordersAction.invalidate()
  ordersOpen.value = false
  orders.value = null
  return loadAction.run(async (current) => {
    const [recent, one, live] = await Promise.all([
      api.POST('/api/ops/list_day_closes', { body: { date_from: addDays(today.value, -RECENT), date_to: yesterday.value } }),
      api.POST('/api/ops/list_day_closes', { body: { date_from: day, date_to: day } }),
      api.POST('/api/ops/preview_day_close', { body: { date: day } })
    ])
    if (!current()) return
    if (!recent.data || !one.data || !live.data) {
      failed.value = true
      toast.add({ title: errorText(recent.error ?? one.error ?? live.error), color: 'error' })
      return
    }
    knownVersion.value = Math.max(knownVersion.value, one.data.items[0]?.version ?? 0)
    let verified: DayCloseDetail | null = null
    if (knownVersion.value) {
      const { data } = await api.POST('/api/ops/get_day_close', { body: { date: day } })
      if (!current()) return
      if (!data?.current || data.current.business_date !== day || data.current.version < knownVersion.value) {
        failed.value = true
        return
      }
      verified = data
      knownVersion.value = data.current.version
    }
    sealedThrough.value = one.data.sealed_through
    autoSeal.value = one.data.auto_seal
    const closedRecently = new Set(recent.data.items.map(c => c.business_date))
    pendingDays.value = recent.data.business_days
      .filter(d => !closedRecently.has(d) && !(recent.data.sealed_through && d <= recent.data.sealed_through))
      .sort()
    business.value = one.data.business_days.includes(day)
    preview.value = live.data
    detail.value = verified
    fillForm()
    return true
  })
}

// 日结过的填上次存的数；没日结的空着，系统是 0 的方式多半当天没用，先填 0。
function fillForm() {
  const c = saved.value
  note.value = c?.note ?? ''
  actualFieldErrors.clear()
  for (const m of Object.keys(FIELDS) as Method[]) {
    const line = preview.value?.on_site.find(l => l.method === m)
    const before = c?.differences.find(d => d.method === m)?.actual
    actual[m] = before !== undefined ? String(Number(before)) : !c && line && zeroText(line.amount) ? '0' : ''
  }
}

onMounted(async () => {
  await start()
  void load()
})

// 设置没取到时连今天是哪天都不知道，重试要从头来。
async function retry() {
  if (!date.value) await start()
  void load()
}

function go(day: string) {
  if (!day || day === date.value) return
  date.value = day
  void router.replace({ query: day === yesterday.value ? {} : { date: day } })
  // 先清掉上一天的数，新一天没取到之前不显示也不能存。
  preview.value = null
  detail.value = null
  knownVersion.value = 0
  fillForm()
  void load()
}

function pickDate(value: string) {
  if (!value || busy.value || (today.value && value >= today.value)) return
  go(value)
}

// 封了账的日子看快照，其余看系统此刻的数（日结后有人补录、撤单，差会跟着变，提醒重新日结）。
const figures = computed(() => loading.value || failed.value ? null : sealed.value && saved.value ? saved.value.system : preview.value)
const onSite = computed(() => figures.value?.on_site ?? [])
const nonSite = computed(() => (figures.value?.non_site ?? []).filter(l => !zeroText(l.amount)))

function filled(method: string) {
  const value = sealed.value ? saved.value?.differences.find(d => d.method === method)?.actual : actual[method as Method]
  return value !== undefined && MONEY.test(value.trim()) ? value.trim() : null
}

function difference(line: Line) {
  const value = filled(line.method)
  if (value === null) return null
  return (cents(value) - cents(line.amount)) / 100
}

const systemTotal = computed(() => onSite.value.reduce((s, l) => s + cents(l.amount), 0) / 100)
const allFilled = computed(() => onSite.value.every(l => filled(l.method) !== null))
const actualTotal = computed(() => allFilled.value ? onSite.value.reduce((s, l) => s + cents(filled(l.method)!), 0) / 100 : null)
const totalDifference = computed(() => actualTotal.value === null ? null : Math.round((actualTotal.value - systemTotal.value) * 100) / 100)
// 实点只能是非负金额。总数为 null 表示还有空格或无效金额，也算没存。
const emptyDayDraft = computed(() => !business.value && !saved.value && !sealed.value && (actualTotal.value !== 0 || !!note.value.trim()))
const idleDay = computed(() => !!figures.value && !business.value && !figures.value.checkout_count && !systemTotal.value && !saved.value)
const hasAnyDifference = computed(() => onSite.value.some(l => (difference(l) ?? 0) !== 0))

function label(line: Line) {
  return line.method === 'cash' ? paymentLabel('cash') : line.label
}

// 差额一栏的颜色：对上绿、对不上红，没填或系统和实点都是 0 灰。
function tallyClass(d: number | null, system: string | number) {
  if (d === null || (d === 0 && zeroText(system))) return 'text-dimmed font-normal'
  return d === 0 ? 'text-muted' : 'text-default font-medium'
}

function signedYuan(n: number) {
  return `${n > 0 ? '+' : '−'}${yuan(Math.abs(n))}`
}

// 顶上一句话：这天收了多少、几单；对不上的那项说清应有多少、点出来多少、差多少；对上的合成一句。
const brief = computed(() => {
  const f = figures.value
  if (!f) return []
  const { parts, say, bold } = briefWriter()
  if (emptyDayDraft.value) {
    say('当日无营业，实点或备注未保存。请保存日结，或将实点改为 0 并清空备注。')
  } else if (!business.value && !saved.value && !f.checkout_count && !systemTotal.value) {
    say('当日无营业，无需日结。')
  } else {
    say('当日现场收款 ')
    bold(yuan(systemTotal.value))
    say(`，结账 ${f.checkout_count} 单${f.void_count ? `，撤单 ${f.void_count} 单` : ''}。`)
    const off = onSite.value.filter(l => (difference(l) ?? 0) !== 0)
    const matched = onSite.value.filter(l => difference(l) === 0 && !zeroText(l.amount))
    const blank = onSite.value.filter(l => difference(l) === null)
    off.forEach((l, i) => {
      const d = difference(l)!
      say(`${i ? '；' : ''}${label(l)}应有 ${yuan(l.amount)}，${l.method === 'cash' ? '实点' : '实际到账'} ${yuan(filled(l.method)!)}，`)
      bold(`${d > 0 ? '长款' : '短款'} ${yuan(Math.abs(d))}`, 'down')
    })
    if (matched.length) say(`${off.length ? '；' : ''}${matched.map(label).join('和')}与系统一致`)
    if (blank.length) say(`${off.length || matched.length ? '；' : ''}${blank.map(label).join('、')}未填写`)
    if (off.length || matched.length || blank.length) say('。')
  }
  if (sealed.value) say('已封账，不可改价、撤单、补录。')
  else if (saved.value && changed.value) say('日结后账目有变动，须重新日结。')
  return parts
})

// 和上次存的日结比，有没有要重新存的：没日结过、填的数或备注改了、系统的数变了（补录、撤单，连团购这些不进钱箱的也算：提前封账时后端比的是整份系统数）。
const changed = computed(() => {
  const c = saved.value
  if (!c) return true
  if ((c.note ?? '') !== note.value.trim()) return true
  if (!sealed.value && JSON.stringify(c.system) !== JSON.stringify(preview.value)) return true
  return c.differences.some(d => filled(d.method) === null || cents(filled(d.method)!) !== cents(d.actual))
})

// 封账只能接着上次封到的那天往后一天；从没封过时，昨天及以前哪天都行。
function canSeal(day: string) {
  if (!can('closing.seal') || !today.value || !day || day >= today.value) return false
  if (!sealedThrough.value) return true
  return day === addDays(sealedThrough.value, 1)
}

const canUnseal = computed(() => can('closing.unseal') && !!sealedThrough.value && date.value === sealedThrough.value)

// 没营业、没填东西的日子才跳过日结；填了就要先保存。
const needsClose = computed(() => emptyDayDraft.value || ((business.value || !!saved.value) && changed.value))
const primaryLabel = computed(() => {
  if (sealed.value || !figures.value || !needsClose.value) return ''
  return emptyDayDraft.value ? '保存日结' : '确认日结'
})
// 封账到日子自动做；要先存的都存了、又轮到这天，才给一个提前封的次要入口。
const canSealEarly = computed(() => !!figures.value && !needsClose.value && canSeal(date.value))

// 状态行里这天什么时候自动封账。
const autoSealNote = computed(() => autoSeal.value && !sealed.value && date.value ? autoSealText(date.value, today.value, autoSeal.value) : null)

// 取数或存日结的时候不让换日子。
const busy = computed(() => loading.value || closing.value)

// validateActuals 检查实点金额是否都已填且格式正确；不合格时把焦点移到第一格。
function validateActuals() {
  let firstInvalid: Method | '' = ''
  actualFieldErrors.clear()
  for (const line of onSite.value) {
    const method = line.method as Method
    if (filled(method) === null) {
      actualErrors[method] = actual[method].trim() ? '金额格式不正确' : '请填写实点金额，无则填 0'
      if (!firstInvalid) firstInvalid = method
    }
  }
  if (firstInvalid) {
    actualFieldErrors.focus(closeTable.value, firstInvalid)
    return false
  }
  return true
}

async function saveClose() {
  if (busy.value || !validateActuals()) return
  const day = date.value
  const current = loadAction.hold()
  await closeAction.run(async () => {
    const { data, error } = await api.POST('/api/ops/close_day', {
      body: {
        date: day,
        cash_counted: actual.cash.trim(),
        unionpay_actual: actual.unionpay.trim(),
        wechat_actual: actual.wechat.trim(),
        alipay_actual: actual.alipay.trim(),
        note: note.value.trim() || undefined
      }
    })
    if (!current() || date.value !== day) return
    if (!data) {
      toast.add({ title: errorText(error), color: 'error' })
      return
    }
    const off = data.differences.filter(d => Number(d.difference) !== 0).length
    toast.add({ title: `已日结（${dayLabel(day)}，第 ${data.version} 版）${off ? `，${off} 项不一致` : '，全部一致'}`, color: 'success' })
    knownVersion.value = data.version
    await load()
  }, 'hold')
}

function writeReason() {
  noteBox.value?.textareaRef?.focus()
}

// 这天的单：点开才取，看每单怎么付的。要开单权限。
const ordersOpen = ref(false)
const orders = ref<Order[] | null>(null)
const ordersTotal = ref(0)
const ordersAction = useGuardedAction()

// 收款方式显示名统一来自 utils/paymentLabels（#709）。
function payName(method: string) {
  return paymentLabel(method)
}

watch(ordersOpen, async (open) => {
  if (!open || orders.value) return
  await ordersAction.post(
    () => api.POST('/api/ops/list_orders', { body: { business_date: date.value, limit: 100 } }),
    (data) => {
      orders.value = data.items
      ordersTotal.value = data.total
    }
  )
})

function payText(o: Order) {
  if (!o.payments.length) return ''
  return o.payments.map(p => `${payName(p.method)} ${yuan(p.amount)}`).join(' + ')
}

const history = computed(() => [...(detail.value?.versions ?? [])].sort((a, b) => b.version - a.version))

function offText(differences: components['schemas']['MethodDifference'][]) {
  const off = differences.filter(d => Number(d.difference) !== 0)
  return off.length ? off.map(d => `${d.method === 'cash' ? paymentLabel('cash') : d.label} ${signedYuan(Number(d.difference))}`).join('，') : '全部一致'
}

// 提前封账确认。
const sealForm = useModalForm()
const sealDate = ref('')

function openSeal() {
  sealForm.begin(() => {
    sealDate.value = date.value
  })
}

function saveSeal() {
  if (busy.value || sealDate.value !== date.value || !canSealEarly.value) return
  void sealForm.post(
    () => api.POST('/api/ops/seal_day', { body: { date: sealDate.value } }),
    async () => {
      sealForm.open.value = false
      toast.add({ title: `已封账，${sealDate.value} 及之前的账目已锁定`, color: 'success' })
      await load()
    }
  )
}

// 撤销封账：只撤最后封的那天，要写原因。
const unsealForm = useModalForm()
const unsealReason = ref('')
const unsealError = ref('')
const unsealBox = useTemplateRef('unsealBox')

function openUnseal() {
  unsealForm.begin(() => {
    unsealReason.value = ''
    unsealError.value = ''
  })
}

function saveUnseal() {
  const reason = unsealReason.value.trim()
  if (!reason) {
    unsealError.value = '请填写撤销封账的原因'
    void nextTick(() => unsealBox.value?.textareaRef?.focus())
    return
  }
  unsealError.value = ''
  const day = sealedThrough.value
  void unsealForm.post(
    () => api.POST('/api/ops/unseal_day', { body: { reason } }),
    async () => {
      unsealForm.open.value = false
      toast.add({ title: `已撤销 ${day} 的封账`, color: 'success' })
      await load()
    }
  )
}
</script>

<template>
  <div class="space-y-8">
    <PageActions>
      <UButton v-if="canSealEarly" color="neutral" variant="ghost" :disabled="busy" @click="openSeal">提前封账</UButton>
      <PrimaryAction>
        <UButton v-if="primaryLabel" :loading="closing" :disabled="loading" @click="saveClose">{{ primaryLabel }}</UButton>
      </PrimaryAction>
    </PageActions>

    <div v-if="date">
      <DayPicker :model-value="date" :title="dayLabel(date)" :max="yesterday" :disabled="busy" label="日结日期" data-testid="close-date" @update:model-value="pickDate" />
    </div>

    <LoadError
      v-if="failed"
      :title="knownVersion ? `第 ${knownVersion} 版日结已保存，账目加载不完整` : '当日账目加载失败'"
      :hint="knownVersion ? '请重试加载，无需重复保存。' : undefined"
      @retry="retry"
    />
    <ListSkeleton v-else-if="!figures" :rows="5" />

    <template v-else>
      <!-- 左边点钱对账，右边是封账、没结的日子和存过的记录。 -->
      <div class="home-two items-start">
        <div class="space-y-9">
          <ReportBrief :parts="brief" data-testid="close-brief" />
          <section>
            <h2 class="mb-1 text-lead font-semibold">按收款方式核对<span v-if="idleDay" class="ms-3 text-meta font-normal text-muted">无营业收款，已自动填 0</span></h2>
            <div class="-mx-3 overflow-x-auto px-3">
              <table ref="closeTable" class="roster middle" data-testid="close-form">
                <thead>
                  <tr>
                    <th scope="col" class="text-start">方式</th>
                    <th scope="col" class="text-right">系统金额</th>
                    <th scope="col" class="text-right">实点金额</th>
                    <th scope="col" class="text-right">差额</th>
                    <th v-if="!sealed" scope="col"><span class="sr-only">说明</span></th>
                  </tr>
                </thead>
                <tbody>
                  <tr v-for="line in onSite" :key="line.method" :data-method="line.method" :data-field="line.method">
                    <td class="whitespace-nowrap">{{ label(line) }}</td>
                    <td class="text-right tabular-nums" :class="dimZero(line.amount)">{{ yuanCell(line.amount) }}</td>
                    <td class="py-1!">
                      <div class="flex flex-col items-end">
                        <span v-if="sealed" class="tabular-nums" :class="dimZero(filled(line.method))">{{ filled(line.method) === null ? '未填' : yuanCell(filled(line.method)) }}</span>
                        <template v-else>
                          <!-- 往右让 8px，数字和表头、合计对齐。 -->
                          <UInput
                            v-model="actual[line.method as Method]"
                            :disabled="busy"
                            inputmode="decimal"
                            :aria-label="`${line.label}实点金额`"
                            :aria-invalid="actualErrors[line.method as Method] ? 'true' : undefined"
                            :aria-describedby="actualErrors[line.method as Method] ? `actual-err-${line.method}` : undefined"
                            :color="actualErrors[line.method as Method] ? 'error' : undefined"
                            :highlight="!!actualErrors[line.method as Method]"
                            placeholder="未填"
                            class="-me-2 w-28"
                            :ui="{ base: ['h-8 py-1 px-2 text-sm text-right tabular-nums', zeroText(actual[line.method as Method]) && 'text-dimmed'] }"
                            @update:model-value="actualFieldErrors.clear(line.method)"
                          />
                          <p v-if="actualErrors[line.method as Method]" :id="`actual-err-${line.method}`" role="alert" class="mt-1 text-right text-xs text-error">{{ actualErrors[line.method as Method] }}</p>
                        </template>
                      </div>
                    </td>
                    <td class="text-right tabular-nums whitespace-nowrap" :class="tallyClass(difference(line), line.amount)">
                      {{ difference(line) === 0 && zeroText(line.amount) ? '—' : tallyText(difference(line)) }}
                    </td>
                    <td v-if="!sealed">
                      <UButton v-if="difference(line)" size="sm" color="neutral" variant="ghost" @click="writeReason">填写原因</UButton>
                    </td>
                  </tr>
                  <tr class="font-semibold" data-testid="close-total">
                    <td class="whitespace-nowrap">现场合计</td>
                    <td class="text-right tabular-nums" :class="dimZero(systemTotal)">{{ yuanCell(systemTotal) }}</td>
                    <td class="text-right tabular-nums" :class="dimZero(actualTotal)">{{ actualTotal === null ? '' : yuanCell(actualTotal) }}</td>
                    <td class="text-right tabular-nums whitespace-nowrap" :class="tallyClass(totalDifference, systemTotal)">{{ totalDifference === 0 && !systemTotal ? '—' : tallyText(totalDifference) }}</td>
                    <td v-if="!sealed" />
                  </tr>
                  <tr v-for="line in nonSite" :key="line.method" class="text-muted" :data-method="line.method">
                    <td>{{ line.label }}<span class="text-muted">（不计入钱箱）</span></td>
                    <td class="text-right tabular-nums" :class="dimZero(line.amount)">{{ yuanCell(line.amount) }}</td>
                    <td class="text-right text-dimmed">—</td>
                    <td class="text-right text-dimmed">—</td>
                    <td v-if="!sealed" />
                  </tr>
                </tbody>
              </table>
            </div>
            <p v-if="figures.unrecorded.count" class="mt-2 text-meta text-muted">另有 {{ figures.unrecorded.count }} 笔未记录收款方式，共 {{ yuan(figures.unrecorded.amount) }}，未计入上方合计</p>
          </section>
          <UFormField v-if="!sealed && (!idleDay || hasAnyDifference || note.trim())" label="备注">
            <UTextarea ref="noteBox" v-model="note" :disabled="busy" :maxlength="200" :rows="2" class="w-full" placeholder="差异原因，例如：找零短少 5 元" />
          </UFormField>
          <p v-else-if="sealed && saved?.note" class="text-sm text-muted">备注：{{ saved.note }}</p>
        </div>

        <div class="space-y-11">
          <section>
            <h2 class="text-lead font-semibold">封账</h2>
            <div class="mt-1 flex items-start justify-between gap-4 border-b border-line py-3">
              <div>
                <p class="text-base font-medium" data-testid="sealed-through">{{ sealedThrough ? `已封账至 ${sealedThrough}` : '未封账' }}</p>
                <p v-if="autoSealNote" class="mt-0.5 text-meta" :class="autoSealNote.blocked ? 'text-default' : 'text-dimmed'" data-testid="auto-seal">{{ autoSealNote.text }}</p>
              </div>
              <UButton v-if="canUnseal" size="sm" color="neutral" variant="ghost" @click="openUnseal">撤销封账</UButton>
              <UButton v-else-if="sealedThrough && sealedThrough !== date && can('closing.unseal')" size="sm" color="neutral" variant="ghost" :disabled="busy" @click="go(sealedThrough)">前往 {{ sealedThrough.slice(5) }} 撤销封账</UButton>
            </div>
          </section>

          <section v-if="otherPending.length || date === yesterday" data-testid="pending-days">
            <h2 class="text-lead font-semibold">未日结<span v-if="otherPending.length" class="ms-2 text-sm font-normal text-dimmed">还有 {{ otherPending.length }} 天</span></h2>
            <ul class="mt-1">
              <li v-for="d in allPending ? otherPending : otherPending.slice(0, PENDING)" :key="d" class="flex min-h-12 items-center justify-between gap-4 border-b border-line text-base">
                <span>{{ dayLabel(d) }}</span>
                <UButton size="sm" color="neutral" variant="ghost" :aria-label="d.slice(5)" :disabled="busy" @click="go(d)">核对</UButton>
              </li>
              <!-- 默认落在昨天：今天还没营业完，后端也只收昨天及以前；不说一句，收银员会以为今天已经结过了。 -->
              <li v-if="date === yesterday" class="flex min-h-12 items-center border-b border-line text-sm text-dimmed" data-testid="today-later">今天（{{ shortDate(today) }}）营业日结束后可日结</li>
            </ul>
            <button v-if="otherPending.length > PENDING" type="button" class="tap-area mt-3 text-meta text-dimmed hover:text-default" @click="allPending = !allPending">{{ allPending ? '收起' : `展开全部 ${otherPending.length} 天` }}</button>
          </section>

          <section v-if="history.length" data-testid="close-versions">
            <h2 class="text-lead font-semibold">日结记录</h2>
            <ol class="mt-1">
              <li v-for="v in history" :key="v.id" class="border-b border-line py-3">
                <p class="flex justify-between gap-4 text-base"><span class="font-medium">第 {{ v.version }} 版</span><span class="text-meta text-dimmed tabular-nums">{{ formatStamp(v.created_at) }}</span></p>
                <p class="mt-0.5 text-meta text-dimmed">{{ offText(v.differences) }}</p>
              </li>
            </ol>
          </section>

          <details v-if="can('order.create') && (figures.checkout_count || figures.void_count)" :open="ordersOpen" data-testid="close-orders" @toggle="ordersOpen = ($event.target as HTMLDetailsElement).open">
            <summary class="unfold">当日 {{ figures.checkout_count }} 单</summary>
            <ListSkeleton v-if="!orders" :rows="3" class="mt-2" />
            <ul v-else class="row-list mt-2 text-sm">
              <li v-for="o in orders" :key="o.id" class="flex items-center gap-3 py-2">
                <span class="w-12 text-meta text-muted tabular-nums">{{ storeTime(o.opened_at) }}</span>
                <span class="min-w-0 flex-1 truncate">{{ o.items.map(i => i.item_name).join('、') || '无项目' }}</span>
                <span v-if="o.status === 'voided'" class="tag bg-tag-gray">已撤单</span>
                <span class="text-muted tabular-nums">{{ payText(o) }}</span>
              </li>
              <li v-if="ordersTotal > orders.length" class="py-2 text-meta text-muted">仅列前 {{ orders.length }} 单，共 {{ ordersTotal }} 单</li>
            </ul>
          </details>
        </div>
      </div>
    </template>

    <FormModal v-model:open="sealForm.open.value" :title="`提前封账到 ${sealDate}`" body-class="space-y-2 text-sm" submit-label="封账" :loading="sealForm.saving.value" @submit="saveSeal">
      <!-- 封之前把这天的数再摆一遍：收了多少、日结对出的差。 -->
      <div class="rounded-card bg-fill px-4 py-3" data-testid="seal-summary">
        <p>{{ sealDate }} 现场收款 <span class="font-semibold tabular-nums">{{ yuan(systemTotal) }}</span>，结账 {{ figures?.checkout_count ?? 0 }} 单。</p>
        <template v-if="saved">
          <p :class="hasAnyDifference ? 'text-default' : 'text-muted'">日结核对：{{ offText(saved.differences) }}</p>
          <p v-if="saved.note" class="wrap-anywhere text-muted">备注：{{ saved.note }}</p>
        </template>
        <!-- empty-state-exempt: 日结结论里的一句，跟上一句并列 -->
        <p v-else class="text-muted">当日无营业，无需日结。</p>
      </div>
      <p>封账后 {{ sealDate }} 及以前的单据不可改价、撤单、补录，退款须走售后；仍可更换服务人员。</p>
      <p v-if="!sealedThrough" class="text-muted">首次封账，{{ sealDate }} 以前的营业日一并封账。</p>
    </FormModal>

    <FormModal v-model:open="unsealForm.open.value" :title="`撤销 ${sealedThrough ?? ''} 的封账`" :description="`撤销后当日账目恢复可改，修改后须重新日结。${autoSeal ? `${autoSeal.days} 天后重新自动封账。` : ''}`" body-class="" submit-label="撤销封账" submit-color="error" :loading="unsealForm.saving.value" @submit="saveUnseal">
      <UFormField label="原因" required :error="unsealError || undefined">
        <UTextarea ref="unsealBox" v-model="unsealReason" :maxlength="200" :rows="2" class="w-full" placeholder="例如：漏录一笔现金" @update:model-value="unsealError = ''" />
      </UFormField>
    </FormModal>
  </div>
</template>
