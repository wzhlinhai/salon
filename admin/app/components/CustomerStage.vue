<script setup lang="ts">
import type { components } from '~/utils/api'
import type { CustomerGlance } from '~/composables/useCustomerGlance'
import type { DayOrders } from '~/composables/useDayOrders'
import { BLOCK_STATE_LABELS, type DayBlock } from '~/utils/colorDay'

// 一位客人的单子：上面是名字和要知道的事，中间改单收款（用收银台同一个「当前单」），待收和结账钉在底下。
// 从点开的那张照片展开，铺满侧栏和底栏之间：左边是做之前要知道的，右边改单收款，和收银页同一个付款栏。
// 手机上待收和结账钉在底下，电脑上就在付款方式下面。
const props = defineProps<{ block: DayBlock, from: DOMRect | null, staffName: string, now: number, orders: DayOrders, businessDate: string }>()
const emit = defineEmits<{ 'close': [], 'changed': [], 'checked-out': [checkoutId: string | null | undefined] }>()
type Order = components['schemas']['Order']

const { can } = useMe()
const phone = usePhone()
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

const time = computed(() => {
  const start = storeTime(props.block.startsAt)
  return props.block.state === 'done' ? `${start} 开始` : `${start} 到 ${storeTime(props.block.endsAt)}`
})
const progress = computed(() => {
  const minutes = Math.floor((props.now - Date.parse(props.block.endsAt)) / 60_000)
  if (props.block.state === 'serving') return minutes < 0 ? `剩余 ${-minutes} 分钟` : minutes ? `超时 ${minutes} 分钟` : '已到时'
  if (props.block.state === 'late') return `${lateCustomerText(Math.floor((props.now - Date.parse(props.block.startsAt)) / 60_000))}，请致电确认`
  return BLOCK_STATE_LABELS[props.block.state]
})

const urgent = computed(() => props.block.state === 'late' || (props.block.state === 'serving' && Date.parse(props.block.endsAt) < props.now))

// 到店开单：和预约详情同一个条件（已确认、没挂单、认得是谁、能开单）。
const canArrive = computed(() => (props.block.state === 'waiting' || props.block.state === 'late') && !!props.block.customerId && can('order.create') && can('customer.view'))

const chemical = computed(() => props.block.state !== 'done' && props.block.segments.some(part => part.kind === 'dye' || part.kind === 'perm'))

// 做之前要知道的：上次的配方、卡里还有多少。顺带看一眼，取不到写明没读到。
const { load: loadGlance } = useCustomerGlance()
const glance = ref<CustomerGlance | null>(null)
const glanceFailed = ref(false)
const guard = useRequestGuard()

async function readGlance() {
  const id = props.block.customerId
  const current = guard.next()
  glance.value = null
  glanceFailed.value = false
  if (!id || !can('customer.view')) return
  const data = await loadGlance(id).catch(() => null)
  if (!current()) return
  glance.value = data
  // 没读到要说出来：不然看着像这位没有过敏记录。
  glanceFailed.value = !data
}

watch(() => props.block.customerId, readGlance, { immediate: true })
// 收款时左边留一栏顾客资料；散客、没有权限看顾客的，整块给改单收款。
const aside = computed(() => collecting.value && !!props.block.customerId && can('customer.view'))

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
    root.value?.animate([{ clipPath: clipOf(props.from) }, { clipPath: 'inset(0)' }], { duration: 250, easing: 'cubic-bezier(0.05, 0.7, 0.1, 1)' })
  }
  closeButton.value?.focus({ preventScroll: true })
})

let closing = false

// 从当前画面往回收，展开到一半也不会先跳到全开；Esc 不等动画。
async function close(instant = false) {
  // 正在提交结账：等结果回来，别让人以为没收成。
  if (busy.value) return
  if (!instant && root.value && props.from && !calm()) {
    if (closing) return
    closing = true
    const now = getComputedStyle(root.value).clipPath
    await root.value.animate([{ clipPath: now === 'none' ? 'inset(0)' : now }, { clipPath: clipOf(props.from) }], { duration: 200, easing: 'cubic-bezier(0.23, 1, 0.32, 1)', fill: 'forwards' }).finished
  }
  emit('close')
}

function onKeydown(event: KeyboardEvent) {
  if (event.key !== 'Escape' || event.defaultPrevented || event.isComposing) return
  // 上面还开着弹窗、菜单时，Esc 先关它们。
  if ([...document.querySelectorAll('[role="dialog"], [role="alertdialog"], [role="menu"], [role="listbox"]')].some(el => el !== root.value)) return
  void close(true)
}

