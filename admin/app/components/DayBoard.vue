<script setup lang="ts">
import { BLOCK_STATE_LABELS, type ColorDay, type DayBlock } from '~/utils/colorDay'

// 「今天」的台面：一位发型师一行，时间从左往右。颜色填满的是做完的部分，描边的是还没开始的；竖线是现在。
// 只管画和点，数据由页面给。自己是滚动区：钟点停在顶上、人名停在左边。
const props = defineProps<{ day: ColorDay, statusOf: (staffId: string) => { text: string, strong: boolean } | null, picked?: DayBlock | null }>()
const emit = defineEmits<{ open: [block: DayBlock, el: HTMLElement] }>()

const AXIS = 36
// 一行里一道多高：人少时宽松，人多时压到两行小字；再多就上下滚。
const LANE_MAX = 88
const LANE_MIN = 42
// 一分钟多宽：半小时的块写得下三个字的名字。整天放得下就撑满。
const PX_MIN = 2

const box = useTemplateRef<HTMLElement>('box')
const width = ref(0)
const boxHeight = ref(0)
const names = computed(() => width.value < 560 ? 88 : 136)
const minutes = computed(() => props.day.to - props.day.from)
const px = computed(() => Math.max(PX_MIN, (width.value - names.value) / minutes.value))
const total = computed(() => names.value + minutes.value * px.value)

const lanesOf = (blocks: DayBlock[]) => Math.max(1, ...blocks.map(block => block.lanes))
const compact = computed(() => lane.value < 54)
const laneCount = computed(() => props.day.columns.reduce((sum, { blocks }) => sum + lanesOf(blocks), 0))
const lane = computed(() => Math.min(LANE_MAX, Math.max(LANE_MIN, Math.floor((boxHeight.value - AXIS) / Math.max(1, laneCount.value)))))
const height = computed(() => AXIS + laneCount.value * lane.value)

const xOf = (at: number) => names.value + (at - props.day.from) * px.value
const nowLeft = computed(() => props.day.now === null ? null : xOf(props.day.now))

function clockOf(at: number) {
  return `${String(Math.floor(at / 60) % 24).padStart(2, '0')}:${String(at % 60).padStart(2, '0')}`
}

const hours = computed(() => {
  const out: { label: string, left: number, hidden: boolean }[] = []
  for (let at = props.day.from; at < props.day.to; at += 60) {
    // 离「现在」太近的钟点不写，两个数不叠在一起。
    const gap = props.day.now === null ? Infinity : (props.day.now - at) * px.value
    out.push({ label: clockOf(at), left: xOf(at), hidden: gap > -60 && gap < 52 })
  }
  return out
})

const isPicked = (block: DayBlock) => !!props.picked && (block.orderId ? block.orderId === props.picked.orderId : block.key === props.picked.key)

const rows = computed(() => {
  let top = AXIS
  return props.day.columns.map(({ staff, blocks }) => {
    const row = { staff, top, height: lanesOf(blocks) * lane.value, status: props.statusOf(staff.id) }
    top += row.height
    return {
      ...row,
      blocks: blocks.map((block) => {
        const w = Math.max(28, (block.end - block.start) * px.value - 3)
        const texts = lines(block, w)
        let x = 0
        return {
          block, w,
          h: lane.value - 6,
          x: xOf(block.start),
          y: row.top + block.lane * lane.value + 3,
          // 正在做的：从开始填到现在，剩下的浅一档。
          rest: block.state === 'serving' && props.day.now !== null ? Math.max(0, Math.min(100, 100 - (props.day.now - block.start) / (block.end - block.start) * 100)) : 0,
          bands: block.segments.map((segment) => {
            const band = { color: `var(--color-${segment.kind})`, x: x * 100, w: segment.share * 100 }
            x += segment.share
            return band
          }),
          // 高度够写几行就写几行；写不下就只留最要紧的那句。
          texts: lane.value >= 78 ? texts : texts.slice(-1),
          label: [block.title, staff.name, `${storeTime(block.startsAt)}${block.state === 'done' ? '' : `–${storeTime(block.endsAt)}`}`, block.items.join('、'), BLOCK_STATE_LABELS[block.state], ...texts.slice(1).map(line => line.text)].filter(Boolean).join('，')
        }
      })
    }
  })
})

