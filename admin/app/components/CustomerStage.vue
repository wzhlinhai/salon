<script setup lang="ts">
import type { components } from '~/utils/api'
import type { CustomerGlance } from '~/composables/useCustomerGlance'
import type { DayOrders } from '~/composables/useDayOrders'
import { BLOCK_STATE_LABELS, type DayBlock } from '~/utils/colorDay'

// 一位客人的单子：上面是名字和要知道的事，中间改单收款（用收银台同一个「当前单」），待收和结账钉在底下。
// 屏幕够宽时停在台面右边（docked），台面照样能点别的客人；窄屏从色块展开，铺满顶条到底栏之间。
const props = defineProps<{ block: DayBlock, from: DOMRect | null, docked: boolean, staffName: string, now: number, orders: DayOrders, businessDate: string }>()
const emit = defineEmits<{ 'close': [], 'changed': [], 'checked-out': [checkoutId: string | null | undefined] }>()
type Order = components['schemas']['Order']

const { can } = useMe()
const root = useTemplateRef<HTMLElement>('root')
const closeButton = useTemplateRef<HTMLButtonElement>('closeButton')
const panel = useTemplateRef('panel')
const orderId = ref('')
// 正在提交结账：页面这时不让换到别的客人。
const busy = defineModel<boolean>('busy', { default: false })

const order = computed<Order | undefined>(() => [...props.orders.open.value, ...props.orders.settled.value].find(row => row.id === props.block.orderId))
const collecting = computed(() => props.block.state === 'serving' && order.value?.status === 'open')
const activeItems = computed(() => props.orders.items.value.filter(item => item.active))
const staffItems = computed(() => props.orders.staff.list.value.map(person => ({ label: person.name, value: person.id })))

// 项目多、带团购券的单子在大屏上加宽，项目和收款分两栏，不用上下翻（小屏加宽会把台面挤没，照旧上下翻，结账总在底下）；加宽后不缩回去，免得改到一半版面跳。
const roomy = ref(false)
watch(() => collecting.value && !!order.value && (order.value.items.length > 3 || order.value.groupbuy.length > 0), (many) => {
  if (many) roomy.value = true
}, { immediate: true })

const time = computed(() => {
  const start = storeTime(props.block.startsAt)
  return props.block.state === 'done' ? `${start} 开始` : `${start} 到 ${storeTime(props.block.endsAt)}`
})
const progress = computed(() => {
  const minutes = Math.floor((props.now - Date.parse(props.block.endsAt)) / 60_000)
  if (props.block.state === 'serving') return minutes < 0 ? `剩余 ${-minutes} 分钟` : minutes ? `超时 ${minutes} 分钟` : '已到时'
  if (props.block.state === 'late') return `迟到 ${Math.floor((props.now - Date.parse(props.block.startsAt)) / 60_000)} 分钟，请致电确认`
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
  if (props.from && !props.docked && !calm()) {
    root.value?.animate([{ clipPath: clipOf(props.from) }, { clipPath: 'inset(0)' }], { duration: 420, easing: 'cubic-bezier(0.05, 0.7, 0.1, 1)' })
  }
  closeButton.value?.focus({ preventScroll: true })
})

async function close() {
  // 正在提交结账：等结果回来，别让人以为没收成。
  if (busy.value) return
  if (props.from && !props.docked && !calm()) {
    await root.value?.animate([{ clipPath: 'inset(0)' }, { clipPath: clipOf(props.from) }], { duration: 240, easing: 'cubic-bezier(0.3, 0, 0.8, 0.15)', fill: 'forwards' }).finished
  }
  emit('close')
}

function onKeydown(event: KeyboardEvent) {
  if (event.key !== 'Escape' || event.defaultPrevented || event.isComposing) return
  // 停在右边时别处也能打字：只有焦点在单子或台面上，Esc 才是放回去。
  const target = event.target as HTMLElement
  if (props.docked && target !== document.body && !target.closest('[data-testid="customer-stage"], [data-testid="day-canvas"]')) return
  // 上面还开着弹窗、菜单时，Esc 先关它们。
  if ([...document.querySelectorAll('[role="dialog"], [role="alertdialog"], [role="menu"], [role="listbox"]')].some(el => el !== root.value)) return
  void close()
}

