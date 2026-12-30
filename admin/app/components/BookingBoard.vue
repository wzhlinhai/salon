<script setup lang="ts">
import { clockText as clock, dropStart, type BoardBlock, type BoardRow } from '~/utils/bookingBoard'
import { NuxtLink } from '#components'

// 排班表：一人一行，横着是营业时间，有加班时往后延，关门以后的一段颜色浅；点空档新建，点色块看详情，拖色块改时间、换人。同一种蓝靠深浅分状态，红色只给要马上管的。
const props = defineProps<{ rows: BoardRow[], from: number, to: number, close: number, now: number | null, bookableFrom: number, canOrder: boolean, refuse: (id: string, staffId: string, start: number) => string }>()
const emit = defineEmits<{ slot: [staffId: string, time: string], entry: [id: string], move: [id: string, staffId: string, start: number] }>()

const STEP = 15
const span = computed(() => Math.max(STEP, props.to - props.from))
const pct = (minutes: number) => `${(minutes - props.from) / span.value * 100}%`

const hours = computed(() => {
  const out: number[] = []
  for (let hour = Math.ceil(props.from / 60) * 60; hour <= props.to; hour += 60) out.push(hour)
  return out
})
const slots = computed(() => Array.from({ length: Math.ceil(span.value / STEP) }, (_, i) => props.from + i * STEP).filter(slot => slot >= props.bookableFrom))

// 「加班」写在关门后两个整点中间；现在的钟点压在上面时往后挪一格。
const lateLabel = computed(() => hours.value.find(hour => hour >= props.close && hour < props.to && (props.now === null || Math.abs(hour + 30 - props.now) >= 40)))

// 整天没有色块时不铺灰条，画成一张细线表，行也收矮。
const quiet = computed(() => props.rows.every(row => !row.blocks.length))

const place = (block: BoardBlock) => ({
  left: pct(block.start),
  width: `calc(${(block.end - block.start) / span.value * 100}% - 2px)`,
  top: `${block.lane.lane / block.lane.lanes * 100}%`,
  height: `calc(${100 / block.lane.lanes}% - ${block.lane.lanes > 1 ? 2 : 0}px)`
})

function attrs(block: BoardBlock) {
  if (block.entry) return { 'type': 'button', 'data-entry': block.entry.id, 'data-entry-status': block.entry.status, 'data-entry-kind': block.entry.kind }
  return { 'data-walkin': block.orderId, ...(props.canOrder ? { to: `/cashier?order=${block.orderId}` } : {}) }
}

// —— 拖着改约 ——
// 提起来的块跟着鼠标走，不吸附；格子里另画一个落点，松手就落到那里。去不了的地方不画落点，块上写明为什么，松手回原位。
// 触屏上拖动是滚动，不接；在详情里点「改约」是同一件事。
const DRAG_AFTER = 5
const root = useTemplateRef<HTMLElement>('root')
const ghost = useTemplateRef<HTMLElement>('ghost')
const held = shallowRef<{ block: BoardBlock, staffId: string, width: number, height: number } | null>(null)
const target = ref<{ staffId: string, start: number, reason: string } | null>(null)
const settling = ref(false)
let press: { block: BoardBlock, staffId: string, el: HTMLElement, x: number, y: number, dx: number, dy: number } | null = null
let dragged = false

function onPress(event: PointerEvent, block: BoardBlock, staffId: string) {
  dragged = false
  if (!block.move || event.button !== 0 || event.pointerType === 'touch' || held.value) return
  const el = event.currentTarget as HTMLElement
  const rect = el.getBoundingClientRect()
  press = { block, staffId, el, x: event.clientX, y: event.clientY, dx: event.clientX - rect.left, dy: event.clientY - rect.top }
  window.addEventListener('pointermove', onMove)
  window.addEventListener('pointerup', onRelease)
  window.addEventListener('pointercancel', onCancel)
  window.addEventListener('keydown', onKey, true)
  window.addEventListener('scroll', aim, true)
}

