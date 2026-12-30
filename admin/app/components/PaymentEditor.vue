<script setup lang="ts">
import { cashierMethodItems as defaultMethods } from '~/utils/paymentLabels'
import { defaultPayments, nextSplitRow, PICK_METHOD, removeSplitRow } from '~/utils/checkout'

interface Payment { method: string, amount: string }
const props = defineProps<{
  expected: string
  methods?: { label: string, value: string }[]
  resetKey?: number
  issue?: string
  submitting?: boolean
  // 收银台用：方式按钮和金额框都放大到 44 高，应收已经在上面用大字写了，这里不再重复；平时收起金额框（见下面 collapsed）。
  counter?: boolean
  // 建起来时默认点哪种方式：收银台有够付的计价卡时是卡余额，否则给空、等前台自己点；不传（售卡、补款）就是现金。
  // 点过以后再变不跟着改；还没点过时，重新试算（resetKey）会照新的默认方式填。
  initialMethod?: string
}>()
const payments = defineModel<Payment[]>({ default: () => [] })
const touched = defineModel<boolean>('touched', { default: false })
const methods = computed(() => props.methods ?? defaultMethods)
const total = computed(() => payments.value.reduce((sum, p) => sum + cents(p.amount), 0))
const paymentIssue = computed(() => props.issue ?? paymentAmountIssue(payments.value, props.expected))

// 收银台平时只露一排付款方式（绝大多数单是一种方式付清）：点哪种就按应收全额收，金额框收起来；
// 点「分开付」才展开成一行一种方式、各填金额。换单、改项目时收银台先清掉试算，本组件重建，回到收起、默认方式；
// 同一张单重新试算（换计价卡，resetKey 变了）只收起，不动已经点好的付款方式。
const splitting = ref(false)
const single = ref(initial())
const collapsed = computed(() => props.counter && !splitting.value && payments.value.length <= 1)
// 一行一笔：左边下拉选方式、右边填金额。只有一笔时（售卡、补款）照旧平铺，一眼看全、一下点到。
const rowPicker = computed(() => props.counter || payments.value.length > 1)
// 还没点收款方式是正常的第一步，不是错误：提示用灰字，不用橙字。
const unpicked = computed(() => collapsed.value && paymentIssue.value === PICK_METHOD)

function usable(method: string) {
  return methods.value.some(m => m.value === method)
}

function initial() {
  if (props.initialMethod === undefined) return 'cash'
  return usable(props.initialMethod) ? props.initialMethod : ''
}

function defaults(expected: string): Payment[] {
  return defaultPayments(expected, single.value)
}

watch([() => props.expected, touched, () => props.resetKey], ([value, custom, key], old) => {
  if (old && key !== old[2]) {
    splitting.value = false
    if (!single.value) single.value = initial()
  }
  if (!custom) payments.value = defaults(value)
}, { immediate: true })

// 点好的方式不能用了（顾客没认出来，卡余额、挂账不出现），退回没点过的样子，免得按钮一个没选、钱却记在看不见的方式上。
watch(methods, (list) => {
  if (!single.value || list.some(m => m.value === single.value)) return
  single.value = initial()
  if (!touched.value) payments.value = defaults(props.expected)
})

function pickSingle(method: string) {
  single.value = method
  if (!touched.value) payments.value = defaults(props.expected)
}

// 收银台快捷键：Alt 加数字选第几种收款方式；有弹窗、菜单开着或正在提交时不动。
const altHeld = ref(false)

function onKeydown(event: KeyboardEvent) {
  altHeld.value = event.altKey && !event.ctrlKey && !event.metaKey
  if (!event.altKey || event.ctrlKey || event.metaKey || event.shiftKey || event.isComposing) return
  const method = /^Digit[1-9]$/.test(event.code) ? methods.value[Number(event.code.slice(5)) - 1] : undefined
  if (!method || !collapsed.value || props.submitting || cents(props.expected) <= 0) return
  if (document.querySelector('[role="dialog"][data-state="open"], [role="alertdialog"], [role="listbox"]')) return
  event.preventDefault()
  pickSingle(method.value)
}

// 松开 Alt、切到别的窗口都收起数字。
function releaseAlt(event: Event) {
  if (event.type === 'blur' || (event as KeyboardEvent).key === 'Alt') altHeld.value = false
}

onMounted(() => {
  if (!props.counter) return
  window.addEventListener('keydown', onKeydown)
  window.addEventListener('keyup', releaseAlt)
  window.addEventListener('blur', releaseAlt)
})
onBeforeUnmount(() => {
  window.removeEventListener('keydown', onKeydown)
  window.removeEventListener('keyup', releaseAlt)
  window.removeEventListener('blur', releaseAlt)
})

