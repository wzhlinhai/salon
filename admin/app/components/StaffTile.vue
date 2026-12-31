<script setup lang="ts">
import type { CustomerGlance } from '~/composables/useCustomerGlance'
import type { components } from '~/utils/api'
import { BLOCK_STATE_LABELS, type DayBlock } from '~/utils/colorDay'
import { NO_BOOKING, type WallPerson } from '~/utils/floorWall'

// 照片墙上的一位员工：点开后照片不动，说明在原位展开，正好占满旁边一张照片的位置；最右边的往左展。
// 单据、预约下面接着轮牌操作（StaffTurn）；手上没人的先列开单、新建预约，都带上这位。
// small：全店都空着时收成一枚小头像，「空闲」写在上面的标题里，只有约了人的写几点。
const props = defineProps<{ person: WallPerson, me?: boolean, clash?: string, queues: components['schemas']['FloorQueue'][], orders: DayOrders, small?: boolean }>()
const emit = defineEmits<{ pick: [block: DayBlock, el: HTMLElement], turned: [] }>()

const root = useTemplateRef<HTMLElement>('root')
const photo = useTemplateRef<HTMLElement>('photo')
const open = ref(false)
const flip = ref(false)

const { load } = useCustomerGlance()
const glance = ref<CustomerGlance | null>(null)
const { can } = useMe()
const guard = useRequestGuard()

function away(event: Event) {
  if (open.value && !root.value?.contains(event.target as Node)) open.value = false
}

onMounted(() => document.addEventListener('pointerdown', away))
onBeforeUnmount(() => document.removeEventListener('pointerdown', away))

async function toggle() {
  if (open.value) {
    open.value = false
    return
  }
  const own = root.value!.getBoundingClientRect()
  const wall = root.value!.parentElement!.getBoundingClientRect()
  const span = Number(getComputedStyle(root.value!).getPropertyValue('--n')) || 2
  flip.value = own.left + own.width * span > wall.right
  open.value = true
}

// 展开时才去取配方和卡余额；人换了就重取。没读到的写明，不能看着像没有过敏、没有余额。
const glanceFailed = ref(false)
const unread = computed(() => glanceFailed.value ? '过敏、卡余额等顾客资料' : glance.value?.missing.join('、') ?? '')
watch([open, () => props.person.current?.customerId], async ([shown, id]) => {
  const current = guard.next()
  glanceFailed.value = false
  if (!shown || !id) {
    glance.value = null
    return
  }
  const data = await load(id).catch(() => null)
  if (!current()) return
  glance.value = data
  glanceFailed.value = !data && can('customer.view')
})

function pick(block: DayBlock) {
  open.value = false
  emit('pick', block, photo.value!)
}

// 不在岗、在休息的不替他接人。
const free = computed(() => !props.person.current && !props.person.off)
const canOpen = computed(() => free.value && can('order.create'))
const canBook = computed(() => free.value && can('booking.manage'))

const turns = computed(() => props.queues.filter(queue => queue.entries.some(turn => turn.staff_id === props.person.id)))

async function turned() {
  open.value = false
  emit('turned')
  await nextTick()
  root.value?.querySelector<HTMLElement>('button')?.focus({ preventScroll: true })
}

function onKeydown(event: KeyboardEvent) {
  if (!open.value) return
  const buttons = [...root.value!.querySelectorAll<HTMLElement>('button, a')]
  if (event.key === 'Escape') {
    event.preventDefault()
    event.stopPropagation()
    open.value = false
    buttons[0]?.focus({ preventScroll: true })
    return
  }
  if (event.key !== 'ArrowDown' && event.key !== 'ArrowUp') return
  event.preventDefault()
  const at = buttons.indexOf(document.activeElement as HTMLElement)
  buttons[Math.min(buttons.length - 1, Math.max(0, at + (event.key === 'ArrowDown' ? 1 : -1)))]?.focus({ preventScroll: true })
}

function leave(event: FocusEvent) {
  if (event.relatedTarget && !root.value?.contains(event.relatedTarget as Node)) open.value = false
}

// 还剩几分钟的拆开排，数字当主角；要马上处理的（红底小签）和其他状态照原样写。
const left = computed(() => props.person.hot ? null : /^剩 (\d+) 分$/.exec(props.person.cover)?.[1] ?? null)
const next = computed(() => props.person.cover.startsWith('轮到'))

const span = (block: DayBlock) => `${storeTime(block.startsAt)} 到 ${storeTime(block.endsAt)}`
</script>