function letGo() {
  press = null
  window.removeEventListener('pointermove', onMove)
  window.removeEventListener('pointerup', onRelease)
  window.removeEventListener('pointercancel', onCancel)
  window.removeEventListener('keydown', onKey, true)
  window.removeEventListener('scroll', aim, true)
}

const heldAt = () => `translate(${press!.x - press!.dx}px, ${press!.y - press!.dy}px)`

function onMove(event: PointerEvent) {
  if (!press) return
  if (!held.value) {
    if (Math.hypot(event.clientX - press.x, event.clientY - press.y) < DRAG_AFTER) return
    dragged = true
    const { width, height } = press.el.getBoundingClientRect()
    held.value = { block: press.block, staffId: press.staffId, width, height }
  }
  press.x = event.clientX
  press.y = event.clientY
  if (ghost.value) ghost.value.style.transform = heldAt()
  else void nextTick(() => press && ghost.value && (ghost.value.style.transform = heldAt()))
  aim()
}

// 现在松手会落到哪：看鼠标在谁那一行、块的左边在几点。
function aim() {
  if (!press || !held.value) return
  const { block, x, y, dx } = { ...press }
  const row = [...root.value!.querySelectorAll<HTMLElement>('[data-staff-column]')].find((el) => {
    const rect = el.getBoundingClientRect()
    return y >= rect.top && y < rect.bottom
  })
  if (!row) {
    target.value = null
    return
  }
  const line = row.querySelector('.line')!.getBoundingClientRect()
  const wanted = props.from + (x - dx - line.left) / line.width * span.value + block.move!.start - block.start
  const staffId = row.dataset.staffColumn!
  const start = dropStart(block.move!, wanted, props.from, props.to)
  if (target.value?.staffId === staffId && target.value.start === start) return
  target.value = { staffId, start, reason: isHome(staffId, start) ? '' : props.refuse(block.entry!.id, staffId, start) }
}

const isHome = (staffId: string, start: number) => staffId === held.value?.staffId && start === held.value.block.move!.start
const landing = computed(() => target.value && !target.value.reason && !settling.value ? target.value : null)
const tip = computed(() => {
  if (!held.value || !target.value) return '松开放回原处'
  const { staffId, start, reason } = target.value
  const name = staffId === held.value.staffId ? '' : props.rows.find(row => row.id === staffId)?.name
  return [`${clock(start)} 到 ${clock(start + held.value.block.move!.minutes)}`, name, reason].filter(Boolean).join('，')
})

function onRelease() {
  const to = landing.value
  if (!held.value) return letGo()
  if (to && !isHome(to.staffId, to.start)) emit('move', held.value.block.entry!.id, to.staffId, to.start)
  void settle()
}

function onCancel() {
  if (held.value) void settle()
  else letGo()
}

function onKey(event: KeyboardEvent) {
  if (!held.value) return
  // 拖着的时候别的快捷键（换日子）都不响应，Esc 放回原处。
  event.preventDefault()
  event.stopPropagation()
  if (event.key === 'Escape') onCancel()
}

// 松手后从手里滑到它现在该在的位置：改成了就是新格子，没改成就是原处。
async function settle() {
  const from = heldAt()
  const id = held.value!.block.entry!.id
  letGo()
  settling.value = true
  await nextTick()
  const to = root.value?.querySelector(`[data-entry="${id}"]`)?.getBoundingClientRect()
  if (to && ghost.value && !window.matchMedia('(prefers-reduced-motion: reduce)').matches) {
    const { width, height } = held.value!
    await ghost.value.animate([
      { transform: from, width: `${width}px`, height: `${height}px` },
      { transform: `translate(${to.left}px, ${to.top}px)`, width: `${to.width}px`, height: `${to.height}px` }
    ], { duration: 200, easing: 'cubic-bezier(0.05, 0.7, 0.1, 1)', fill: 'forwards' }).finished.catch(() => {})
  }
  held.value = null
  target.value = null
  settling.value = false
}