// 名字后面的话：做什么；还要多久、几点来、收了多少。最后一句最要紧。
function lines(block: DayBlock, w: number) {
  const items = { text: block.items.join('、'), strong: false }
  const now = props.day.now ?? block.start
  if (block.state === 'done') return [{ text: block.amount ? `已结 ${yuan(block.amount)}` : '已结', strong: false }]
  if (block.state === 'hold') return []
  if (block.state === 'serving') {
    const rest = -Math.floor(now - (block.start + (Date.parse(block.endsAt) - Date.parse(block.startsAt)) / 60_000))
    return [items, { text: rest > 0 ? `还要 ${rest} 分钟` : rest < 0 ? `超了 ${-rest} 分钟` : '时间到了', strong: true }]
  }
  const time = storeTime(block.startsAt)
  if (block.state === 'late') return [items, { text: `晚了 ${now - block.start} 分钟${w < 180 ? '' : `，约的 ${time}`}`, strong: true }]
  if (block.state === 'missed') return [items, { text: `${time} 没来`, strong: false }]
  return [items, { text: block.state === 'pending' ? `${time}，待确认` : time, strong: false }]
}

function open(block: DayBlock, event: MouseEvent) {
  if (block.state === 'hold') return void navigateTo('/bookings')
  emit('open', block, (event.currentTarget as HTMLElement).parentElement!)
}

// 下面还有几位没露全：滚动条平时看不见，得写出来。
const scrolled = ref(0)
const scrolledX = ref(0)
const hiddenBelow = computed(() => boxHeight.value ? rows.value.filter(row => row.top + row.height > scrolled.value + boxHeight.value + 1) : [])

// 空状态的纸条放在「现在」哪一边：哪边宽放哪边，不压着那条线。两边都放不下（手机）就居中。
const NOTE_MIN = 240
const noteEdges = computed(() => {
  const whole = { left: names.value, right: 0 }
  if (nowLeft.value === null) return whole
  const now = Math.min(width.value, Math.max(names.value, nowLeft.value - scrolledX.value))
  if (Math.max(now - names.value, width.value - now) < NOTE_MIN) return whole
  return width.value - now >= now - names.value ? { left: now, right: 0 } : { left: names.value, right: width.value - now }
})

function onScroll() {
  scrolled.value = box.value?.scrollTop ?? 0
  scrolledX.value = box.value?.scrollLeft ?? 0
}

function showBelow() {
  const next = hiddenBelow.value[0]
  if (next) box.value?.scrollTo({ top: next.top - AXIS })
}

// 只能左右滚时，鼠标滚轮直接带着时间走，不用去找横向滚动条。
function onWheel(event: WheelEvent) {
  const el = box.value
  if (!el || event.ctrlKey || event.shiftKey || Math.abs(event.deltaX) > Math.abs(event.deltaY)) return
  if (el.scrollHeight > el.clientHeight + 1 || el.scrollWidth <= el.clientWidth) return
  event.preventDefault()
  el.scrollLeft += event.deltaMode === WheelEvent.DOM_DELTA_LINE ? event.deltaY * 32 : event.deltaY
}

// 打开时「现在」落在中间偏左：左边看得到正在做的，右边看得到接着来的。
function toNow() {
  const el = box.value
  if (el && nowLeft.value !== null) el.scrollLeft = Math.max(0, nowLeft.value - names.value - (el.clientWidth - names.value) * 0.4)
}

// 右边的单子开合会让台面变宽变窄：左边缘停在同一个钟点，点开的那块留在看得见的地方。
let placed = false

async function resize(nextWidth: number, nextHeight: number) {
  const el = box.value
  if (!el || !nextWidth) return
  const wide = nextWidth !== width.value
  const at = el.scrollLeft / px.value
  const fitted = el.scrollWidth <= el.clientWidth + 1
  width.value = nextWidth
  boxHeight.value = nextHeight
  if (!wide) return
  await nextTick()
  if (!placed || fitted) toNow()
  else el.scrollLeft = at * px.value
  placed = true
  reveal()
}