<template>
  <li ref="root" class="tile relative min-w-0" :class="{ flip, small }" data-testid="floor-row" :data-staff="person.id" @keydown="onKeydown" @focusout="leave">
    <button type="button" class="block w-full min-w-0 text-start" :class="open && 'relative z-31'" :aria-expanded="open" @click="toggle">
      <span ref="photo" class="photo relative mb-2.5 block aspect-4/5 overflow-hidden rounded-photo" :class="[person.progress !== undefined && 'bg-fill', next && 'next']">
        <!-- 正在做的：底色按服务进度从下往上涨，和预约表同一种蓝，不看字也知道谁快好了。 -->
        <i v-if="person.progress !== undefined" class="progress absolute inset-x-0 bottom-0 transition-[height] duration-500 motion-reduce:transition-none" :style="{ height: `${person.progress * 100}%` }" data-testid="tile-progress" aria-hidden="true" />
        <StaffFace :name="person.name" class="face relative size-full" :class="[person.progress !== undefined ? 'bg-transparent! text-ink-soft!' : open && 'bg-page', person.off && 'opacity-60']" />
        <b class="cover absolute bottom-2 left-2 rounded-md whitespace-nowrap tabular-nums max-sm:left-1.5 max-[22rem]:left-1" :class="person.hot ? 'bg-error px-2 py-0.5 text-base font-semibold text-white max-xl:text-sm max-sm:px-1.5 max-[22rem]:px-1 max-[22rem]:text-meta' : next ? 'px-1 text-figure font-semibold' : left ? 'px-1 font-semibold' : 'px-1 text-sm font-medium text-muted'"><template v-if="left"><small class="block text-meta font-medium">剩</small> <span class="minutes">{{ left }}</span> <small class="text-meta font-medium">分</small></template><template v-else>{{ person.cover }}</template></b>
      </span>
      <span class="flex items-baseline gap-2">
        <strong class="min-w-0 truncate text-base font-medium max-xl:text-sm" :title="person.name">{{ person.name }}<template v-if="me">（我）</template></strong>
        <!-- 手上有事也可能轮到：和照片上的状态分开写。 -->
        <span v-if="person.turn" class="shrink-0 text-meta font-medium" data-testid="tile-turn">{{ me ? '轮到你' : '轮到' }}</span>
      </span>
      <!-- 照片上已经有状态：没有约就不写，要管的只红照片上那一处。 -->
      <span v-if="clash || person.line !== NO_BOOKING" class="line text-meta tabular-nums" :class="[open ? 'block truncate' : 'line-clamp-2 text-balance break-keep', small && !person.next && 'spare', person.hot ? 'text-default' : 'text-dimmed']">{{ clash ? '将延迟，' : '' }}{{ person.line }}</span>
    </button>

    <FoldBox over>
      <div v-if="open" class="pane absolute z-30 grid rounded-sheet bg-fill p-2 text-meta text-muted tabular-nums shadow-lift" role="group" :aria-label="person.name">
        <div class="info min-w-0 pt-1 pe-1">
          <template v-if="person.current">
            <p class="text-base leading-snug font-semibold text-default">{{ person.current.title }}</p>
            <p v-if="person.current.items.length" class="mt-1">{{ person.current.items.join('、') }}</p>
            <p>{{ span(person.current) }}</p>
            <SafetyNote :labels="glance?.customer.active_safety_labels" class="mt-2" />
            <p v-if="glance?.balance" class="mt-2">卡余额<br>{{ yuan(money(glance.balance)) }}</p>
            <p v-if="glance?.counts" class="mt-2">次卡剩 {{ glance.counts }} 次</p>
            <p v-if="unread" class="mt-2 text-error">{{ unread }}加载失败</p>
          </template>
          <template v-else>
            <p class="text-base leading-snug font-semibold text-default">{{ person.cover }}</p>
            <p class="mt-1">{{ person.line }}</p>
          </template>
        </div>
        <p v-if="glance?.formula" class="col-span-full pb-2">{{ dayLabel(glance.formula.date) }} {{ glance.formula.item }}配方<br>{{ glance.formula.formula }}</p>
        <p v-if="clash" class="col-span-full pb-2 text-default" data-testid="clash">{{ clash }}</p>
        <div class="acts col-span-full grid">
          <NuxtLink v-if="canOpen" :to="{ path: '/cashier', query: { open: 'walkin', staff: person.id } }" class="act" data-testid="tile-open-order">开单<UIcon name="i-lucide-chevron-right" class="size-4 shrink-0 text-dimmed" aria-hidden="true" /></NuxtLink>
          <NuxtLink v-if="canBook" :to="{ path: '/bookings', query: { open: 'new', staff: person.id } }" class="act" data-testid="tile-book">新建预约<UIcon name="i-lucide-chevron-right" class="size-4 shrink-0 text-dimmed" aria-hidden="true" /></NuxtLink>
          <button v-if="person.current" type="button" class="act" @click="pick(person.current)">{{ person.current.orderId ? '查看单据' : '查看预约' }}<UIcon name="i-lucide-chevron-right" class="size-4 shrink-0 text-dimmed" aria-hidden="true" /></button>
          <button v-for="block in person.others" :key="block.key" type="button" class="act" @click="pick(block)">
            <span class="min-w-0"><span class="block truncate">{{ BLOCK_STATE_LABELS[block.state] }} {{ block.title }}</span><small class="block truncate text-xs text-muted">{{ block.items.join('、') }}</small></span>
            <UIcon name="i-lucide-chevron-right" class="size-4 shrink-0 text-dimmed" aria-hidden="true" />
          </button>
          <button v-if="person.next" type="button" class="act" @click="pick(person.next)">
            <span class="min-w-0"><span class="block truncate">下一位 {{ storeTime(person.next.startsAt) }} {{ person.next.title }}</span><small class="block truncate text-xs text-muted">{{ person.next.items.join('、') }}{{ person.next.state === 'pending' ? '，待确认' : '' }}</small></span>
            <UIcon name="i-lucide-chevron-right" class="size-4 shrink-0 text-dimmed" aria-hidden="true" />
          </button>
        </div>
        <StaffTurn v-if="turns.length" class="col-span-full" :class="(person.current || person.others.length || person.next || canOpen || canBook) && 'mt-2 border-t border-line pt-2'" :staff-id="person.id" :name="person.name" :queues="turns" :orders="orders" @done="turned" />
      </div>
    </FoldBox>
  </li>