function onEntry(event: MouseEvent, block: BoardBlock) {
  // 拖完松手浏览器还会补一次点击，不能当成要看详情；键盘按的（detail 为 0）照常。
  if (dragged && event.detail) return
  if (block.entry) emit('entry', block.entry.id)
}

onBeforeUnmount(letGo)
</script>

<template>
  <div ref="root" class="board" :class="quiet && 'quiet'" data-booking-grid :style="{ '--rows': rows.length }">
    <div class="row axis" data-testid="booking-time-axis">
      <div class="who" />
      <div class="relative h-full text-meta text-dimmed tabular-nums">
        <span
          v-for="hour in hours"
          :key="hour"
          class="absolute"
          :class="[hour === from ? '' : hour === to ? '-translate-x-full' : '-translate-x-1/2', now !== null && Math.abs(hour - now) < 24 && 'invisible']"
          :style="{ left: pct(hour) }"
        >{{ Math.floor(hour / 60) % 24 }}</span>
        <span v-if="lateLabel" class="absolute -translate-x-1/2" :style="{ left: pct(lateLabel + 30) }" data-testid="booking-overtime">加班</span>
        <!-- 快打烊时停在右边沿里面，不把表撑出横向滚动。 -->
        <b v-if="now !== null" class="absolute -translate-x-1/2 font-semibold text-default" :style="{ left: `min(${pct(now)}, 100% - 20px)` }" data-testid="booking-now">{{ clock(now) }}</b>
      </div>
    </div>

    <div v-for="row in rows" :key="row.id" class="row" :data-staff-column="row.id">
      <div class="who" data-testid="booking-column-head" :title="row.name">
        <StaffFace :name="row.name" class="face text-base" />
        <div class="min-w-0">
          <strong class="block truncate text-sm font-medium">{{ row.name }}</strong>
          <span v-if="row.note" class="block truncate text-meta tabular-nums" :class="row.urgent ? 'text-error' : 'text-dimmed'">{{ row.note }}</span>
        </div>
      </div>
      <div class="line" :class="row.active && 'working'">
        <i v-if="row.active && to > close" class="closed" :style="{ left: pct(close) }" aria-hidden="true" />
        <i v-for="hour in hours.filter(h => h > from && h < to)" :key="hour" class="hour" :style="{ left: pct(hour) }" aria-hidden="true" />
        <template v-if="row.active">
          <button
            v-for="slot in slots"
            :key="slot"
            type="button"
            class="grid-cell slot"
            :style="{ left: pct(slot), width: `${STEP / span * 100}%` }"
            :data-slot-staff="row.id"
            :data-slot-time="clock(slot)"
            :aria-label="`${row.name} ${clock(slot)} 新增`"
            @click="emit('slot', row.id, clock(slot))"
          />
        </template>
        <i v-if="held && landing?.staffId === row.id" class="landing" :style="{ left: pct(landing.start), width: `calc(${Math.min(held.block.move!.minutes, to - landing.start) / span * 100}% - 2px)` }" aria-hidden="true" data-testid="booking-landing" />
        <i v-if="now !== null" class="now" :style="{ left: pct(now) }" aria-hidden="true" />
        <template v-for="block in row.blocks" :key="block.key">
          <i v-if="block.over && now !== null" class="over" :style="{ ...place(block), left: `calc(${pct(block.end)} - 10px)`, width: `calc(${(now - block.end) / span * 100}% + 10px)` }" aria-hidden="true" />
          <component
            :is="block.entry ? 'button' : canOrder ? NuxtLink : 'div'"
            v-bind="attrs(block)"
            class="grid-cell entry"
            :class="[block.tone, block.lane.lanes > 1 && 'thin', block.end - block.start <= STEP ? 'slim' : block.end - block.start < 60 && 'short', block.move && 'movable', held?.block.key === block.key && (settling ? 'away' : 'lifted')]"
            :style="place(block)"
            :title="`${block.time}，${block.allergy ? '过敏，' : ''}${block.title}，${block.line}`"
            @pointerdown="onPress($event, block, row.id)"
            @click="onEntry($event, block)"
          >
            <strong><span v-if="block.allergy" class="allergy" data-testid="block-allergy">过敏</span> {{ block.title }}</strong>
            <small v-if="block.line">{{ block.line }}</small>
            <span class="sr-only">{{ block.hint }}</span>
          </component>
        </template>
      </div>
    </div>

    <div v-if="held" ref="ghost" class="ghost" :style="{ width: `${held.width}px`, height: `${held.height}px` }" aria-hidden="true" data-testid="booking-ghost">
      <p v-if="!settling" class="tip" :class="target && target.start > (from + to) / 2 && 'end'">{{ tip }}</p>
      <div class="entry shadow-lift" :class="[held.block.tone, held.block.end - held.block.start < 60 && 'short']">
        <strong><span v-if="held.block.allergy" class="allergy">过敏</span> {{ held.block.title }}</strong>
        <small v-if="held.block.line">{{ held.block.line }}</small>
      </div>
    </div>
  </div>
