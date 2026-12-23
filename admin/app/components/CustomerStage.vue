<script setup lang="ts">
import type { components } from '~/utils/api'
import type { CustomerGlance } from '~/composables/useCustomerGlance'
import type { DayOrders } from '~/composables/useDayOrders'
import { BLOCK_STATE_LABELS, type DayBlock } from '~/utils/colorDay'

// 一位客人：从「今天」的色块展开，铺满顶条到底栏之间。左边是颜色和名字，右边白纸上收款（用收银台同一个「当前单」）。
// 底栏留着，随时能去别处。
const props = defineProps<{ block: DayBlock, from: DOMRect | null, staffName: string, now: number, orders: DayOrders, businessDate: string }>()
const emit = defineEmits<{ 'close': [], 'changed': [], 'checked-out': [checkoutId: string | null | undefined] }>()
type Order = components['schemas']['Order']

const { can } = useMe()
const root = useTemplateRef<HTMLElement>('root')
const closeButton = useTemplateRef<HTMLButtonElement>('closeButton')
const panel = useTemplateRef('panel')
const orderId = ref('')
const busy = ref(false)

const order = computed<Order | undefined>(() => [...props.orders.open.value, ...props.orders.settled.value].find(row => row.id === props.block.orderId))
const collecting = computed(() => props.block.state === 'serving' && order.value?.status === 'open')
const activeItems = computed(() => props.orders.items.value.filter(item => item.active))
const staffItems = computed(() => props.orders.staff.list.value.map(person => ({ label: person.name, value: person.id })))

const small = useMediaQuery('(width < 64rem)')
// 名字越长字越小，一行放得下；最大那档给两三个字的名字。
const nameSize = computed(() => {
  const length = Math.max(2, [...props.block.title].reduce((sum, char) => sum + (/[ -~]/.test(char) ? 0.6 : 1), 0))
  return collecting.value ? `clamp(3rem, min(${small.value ? 76 / length : 40 / length}vw, 20vh), 11rem)` : `clamp(3rem, min(${76 / length}vw, 24vh), 13rem)`
})

const time = computed(() => {
  const start = storeTime(props.block.startsAt)
  return props.block.state === 'done' ? `${start} 开始` : `${start} 到 ${storeTime(props.block.endsAt)}`
})
const progress = computed(() => {
  const minutes = Math.floor((props.now - Date.parse(props.block.endsAt)) / 60_000)
  if (props.block.state === 'serving') return minutes < 0 ? `还要 ${-minutes} 分钟` : minutes ? `超了 ${minutes} 分钟` : '时间到了'
  if (props.block.state === 'late') return `晚了 ${Math.floor((props.now - Date.parse(props.block.startsAt)) / 60_000)} 分钟，打个电话`
  return BLOCK_STATE_LABELS[props.block.state]
})

// 到店开单：和预约详情同一个条件（已确认、没挂单、认得是谁、能开单）。
const canArrive = computed(() => (props.block.state === 'waiting' || props.block.state === 'late') && !!props.block.customerId && can('order.create') && can('customer.view'))

// 做之前要知道的：上次的配方、卡里还有多少。顺带看一眼，取不到就不写。
const { load: loadGlance } = useCustomerGlance()
const glance = ref<CustomerGlance | null>(null)
const guard = useRequestGuard()
watch(() => props.block.customerId, async (id) => {
  const current = guard.next()
  glance.value = null
  if (!id) return
  const data = await loadGlance(id).catch(() => null)
  if (current()) glance.value = data
}, { immediate: true })

// 单读到了才选；换单、重新打开都从头选一次。
watch([() => order.value?.id, collecting, panel], () => {
  if (collecting.value && panel.value && order.value && orderId.value !== order.value.id) void panel.value.select(order.value)
}, { flush: 'post' })

const calm = () => window.matchMedia('(prefers-reduced-motion: reduce)').matches

function clipOf(rect: DOMRect) {
  const own = root.value!.getBoundingClientRect()
  const inset = [rect.top - own.top, own.right - rect.right, own.bottom - rect.bottom, rect.left - own.left].map(value => `${Math.max(0, Math.round(value))}px`)
  return `inset(${inset.join(' ')})`
}

onMounted(() => {
  if (props.from && !calm()) {
    root.value?.animate([{ clipPath: clipOf(props.from) }, { clipPath: 'inset(0)' }], { duration: 420, easing: 'cubic-bezier(0.05, 0.7, 0.1, 1)' })
  }
  closeButton.value?.focus({ preventScroll: true })
})

async function close() {
  // 正在提交结账：等结果回来，别让人以为没收成。
  if (busy.value) return
  if (props.from && !calm()) {
    await root.value?.animate([{ clipPath: 'inset(0)' }, { clipPath: clipOf(props.from) }], { duration: 240, easing: 'cubic-bezier(0.3, 0, 0.8, 0.15)', fill: 'forwards' }).finished
  }
  emit('close')
}

function onKeydown(event: KeyboardEvent) {
  if (event.key !== 'Escape' || event.defaultPrevented || event.isComposing) return
  // 上面还开着弹窗、菜单时，Esc 先关它们。
  if ([...document.querySelectorAll('[role="dialog"], [role="alertdialog"], [role="menu"], [role="listbox"]')].some(el => el !== root.value)) return
  void close()
}