function split() {
  splitting.value = true
  if (single.value) return add()
  // 还没点过方式就分开付：两笔都等前台选，不替他填。
  touched.value = true
  payments.value = [{ method: '', amount: props.expected }, { method: '', amount: '0.00' }]
}

function change() {
  touched.value = true
}

function add() {
  touched.value = true
  // 新加的一行由 checkout module 决定（优先本次没用过的现金/银联/微信/支付宝，不自动选卡余额/挂账），金额填还差多少。
  payments.value = [...payments.value, nextSplitRow(payments.value, methods.value, props.expected)]
}

function pickRow(payment: Payment, method: string) {
  payment.method = method
  change()
}

let nextPaymentKey = 1
const paymentKeys = new WeakMap<object, number>()

function keyOf(payment: Payment) {
  const raw = toRaw(payment)
  let key = paymentKeys.get(raw)
  if (key === undefined) {
    key = nextPaymentKey++
    paymentKeys.set(raw, key)
  }
  return key
}

function remove(index: number) {
  touched.value = true
  // 删行由 checkout module 决定：分开付删到只剩一行时收回一排，按剩下那种方式收全额。
  const next = removeSplitRow(payments.value, index, props.expected, { counter: !!props.counter, splitting: splitting.value })
  payments.value = next.payments
  // 剩下那行还没点方式时 single 是空字符串，也要收起。
  if (next.single !== undefined) {
    splitting.value = false
    touched.value = false
    single.value = next.single
  }
}
</script>

<template>
  <div class="space-y-2" data-testid="sale-payments">
    <div v-if="!counter" class="flex items-baseline justify-between">
      <p class="text-base font-semibold">收款方式</p>
      <p class="text-meta text-muted tabular-nums">应收合计 {{ yuanFixed(expected) }}</p>
    </div>
    <div v-if="collapsed" data-testid="payment-single">
      <MethodPicker v-if="cents(expected) > 0" v-model="single" :items="methods" counter :numbered="altHeld" @pick="pickSingle" />
    </div>
    <template v-else>
      <div v-for="(payment, index) in payments" :key="keyOf(payment)" class="flex items-center gap-2" :class="!rowPicker && 'flex-wrap'" data-testid="payment-row">
        <USelect v-if="rowPicker" :model-value="payment.method || undefined" :items="methods" value-key="value" :aria-label="`第 ${index + 1} 笔收款方式`" placeholder="选择方式" :size="counter ? 'lg' : 'md'" class="w-32 shrink-0" @update:model-value="pickRow(payment, $event)" />
        <MethodPicker v-else v-model="payment.method" :items="methods" @pick="change" />
        <UInput v-model="payment.amount" aria-label="金额" inputmode="decimal" :size="counter ? 'lg' : 'md'" class="flex-1 tabular-nums" :class="rowPicker ? 'min-w-0' : 'min-w-32'" @update:model-value="change">
          <template #leading><span class="text-meta text-muted">¥</span></template>
        </UInput>
        <UButton v-if="!counter || payments.length > 1" color="neutral" variant="ghost" icon="i-lucide-x" aria-label="删除" @click="remove(index)" />
      </div>
      <UButton color="neutral" variant="ghost" size="sm" @click="add">添加收款方式</UButton>
    </template>
    <!-- 金额是预填的。这里只说录入情况，结账成功由收银台收到回执后提示。 -->
    <div class="flex items-center justify-between gap-2">
      <!-- 选好了方式、金额也对时，下面的结账按钮已经写明，这句只留给读屏。 -->
      <p role="status" class="text-meta tabular-nums" :class="collapsed && counter && !submitting && !unpicked && !paymentIssue && total ? 'sr-only' : paymentIssue && !unpicked ? 'text-ink-orange' : 'text-muted'" data-testid="payment-status">
        <template v-if="submitting">结账中…</template>
        <template v-else-if="unpicked">请选择收款方式</template>
        <template v-else-if="paymentIssue">{{ paymentIssue }}</template>
        <template v-else-if="!counter">已录入 {{ yuanFixed(money(total)) }}</template>
        <template v-else-if="!total">无需补款，待结账</template>
        <template v-else>{{ collapsed ? '待结账' : '金额已配齐，待结账' }}</template>
      </p>
      <UButton v-if="collapsed && cents(expected) > 0" color="neutral" variant="ghost" size="sm" class="ms-auto shrink-0" @click="split">拆分支付</UButton>
    </div>
  </div>
</template>