</template>

<style scoped>
.board { --who: 176px; --row: clamp(50px, calc((100dvh - 335px) / var(--rows)), 100px); --face: 46px; }
.row { display: grid; grid-template-columns: var(--who) minmax(0, 1fr); align-items: center; height: var(--row); }
/* 人多时滚到才画，鼠标移动不用每次过一遍整张表；留 60px 给贴着右边的时间标签。 */
.row:not(.axis) { content-visibility: auto; overflow-clip-margin: 60px; }
.axis { position: sticky; top: 0; z-index: 3; height: 26px; background: var(--color-page); }
.who { display: flex; min-width: 0; align-items: center; gap: 11px; padding-inline-end: 10px; }
/* 人多、行矮时头像跟着缩，上下两个不贴在一起。 */
.face { width: min(var(--face), var(--row) - 10px); height: min(var(--face), var(--row) - 10px); border-radius: var(--radius-photo); }
.line { position: relative; height: calc(100% - 8px); border-radius: 9px; }
.working { background: var(--color-working); }

/* 关门以后。 */
.closed { position: absolute; inset-block: 0; inset-inline-end: 0; border-radius: 0 9px 9px 0; background: color-mix(in srgb, var(--color-page) 60%, transparent); pointer-events: none; }
.quiet .closed { background: none; }

/* 整点一道细线，空行里也看得出是几点。 */
.hour { position: absolute; inset-block: 0; width: 1px; background: var(--color-line); pointer-events: none; }

.quiet { --row: 44px; --face: 32px; }
.quiet .row:not(.axis) { border-bottom: 1px solid var(--color-line); }
.quiet .line { height: 100%; border-radius: 0; background: none; }

.slot { position: absolute; top: 0; bottom: 0; min-height: 0; cursor: pointer; }
.slot::after { content: attr(data-slot-time); position: absolute; inset-block: 0; inset-inline-start: 0; z-index: 1; display: none; width: max(300%, 48px); place-items: center; border-radius: 9px; background: var(--color-page); box-shadow: 0 0 0 1.5px var(--color-booked-line); font-size: 13px; font-variant-numeric: tabular-nums; pointer-events: none; }
.slot:focus-visible::after { display: grid; }
@media (hover: hover) { .slot:hover::after { display: grid; } }

.now { position: absolute; top: -4px; bottom: -4px; width: 1px; background: var(--color-now); pointer-events: none; }
.over { position: absolute; border-radius: 0 9px 9px 0; background: var(--color-over); pointer-events: none; }