// 铺满时顶条被盖住了，键盘也别走到底下去（app.vue 看这个）。
const covered = useState('stage-open', () => false)
watch(() => props.docked, (docked) => {
  covered.value = !docked
}, { immediate: true })
onMounted(() => {
  window.addEventListener('keydown', onKeydown)
})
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
  <section
    ref="root"
    :role="docked ? 'region' : 'dialog'"
    :aria-label="block.title"
    data-testid="customer-stage"
    class="flex min-w-0 flex-col bg-page"
    :class="docked ? [roomy ? 'w-90 xl:w-[min(51.25rem,60vw)]' : 'w-90 xl:w-104', 'h-full shrink-0'] : 'fixed inset-x-0 top-0 bottom-16 z-30 sm:bottom-20'"
  >
    <header class="flex shrink-0 items-start gap-2 py-3 ps-4 pe-2 text-ink sm:ps-6 sm:pe-4" :style="{ background: `color-mix(in srgb, var(--color-${block.kind}) 45%, var(--color-page))` }">
      <div class="min-w-0 flex-1">
        <h1 class="mb-1 truncate text-title" :title="block.title">{{ block.title }}</h1>
        <p class="text-sm text-pretty"><span class="font-semibold">{{ block.items.join('、') || '暂无项目' }}</span>，{{ staffName }}</p>
        <p class="text-sm tabular-nums">{{ time }}，<span class="font-semibold">{{ progress }}</span></p>
      </div>
      <button ref="closeButton" type="button" class="flex min-h-9 shrink-0 items-center gap-2 rounded-md px-2 text-sm font-semibold hover:bg-hover pointer-coarse:min-h-11" data-testid="stage-close" :disabled="busy" @click="close">
        <UIcon name="i-lucide-x" class="size-4" aria-hidden="true" />放回今天
      </button>
    </header>

    <div class="flex min-h-0 flex-1 flex-col gap-5 overflow-y-auto px-4 py-4 sm:px-6">
      <dl v-if="glance && (glance.formula || glance.balance || glance.counts || glance.last)" class="grid gap-x-6 gap-y-2 text-sm" :class="roomy && 'xl:grid-cols-2'">
        <div v-if="glance.formula" :class="roomy && 'xl:col-span-2'">
          <dt class="font-semibold">{{ monthDay(glance.formula.date) }} {{ glance.formula.item }}的配方</dt>
          <dd class="text-pretty">{{ glance.formula.formula }}</dd>
        </div>
        <div v-if="glance.last" class="flex gap-3">
          <dt class="shrink-0 text-muted">上次到店</dt>
          <dd>{{ monthDay(glance.last.date) }}，{{ [glance.last.staff, glance.last.items].filter(Boolean).join('做') }}</dd>
        </div>
        <div v-if="glance.balance || glance.counts" class="flex gap-3">
          <dt class="shrink-0 text-muted">卡里</dt>
          <dd class="font-semibold tabular-nums">{{ [glance.balance && yuan(money(glance.balance)), glance.counts && `${glance.counts} 次`].filter(Boolean).join('，') }}</dd>
        </div>
      </dl>

      <p v-if="block.amount && !(collecting && can('order.create'))" class="font-display text-amount font-thin tabular-nums" data-testid="stage-amount">{{ yuan(block.amount) }}</p>
      <div class="flex flex-wrap items-center gap-x-6 gap-y-2 empty:hidden">
        <UButton v-if="canArrive" size="lg" :to="{ path: '/cashier', query: { open: 'appointment', appointment: block.appointmentId } }" data-testid="stage-arrive">到店，开单</UButton>
        <NuxtLink v-if="block.appointmentId && block.state !== 'done' && block.state !== 'serving'" :to="{ path: '/bookings', query: { appointment: block.appointmentId } }" class="flex min-h-9 items-center text-sm font-semibold underline underline-offset-4">改约、取消</NuxtLink>
        <NuxtLink v-if="block.customerId && can('customer.view') && glance?.customer" :to="`/customers/${block.customerId}`" class="flex min-h-9 items-center text-sm font-semibold underline underline-offset-4">看档案</NuxtLink>
        <NuxtLink v-if="block.state === 'done' && can('order.create')" to="/orders" class="flex min-h-9 items-center text-sm font-semibold underline underline-offset-4">去单据里看</NuxtLink>
      </div>

      <CashierOrderPanel
        v-if="collecting"
        ref="panel"
        v-model:order-id="orderId"
        v-model:busy="busy"
        named
        pay-bar="#stage-action"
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
    <div v-if="collecting" id="stage-action" class="flex shrink-0 flex-wrap items-center gap-x-3 border-t border-default px-4 py-2 empty:hidden sm:px-6" />
  </section>
</template>