</template>

<style scoped>
.tile { --n: var(--tile-span, 2); }
/* 块面大，比预约表的蓝淡一档。 */
.progress { background: color-mix(in oklab, var(--color-serving) 65%, var(--ui-bg)); }
.photo { container-type: inline-size; }
/* 姓氏退到左上角，左下角的分钟数当主角；换成真照片后只剩分钟数压在照片上。 */
.face { place-items: start; padding: 10px 12px; font-size: var(--text-figure); line-height: 1.2; }
.minutes { font-size: var(--text-tile); line-height: 1; letter-spacing: -0.02em; }
/* 轮到的那位描一圈墨线，和选中的收款方式同一种写法。 */
.next::after { content: ""; position: absolute; inset: 0; border: 1.5px solid var(--color-ink); border-radius: var(--radius-photo); }
@container (width < 104px) { .cover { bottom: 6px; left: 4px; } .cover.bg-error { left: 6px; padding-inline: 5px; font-size: 13px; } .face { padding: 8px; } }
.pane {
  top: -8px;
  left: -8px;
  width: calc(100% * var(--n) + var(--gap) * (var(--n) - 1) + 16px);
  grid-template-columns: repeat(var(--n), minmax(0, 1fr));
  column-gap: var(--gap);
  overflow-wrap: anywhere;
  animation: grow var(--expand-time) var(--ease-enter);
}
/* 占住照片和名字的位置。 */
.pane::before { content: ""; grid-area: 1 / 1; aspect-ratio: 4/5; margin-bottom: 58px; }
.info { grid-area: 1 / 2 / 2 / -1; }
.flip .pane { left: auto; right: -8px; animation-name: grow-left; }
.flip .pane::before { grid-column: -2 / -1; }
.flip .info { grid-column: 1 / -2; }
:deep(.act) { display: flex; align-items: center; justify-content: space-between; gap: 8px; width: 100%; min-height: 32px; padding: 4px 6px; border-radius: 8px; text-align: start; font-size: 14px; color: var(--ui-text); outline: 0; transition: background-color 0.15s; }
:deep(.act:hover:not(:disabled)), :deep(.act:focus-visible) { background: var(--color-page); box-shadow: var(--shadow-picked); }
:deep(.act:disabled) { color: var(--ui-text-dimmed); }
:deep(.act.fold) { color: var(--ui-text-muted); }
:deep(.act.fold:hover) { background: none; box-shadow: none; color: var(--ui-text); }
@keyframes grow { from { clip-path: inset(0 50% 45% 0 round 16px); } to { clip-path: inset(0 0 0 0 round 16px); } }
@keyframes grow-left { from { clip-path: inset(0 0 45% 50% round 16px); } to { clip-path: inset(0 0 0 0 round 16px); } }
@media (width >= 60rem) {
  .small .photo { width: 56px; aspect-ratio: 1; margin-bottom: 8px; border-radius: var(--radius-card); }
  .small .face { place-items: center; padding: 0; font-size: var(--text-figure); }
  .small .next::after { border-radius: var(--radius-card); }
  .small .cover, .small .spare { display: none; }
  .small .pane::before { width: 56px; aspect-ratio: 1; margin-bottom: 34px; }
}
@media (width <= 1150px) { .tile { --n: 3; } }
@media (width < 40rem) { .tile { --n: 2; } }
@media (prefers-reduced-motion: reduce) { .pane { animation: fade-in 0.12s ease-out; } }
</style>