.entry { position: absolute; z-index: 1; display: flex; flex-direction: column; justify-content: center; min-height: 0; margin-inline-start: 1px; padding: 4px 8px; overflow: hidden; border-radius: 9px; line-height: 1.3; text-align: start; container-type: size; transition: filter 0.15s; }
.entry:hover, .entry:focus-visible { z-index: 2; filter: brightness(0.95); }
.entry strong { display: -webkit-box; overflow: hidden; font-size: 14px; font-weight: 500; overflow-wrap: anywhere; word-break: keep-all; -webkit-box-orient: vertical; -webkit-line-clamp: 2; }
.entry small { overflow: hidden; font-size: 12px; text-overflow: ellipsis; white-space: nowrap; }
.movable { user-select: none; }
@media (hover: hover) and (pointer: fine) { .movable { cursor: grab; } }
.lifted { opacity: 0.35; }
.away { opacity: 0; }
.landing { position: absolute; inset-block: 0; margin-inline-start: 1px; border-radius: 9px; background: var(--color-page); box-shadow: inset 0 0 0 1.5px var(--ui-text-highlighted); pointer-events: none; }
/* 一直垫在鼠标底下，所以经过的格子不会跟着亮。 */
.ghost { position: fixed; inset: 0 auto auto 0; z-index: 50; cursor: grabbing; user-select: none; }
.ghost .entry { position: static; width: 100%; height: 100%; margin: 0; }
.ghost .entry:hover { filter: none; }
.tip { position: absolute; bottom: calc(100% + 6px); left: 0; padding: 4px 10px; border-radius: var(--radius-bubble); background: var(--ui-bg-inverted); color: var(--ui-text-inverted); font-size: 13px; font-variant-numeric: tabular-nums; white-space: nowrap; }
.tip.end { right: 0; left: auto; }

.allergy { color: var(--color-tag-red-text); }
/* 服务中的蓝底深一些，红字压深到 4.5:1 以上。 */
.serving .allergy { color: color-mix(in srgb, var(--color-tag-red-text) 86%, black); }
.thin { padding-block: 0; border-radius: 4px; }
.thin strong { font-size: 12px; -webkit-line-clamp: 1; }
.thin small { display: none; }
/* 只占一格的块：左右留白会把它撑得比格子宽，盖住下一格。 */
.entry.slim { padding-inline: 2px; }
/* 不到一小时的块留白收窄，三个字的名字放得下一行；屏幕窄时一小时的也收，留出地方写项目。 */
.entry.short { padding-inline: 5px; }
/* 高度放不下两行姓名加一行项目时，姓名一行、写不下的省略。 */
@container (height < 62px) and (width >= 56px) { .entry strong { -webkit-line-clamp: 1; } }
@container (width < 56px) { .entry strong { font-size: 12px; } }
@container (width < 34px) { .entry:not(.gone) small { display: none; } }
@container (36px <= width < 56px) { .entry strong { display: block; text-overflow: clip; white-space: nowrap; } }

.settled { background: var(--color-settled); color: var(--ui-text-muted); }
.serving { background: var(--color-serving); }
.late { background: var(--color-late); color: var(--color-tag-red-text); }
.booked { background: var(--color-booked); }
.pending { background: var(--color-page); box-shadow: inset 0 0 0 1px var(--color-booked-line); }
.gone { background: var(--color-page); box-shadow: inset 0 0 0 1px var(--ui-border-accented); color: var(--ui-text-muted); }
.gone strong { text-decoration: line-through; }
.hold { background: repeating-linear-gradient(135deg, var(--color-hatch) 0 5px, var(--color-row-hover) 5px 10px); color: var(--ui-text-muted); }

@media (width < 1400px) { .entry { padding-inline: 5px; } .entry.short { padding-inline: 3px; } }
@media (width >= 1700px) {
  .board { --who: 210px; }
  .board:not(.quiet) { --face: 60px; }
  .entry strong { font-size: 15px; }
  .entry small { font-size: 13px; }
}
@media (width <= 1150px) {
  .board { --who: 150px; overflow-x: auto; }
  .board:not(.quiet) { --face: 38px; }
  .row { min-width: 860px; }
  .who { position: sticky; left: 0; z-index: 3; height: 100%; background: var(--color-page); }
  .entry { padding-inline: 5px; }
}
</style>