// 顶条被盖住了，键盘也别走到底下去（app.vue 看这个）。
const covered = useState('stage-open', () => false)
onMounted(() => {
  covered.value = true
  window.addEventListener('keydown', onKeydown)
})
const phone = usePhone()
onBeforeUnmount(() => {
  covered.value = false
  window.removeEventListener('keydown', onKeydown)
})

onDataChanged(['orders'], () => void panel.value?.refreshIfChanged())
usePageContext(() => ({
  page: '今天',
  ...(props.block.orderId ? { kind: 'order' as const, id: props.block.orderId } : props.block.appointmentId ? { kind: 'appointment' as const, id: props.block.appointmentId } : {})
}))
</script>

<template>
  <div
    ref="root"
    role="dialog"
    :aria-label="block.title"
    data-testid="customer-stage"
    class="fixed inset-x-0 top-0 bottom-16 z-30 flex flex-col overflow-y-auto sm:bottom-20 lg:flex-row lg:overflow-hidden"
    :style="{ background: `color-mix(in srgb, var(--color-${block.kind}) 45%, var(--color-page))` }"
  >
    <div class="flex min-w-0 flex-1 flex-col gap-6 p-4 sm:p-8 lg:overflow-y-auto">
      <button ref="closeButton" type="button" class="-ms-2 flex min-h-8 items-center gap-2 self-start rounded-md px-2 text-sm font-semibold hover:underline" data-testid="stage-close" :disabled="busy" @click="close">
        <UIcon name="i-lucide-arrow-left" class="size-4" aria-hidden="true" />放回今天
      </button>
      <h1 class="name font-display font-thin" :style="{ fontSize: nameSize }">{{ block.title }}</h1>
      <div class="space-y-1 text-lead">
        <p class="font-display font-extrabold">{{ block.items.join('、') || '还没加项目' }}</p>
        <p class="tabular-nums">{{ staffName }}，{{ time }}</p>
        <p class="font-semibold tabular-nums">{{ progress }}</p>
      </div>

      <dl v-if="glance && (glance.formula || glance.balance || glance.counts || glance.last)" class="grid max-w-xl gap-x-8 gap-y-3 border-t border-accented pt-4 text-sm sm:grid-cols-2">
        <div v-if="glance.formula" class="sm:col-span-2">
          <dt class="font-semibold">{{ monthDay(glance.formula.date) }} {{ glance.formula.item }}的配方</dt>
          <dd class="text-pretty">{{ glance.formula.formula }}</dd>
        </div>
        <div v-if="glance.last">
          <dt class="font-semibold">上次来</dt>
          <dd>{{ monthDay(glance.last.date) }}，{{ [glance.last.staff, glance.last.items].filter(Boolean).join('做') }}</dd>
        </div>
        <div v-if="glance.balance || glance.counts">
          <dt class="font-semibold">卡里</dt>
          <dd class="tabular-nums">{{ [glance.balance && yuan(money(glance.balance)), glance.counts && `${glance.counts} 次`].filter(Boolean).join('，') }}</dd>
        </div>
      </dl>

      <div class="mt-auto flex flex-wrap items-end gap-x-6 gap-y-3">
        <p v-if="block.amount && !(collecting && can('order.create'))" class="me-auto font-display text-amount font-thin tabular-nums" data-testid="stage-amount">{{ yuan(block.amount) }}</p>
        <UButton v-if="canArrive" size="lg" :to="{ path: '/cashier', query: { open: 'appointment', appointment: block.appointmentId } }" data-testid="stage-arrive">到店，开单</UButton>
        <NuxtLink v-if="block.appointmentId && block.state !== 'done' && block.state !== 'serving'" :to="{ path: '/bookings', query: { appointment: block.appointmentId } }" class="flex min-h-10 items-center text-sm font-semibold underline underline-offset-4">改约、取消</NuxtLink>
        <NuxtLink v-if="block.customerId && can('customer.view') && glance?.customer" :to="`/customers/${block.customerId}`" class="flex min-h-10 items-center text-sm font-semibold underline underline-offset-4">看档案</NuxtLink>
        <NuxtLink v-if="block.state === 'done' && can('order.create')" to="/orders" class="flex min-h-10 items-center text-sm font-semibold underline underline-offset-4">去单据里看</NuxtLink>
      </div>
    </div>

    <div v-if="collecting" class="bg-page p-4 sm:p-8 lg:w-1/2 lg:max-w-3xl lg:min-w-0 lg:overflow-y-auto" data-testid="stage-receipt">
      <CashierOrderPanel
        ref="panel"
        v-model:order-id="orderId"
        v-model:busy="busy"
        named
        :pay-bar="phone ? '#stage-action' : undefined"
        :open-orders="orders.open.value"
        :items="activeItems"
        :staff-items="staffItems"
        :business-date="businessDate"
        :identified-customers="orders.identified.value"
        :customer-name="orders.customerName"
        :staff-name="id => orders.staff.name(id)"
        :resolve-names="orders.resolveNames"
        @changed="emit('changed')"
        @checked-out="id => emit('checked-out', id)"
      />
    </div>
    <div v-if="collecting" id="stage-action" class="sticky bottom-0 z-10 flex shrink-0 items-center gap-3 bg-page px-4 py-2 empty:hidden sm:hidden" />
  </div>
</template>

<style scoped>
.name {
  line-height: 1.05;
  letter-spacing: -0.045em;
  text-wrap: balance;
  overflow-wrap: anywhere;
}
</style>