// 侧栏还露着，键盘别走到底下去（app.vue 看这个）。
const covered = useState('stage-open', () => false)
onMounted(() => {
  covered.value = true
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
  <section ref="root" role="dialog" :aria-label="block.title" data-testid="customer-stage" class="fixed top-0 right-0 bottom-(--dock) left-(--side) z-30 flex min-w-0 flex-col bg-page">
    <div class="min-h-0 flex-1 overflow-y-auto px-(--gutter) pt-5 pb-10 sm:pt-6">
      <button ref="closeButton" type="button" class="back-link tap-area" data-testid="stage-close" :disabled="busy" @click="close()">
        <UIcon name="i-lucide-chevron-left" class="size-4" aria-hidden="true" />今天
      </button>
      <!-- 还没开单时下面只有一栏资料，按钮跟着这一栏的宽，不甩到最右边。 -->
      <header class="flex flex-wrap items-end gap-x-6 gap-y-3" :class="!collecting && 'max-w-192'">
        <div class="min-w-0">
          <h1 class="truncate text-name font-semibold" :title="block.title">{{ block.title }}</h1>
          <p class="mt-1 text-base text-muted tabular-nums">{{ time }}，<span :class="urgent ? 'text-error' : 'text-default'">{{ progress }}</span></p>
          <SafetyNote :labels="glance?.customer.active_safety_labels" :chemical="chemical" class="mt-3" />
          <LoadError v-if="glanceFailed" title="顾客资料加载失败" hint="过敏等安全提醒未显示" class="mt-2" data-testid="glance-error" @retry="readGlance" />
          <LoadError v-if="glance?.missing.length" :title="`${glance.missing.join('、')}加载失败`" class="mt-2" data-testid="glance-partial" @retry="readGlance" />
        </div>
        <div class="ms-auto flex flex-wrap items-center gap-2">
          <UButton v-if="block.appointmentId && block.state !== 'done' && block.state !== 'serving'" color="neutral" variant="ghost" :to="{ path: '/bookings', query: { appointment: block.appointmentId } }">改约、取消</UButton>
          <UButton v-if="block.customerId && can('customer.view') && glance?.customer" color="neutral" variant="ghost" :to="`/customers/${block.customerId}`">顾客档案</UButton>
          <UButton v-if="block.state === 'done' && can('order.create')" color="neutral" variant="ghost" to="/cashier">查看单据</UButton>
          <UButton v-if="canArrive" :to="{ path: '/cashier', query: { open: 'appointment', appointment: block.appointmentId } }" data-testid="stage-arrive">到店开单</UButton>
        </div>
      </header>

      <div class="mt-8 grid items-start gap-x-18 gap-y-10 max-xl:gap-x-10" :class="aside && 'xl:grid-cols-[15rem_minmax(0,1fr)] xl:gap-x-12'">
        <dl v-if="!collecting || aside" class="grid text-base" :class="collecting ? 'stacked' : 'max-w-192'">
          <!-- 收款时项目和员工在右边的单子上改，这里不重复。 -->
          <template v-if="!collecting">
            <div class="fact"><dt>项目</dt><dd>{{ block.items.join('、') || '暂无项目' }}</dd></div>
            <div class="fact"><dt>员工</dt><dd>{{ staffName }}</dd></div>
          </template>
          <div v-if="block.amount && !collecting" class="fact"><dt>{{ block.state === 'done' ? '实收' : '应收' }}</dt><dd class="tabular-nums" data-testid="stage-amount">{{ yuan(block.amount) }}</dd></div>
          <div v-if="glance && (glance.balance || glance.counts)" class="fact"><dt>卡余额</dt><dd class="tabular-nums">{{ [glance.balance && yuan(money(glance.balance)), glance.counts && `次卡 ${glance.counts} 次`].filter(Boolean).join('，') }}</dd></div>
          <div v-if="glance && !glance.missing.includes('到店记录')" class="fact"><dt>上次到店</dt><dd>{{ glance.last ? [dayLabel(glance.last.date), glance.last.staff, glance.last.items].filter(Boolean).join('，') : '新客' }}</dd></div>
          <div v-if="glance?.formula" class="fact"><dt>上次配方</dt><dd class="text-pretty">{{ glance.formula.formula }}<small class="block text-meta text-dimmed">{{ dayLabel(glance.formula.date) }} {{ glance.formula.item }}</small></dd></div>
          <div v-if="glance?.customer.preferences" class="fact"><dt>偏好</dt><dd class="said">{{ glance.customer.preferences }}</dd></div>
        </dl>

        <CashierOrderPanel
          v-if="collecting"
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
    </div>
    <div v-if="collecting && phone" id="stage-action" class="flex shrink-0 flex-wrap items-center gap-x-3 border-t border-line px-(--gutter) py-2 empty:hidden" />
  </section>
</template>

<style scoped>
.fact { display: grid; grid-template-columns: 76px minmax(0, 1fr); gap: 16px; padding: 12px 0; border-bottom: 1px solid var(--color-line); }
.fact:last-child { border: 0; }
.stacked .fact { grid-template-columns: minmax(0, 1fr); gap: 2px; border-top: 0; }
.stacked .fact:first-child { padding-top: 0; }
.stacked dt { font-size: 13px; }
.fact dt { color: var(--ui-text-dimmed); }
</style>