function reveal() {
  const el = box.value
  const item = rows.value.flatMap(row => row.blocks).find(({ block }) => block.key === props.picked?.key)
  if (!el || !item) return
  const view = el.clientWidth - names.value
  const left = item.x - names.value
  // 块比画面还宽时，露出它靠近现在的那一头。
  if (left + item.w > el.scrollLeft + view) el.scrollLeft = left + item.w - view + 8
  if (item.w < view && left < el.scrollLeft) el.scrollLeft = Math.max(0, left - 8)
  if (item.y + item.h > el.scrollTop + el.clientHeight) el.scrollTop = item.y + item.h - el.clientHeight + 8
  else if (item.y - AXIS < el.scrollTop) el.scrollTop = Math.max(0, item.y - AXIS - 8)
}

watch(() => props.picked?.key, () => void nextTick(reveal))

let observer: ResizeObserver | undefined
onMounted(() => {
  observer = new ResizeObserver(([entry]) => void resize(entry?.contentRect.width ?? 0, entry?.contentRect.height ?? 0))
  if (box.value) observer.observe(box.value)
})
onBeforeUnmount(() => observer?.disconnect())
</script>

<template>
  <div class="relative h-full">
    <div v-if="$slots.default" class="pointer-events-none absolute inset-x-0 z-30 flex justify-center *:pointer-events-auto" :style="{ top: `${AXIS + 24}px`, paddingLeft: `${noteEdges.left + 16}px`, paddingRight: `${noteEdges.right + 16}px` }">
      <slot />
    </div>
    <section ref="box" class="peer relative h-full overflow-auto outline-none" :aria-label="`今天的客人，一位发型师一行${day.now === null ? '' : `，现在 ${clockOf(day.now)}`}`" data-testid="day-canvas" tabindex="0" @scroll.passive="onScroll" @wheel="onWheel">
      <div v-if="width" class="relative min-h-full" :style="{ width: `${total}px`, height: `${height}px` }">
        <!-- 钟点：停在顶上 -->
        <div class="sticky top-0 z-20 border-b border-default bg-lane" :style="{ height: `${AXIS}px` }" aria-hidden="true">
          <!-- 左上角这一格盖住滚到人名上面的钟点。 -->
          <div class="sticky left-0 z-1 size-full border-e border-default bg-lane" :style="{ width: `${names}px` }" />
          <span v-for="hour in hours" v-show="!hour.hidden" :key="hour.left" data-testid="day-hour" class="absolute top-2 ps-1 text-meta text-muted tabular-nums" :style="{ left: `${hour.left}px` }">{{ hour.label }}</span>
          <span v-if="nowLeft !== null" data-testid="day-clock" class="absolute top-1 rounded-md bg-ink px-2 py-1 font-display text-meta leading-5 font-semibold text-page tabular-nums" :style="{ left: `${nowLeft}px`, translate: nowLeft + 52 > total ? '-100%' : nowLeft - 26 < names ? '0' : '-50%' }">{{ clockOf(day.now!) }}</span>
        </div>

        <!-- 整点的细线、现在的粗线：压在色块下面，不划过客人的名字。 -->
        <div v-for="hour in hours" :key="hour.left" class="pointer-events-none absolute bottom-0 w-px bg-line" :style="{ left: `${hour.left}px`, top: `${AXIS}px` }" aria-hidden="true" />
        <div v-for="row in rows" :key="row.staff.id" class="pointer-events-none absolute inset-x-0 h-px bg-line" :style="{ top: `${row.top + row.height - 1}px` }" aria-hidden="true" />
        <div v-if="nowLeft !== null" class="pointer-events-none absolute bottom-0 w-0.5 -translate-x-1/2 bg-ink" :style="{ left: `${nowLeft}px`, top: `${AXIS}px` }" aria-hidden="true" />

        <!-- 发型师：停在左边 -->
        <div class="pointer-events-none absolute inset-0 z-10">
          <div data-testid="day-heads" class="sticky left-0 h-full border-e border-default bg-lane" :style="{ width: `${names}px` }">
            <div v-for="row in rows" :key="row.staff.id" class="absolute inset-x-0 flex flex-col justify-center ps-4 pe-2" :class="names > 100 && 'sm:ps-8'" :style="{ top: `${row.top}px`, height: `${row.height}px` }">
              <h2 class="truncate text-base leading-5 font-extrabold" :title="row.staff.name">{{ row.staff.name }}</h2>
              <p v-if="row.status" class="truncate text-xs" :class="row.status.strong ? 'font-semibold' : 'text-muted'" :title="row.status.text">{{ row.status.text }}</p>
            </div>
          </div>
        </div>

        <template v-for="row in rows" :key="row.staff.id">
          <div
            v-for="item in row.blocks"
            :key="item.block.key"
            class="group absolute rounded-md"
            :class="isPicked(item.block) && 'z-5 outline-3 outline-offset-2 outline-ink'"
            :style="{ left: `${item.x}px`, top: `${item.y}px`, width: `${item.w}px`, height: `${item.h}px` }"
            :data-state="item.block.state"
            data-testid="day-block"
          >
            <div class="absolute inset-0 overflow-clip rounded-md" :class="item.block.state === 'hold' ? 'hatch' : 'bg-page'" aria-hidden="true">
              <template v-if="item.block.state === 'serving'">
                <div v-for="(band, i) in item.bands" :key="i" class="absolute inset-y-0" :style="{ left: `${band.x}%`, width: `${band.w + 0.2}%`, background: band.color }" />
                <div class="absolute inset-y-0 end-0 bg-white/45" :style="{ width: `${item.rest}%` }" />
              </template>
              <!-- 没在做的：底边一条色说做什么项目。 -->
              <template v-else-if="item.block.state !== 'hold'">
                <div v-for="(band, i) in item.bands" :key="i" class="absolute bottom-0 h-1" :class="item.block.state === 'missed' && 'opacity-50'" :style="{ left: `${band.x}%`, width: `${band.w + 0.2}%`, background: band.color }" />
              </template>
              <!-- 还没来的描一圈边，待确认的是虚线。 -->
              <div v-if="item.block.state === 'waiting' || item.block.state === 'late' || item.block.state === 'pending'" class="absolute inset-0 rounded-md border-2" :class="item.block.state === 'pending' && 'border-dashed'" :style="{ borderColor: `var(--color-${item.block.kind}-edge)` }" />
            </div>
            <!-- 名字跟着左右滚停在人名右边，长的色块滚过去也看得到是谁。 -->
            <div class="pointer-events-none absolute inset-0 flex items-center overflow-clip" :class="[item.w < 72 ? 'px-1' : 'px-2', item.block.state === 'serving' ? 'text-ink' : item.block.state === 'missed' || item.block.state === 'hold' ? 'text-muted' : '']">
              <div class="sticky max-w-full min-w-0" :style="{ left: `${names + 8}px` }">
                <p class="font-display group-hover:underline" :class="[item.w < 44 ? 'overflow-clip whitespace-nowrap' : 'truncate', compact ? 'text-sm leading-4' : item.w < 72 ? 'text-meta leading-5' : 'text-base leading-5', item.block.state === 'done' ? 'font-medium' : 'font-extrabold']">{{ item.block.title }}</p>
                <p v-for="(line, i) in item.texts" v-show="line.text && item.w >= 44" :key="i" class="truncate tabular-nums" :class="[compact ? 'text-xs leading-4' : 'text-meta leading-5', line.strong && 'font-semibold']">{{ line.text }}</p>
              </div>
            </div>
            <button type="button" class="absolute inset-0 z-2 w-full cursor-pointer rounded-md focus-visible:-outline-offset-2" :class="item.block.state === 'serving' && 'outline-ink'" :aria-label="item.label" :aria-current="isPicked(item.block) ? 'true' : undefined" :title="item.label" :data-block="item.block.key" @click="open(item.block, $event)" />
          </div>
        </template>
      </div>
    </section>
    <UButton v-if="hiddenBelow.length" size="xs" color="neutral" variant="ghost" :trailing-icon="names > 100 ? 'i-lucide-chevron-down' : undefined" class="absolute start-2 top-1 z-20" :class="names > 100 && 'sm:start-6'" :label="`还有 ${hiddenBelow.length} 位`" :aria-label="`下面还有 ${hiddenBelow.length} 位发型师，滚过去看`" data-testid="day-more" @click="showBelow" />
    <!-- 键盘焦点框画在最上层：画在滚动区自己身上，会被钟点和人名盖掉半圈。 -->
    <div class="pointer-events-none absolute inset-1 z-30 hidden rounded-card border border-ink peer-focus-visible:block" aria-hidden="true" />
  </div>
</template>
