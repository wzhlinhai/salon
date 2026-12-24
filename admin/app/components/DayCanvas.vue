<script setup lang="ts">
import { BLOCK_STATE_LABELS, blockPath, fillPath, type ColorDay, type DayBlock } from '~/utils/colorDay'

// 「今天」：一位发型师一列，时间从上往下。颜色填满的是做完的部分，浅色是还没做的；细线是现在。
// 只管画和点，数据由页面给。自己是滚动区：人名在顶上、钟点在左边都停住。
const props = defineProps<{ day: ColorDay, statusOf: (staffId: string) => { text: string, strong: boolean } | null }>()
const emit = defineEmits<{ open: [block: DayBlock, el: HTMLElement] }>()

// 一分钟多高；一列最窄多少，放不下就横着滚。
const PX = 2.7
const HEAD = 76
// 第一个钟点从这里画起：离人名那条留一段，滚到顶时最早的钟点不被压住半截。
const TOP = HEAD + 16
const GAP = 14
const CORNER = 14
// 还没做的那部分填多浅；待确认更浅，另外描一圈虚线。
const TINT: Record<DayBlock['state'], number> = { hold: 0, done: 0.2, serving: 0.42, waiting: 0.42, late: 0.42, pending: 0.2, missed: 0.14 }
const COLUMN_MIN = 148
// 这天没有客人的那位只要写得下名字；空出来的地方先给有客人的，每列最多多给这么多，再有剩的大家平分。
const EMPTY_MIN = 112
const BUSY_EXTRA = 96
const LANE_MIN = 112
// 只差一点就放得下时，每一块可以收到这么窄（写得下四个字的名字）；收了还放不下就不收，横着滚。
const LANE_TIGHT = 88

const box = useTemplateRef<HTMLElement>('box')
const width = ref(0)
const left = computed(() => Math.min(196, Math.max(92, width.value * 0.135)))
// 同一时间客人多的那位占宽一点，并排的每一块都写得下名字。
const places = computed(() => {
  const roomy = props.day.columns.map(({ blocks }) => !blocks.length ? EMPTY_MIN : Math.max(COLUMN_MIN, LANE_MIN * Math.max(1, ...blocks.map(block => block.lanes))))
  const tight = props.day.columns.map(({ blocks }, index) => Math.min(roomy[index]!, Math.max(EMPTY_MIN, LANE_TIGHT * Math.max(1, ...blocks.map(block => block.lanes)))))
  const sum = (values: number[]) => values.reduce((all, value) => all + value, 0)
  const room = width.value - left.value - 16
  const short = sum(roomy) - room
  const give = short > 0 && sum(tight) <= room ? short / (sum(roomy) - sum(tight)) : 0
  const mins = roomy.map((value, index) => value - (value - tight[index]!) * give)
  const spare = Math.max(0, room - sum(mins))
  const busy = props.day.columns.filter(({ blocks }) => blocks.length).length
  const extra = busy ? Math.min(BUSY_EXTRA, spare / busy) : 0
  const rest = (spare - extra * busy) / Math.max(1, mins.length)
  let x = left.value
  return mins.map((min, index) => {
    const place = { x, w: min + rest + (props.day.columns[index]!.blocks.length ? extra : 0) }
    x += place.w
    return place
  })
})
const total = computed(() => Math.max(width.value, (places.value.at(-1)?.x ?? 0) + (places.value.at(-1)?.w ?? 0) + 16))
// 右边还有几位没露全：滚动条平时看不见，得写出来。
const scrolled = ref(0)
const hiddenRight = computed(() => width.value ? places.value.filter(place => place.x + place.w - GAP > scrolled.value + width.value + 1) : [])

function showRight() {
  const next = hiddenRight.value[0]
  if (next) box.value?.scrollTo({ left: next.x - left.value })
}

const height = computed(() => (props.day.to - props.day.from) * PX)
const nowTop = computed(() => props.day.now === null ? null : (props.day.now - props.day.from) * PX)
// 大时钟写在「现在」那条线上面；线离人名那条太近、上面放不下时写到线下面，不被人名条盖住半截。
const CLOCK = 62
const clockBelow = computed(() => nowTop.value !== null && TOP + nowTop.value - CLOCK < HEAD)
const nowText = computed(() => props.day.now === null ? '' : clockOf(props.day.now))

function clockOf(minutes: number) {
  return `${String(Math.floor(minutes / 60) % 24).padStart(2, '0')}:${String(minutes % 60).padStart(2, '0')}`
}

const hours = computed(() => {
  const out: { label: string, top: number, hidden: boolean }[] = []
  for (let at = props.day.from; at < props.day.to; at += 60) {
    // 离大时钟太近的钟点不写，两个数不叠在一起。
    const gap = props.day.now === null ? 999 : props.day.now - at
    out.push({ label: clockOf(at), top: (at - props.day.from) * PX, hidden: clockBelow.value ? gap > -34 && gap < 8 : gap > -8 && gap < 34 })
  }
  return out
})

const columns = computed(() => props.day.columns.map(({ staff, blocks }, index) => ({
  staff,
  ...places.value[index]!,
  status: props.statusOf(staff.id),
  blocks: blocks.map((block) => {
    const room = places.value[index]!.w - GAP
    const w = room / block.lanes - (block.lanes > 1 ? 4 : 0)
    const h = Math.max(30, (block.end - block.start) * PX - 5)
    const path = blockPath(block.kind, w, h, CORNER)
    const filled = block.state === 'serving' && nowTop.value !== null ? Math.min(h, (props.day.now! - block.start) * PX) : 0
    const id = `block-${block.key}`
    let y = 0
    return {
      block, w, h, path, id,
      x: (room / block.lanes) * block.lane,
      y: (block.start - props.day.from) * PX,
      fill: filled && filled < h ? fillPath(w, filled) : `M0 0H${w}V${h}H0Z`,
      tint: TINT[block.state],
      bands: block.segments.map((segment) => {
        const band = { color: `var(--color-${segment.kind})`, y, h: h * segment.share }
        y += band.h
        return band
      }),
      size: h < 64 ? 'small' : w < 110 ? 'narrow' : 'full',
      lines: lines(block),
      label: [block.title, staff.name, `${storeTime(block.startsAt)}${block.state === 'done' ? '' : `–${storeTime(block.endsAt)}`}`, block.items.join('、'), BLOCK_STATE_LABELS[block.state], ...lines(block).slice(1).map(line => line.text)].filter(Boolean).join('，')
    }
  })
})))

// 名字下面的两行：做什么；还要多久、几点来、收了多少。
function lines(block: DayBlock) {
  const items = block.items.join('、')
  if (block.state === 'done') return [{ text: block.amount ? `已结 ${yuan(block.amount)}` : '已结', strong: false }]
  if (block.state === 'hold') return []
  if (block.state === 'serving') {
    const rest = -Math.floor(((props.day.now ?? 0) - (block.start + (Date.parse(block.endsAt) - Date.parse(block.startsAt)) / 60_000)))
    return [{ text: items, strong: false }, { text: rest > 0 ? `还要 ${rest} 分钟` : rest < 0 ? `超了 ${-rest} 分钟` : '时间到了', strong: true }]
  }
  const time = storeTime(block.startsAt)
  if (block.state === 'late') return [{ text: items, strong: false }, { text: `晚了 ${(props.day.now ?? block.start) - block.start} 分钟，约的 ${time}`, strong: true }]
  if (block.state === 'missed') return [{ text: items, strong: false }, { text: `${time} 没来`, strong: false }]
  return [{ text: items, strong: false }, { text: block.state === 'pending' ? `${time}，待确认` : time, strong: false }]
}

function open(block: DayBlock, event: MouseEvent) {
  if (block.state === 'hold') return void navigateTo('/bookings')
  emit('open', block, (event.currentTarget as HTMLElement).parentElement!)
}

// 打开时「现在」落在画面中间偏下：上面看得到做完的，下面看得到接着来的。只滚一次，之后由人自己翻。
let placed = false

function toNow() {
  const el = box.value
  if (!el || placed || !width.value || nowTop.value === null) return
  placed = true
  el.scrollTop = Math.max(0, TOP + nowTop.value - el.clientHeight * 0.58)
}

let observer: ResizeObserver | undefined
onMounted(() => {
  observer = new ResizeObserver(([entry]) => {
    width.value = entry?.contentRect.width ?? 0
    nextTick(toNow)
  })
  if (box.value) observer.observe(box.value)
})
onBeforeUnmount(() => observer?.disconnect())
</script>

<template>
  <div class="relative h-full">
    <div v-if="$slots.default" class="pointer-events-none absolute inset-x-0 z-30 flex justify-center px-4 *:pointer-events-auto" :style="{ top: `${TOP + 24}px`, paddingLeft: `${left}px` }">
      <slot />
    </div>
    <section ref="box" class="peer relative h-full overflow-auto outline-none" aria-label="今天的客人，一位发型师一列" data-testid="day-canvas" tabindex="0" @scroll.passive="scrolled = box?.scrollLeft ?? 0">
      <div v-if="width" class="relative" :style="{ width: `${total}px`, height: `${TOP + height + 24}px` }">
        <!-- 发型师：停在顶上 -->
        <div data-testid="day-heads" class="sticky top-0 z-20 flex bg-page" :style="{ height: `${HEAD}px`, paddingLeft: `${left}px` }">
          <div v-for="person in columns" :key="person.staff.id" class="shrink-0 pt-3 pe-4" :style="{ width: `${person.w}px` }">
            <h2 class="truncate font-display text-lead font-extrabold" :title="person.staff.name">{{ person.staff.name }}</h2>
            <p v-if="person.status" class="truncate text-meta" :class="person.status.strong ? 'font-semibold' : 'text-muted'" :title="person.status.text">{{ person.status.text }}</p>
          </div>
        </div>

        <!-- 钟点：停在左边，横着滚时不跟着走 -->
        <div class="pointer-events-none absolute inset-y-0 left-0 z-10" :style="{ width: '100%' }" aria-hidden="true">
          <div class="sticky left-0 h-full" :style="{ width: `${left - 12}px` }">
            <div class="absolute inset-0 bg-page" />
            <span v-for="hour in hours" v-show="!hour.hidden" :key="hour.top" data-testid="day-hour" class="absolute start-4 text-meta tabular-nums sm:start-8" :style="{ top: `${TOP + hour.top - 10}px` }">{{ hour.label }}</span>
            <div v-if="nowTop !== null" class="absolute inset-x-0 h-px bg-inverted" :style="{ top: `${TOP + nowTop}px` }" />
          </div>
        </div>
        <template v-if="nowTop !== null">
          <!-- 横线压在色块下面，不划过客人的名字；左边钟点栏里另有一段接上。 -->
          <div class="pointer-events-none absolute inset-x-0 h-px bg-inverted" :style="{ top: `${TOP + nowTop}px` }" />
          <p class="pointer-events-none absolute inset-x-0 z-10" :style="{ top: `${TOP + nowTop + (clockBelow ? 2 : -CLOCK)}px` }">
            <span data-testid="day-clock" :style="{ fontSize: `${Math.min(56, (left - 18) / 2.5)}px` }" class="clock sticky left-0 ps-4 font-display font-extralight sm:ps-8"><span class="sr-only">现在 </span>{{ nowText }}</span>
          </p>
        </template>

        <div v-for="person in columns" :key="person.staff.id" class="absolute" :style="{ left: `${person.x}px`, top: `${TOP}px`, width: `${person.w - GAP}px`, height: `${height}px` }">
          <div
            v-for="item in person.blocks"
            :key="item.block.key"
            class="group absolute overflow-clip"
            :style="{ left: `${item.x}px`, top: `${item.y}px`, width: `${item.w}px`, height: `${item.h}px` }"
            :data-state="item.block.state"
            data-testid="day-block"
          >
            <svg class="absolute inset-0 size-full overflow-visible" aria-hidden="true">
              <defs>
                <clipPath :id="item.id"><path :d="item.path" /></clipPath>
                <!-- 待确认的虚线边也按项目分色。 -->
                <linearGradient :id="`${item.id}-edge`" gradientUnits="userSpaceOnUse" x1="0" y1="0" x2="0" :y2="item.h">
                  <template v-for="(band, i) in item.bands" :key="i">
                    <stop :offset="band.y / item.h" :style="{ stopColor: band.color }" />
                    <stop :offset="(band.y + band.h) / item.h" :style="{ stopColor: band.color }" />
                  </template>
                </linearGradient>
              </defs>
              <g :clip-path="`url(#${item.id})`">
                <rect v-if="item.block.state === 'hold'" width="100%" height="100%" class="fill-(--ui-bg-elevated)" />
                <template v-else>
                  <path :d="item.path" class="fill-page" />
                  <!-- 整块先铺一层浅色，正在做的再用满色填到现在；结了账的整块淡下去。 -->
                  <g :opacity="item.tint">
                    <rect v-for="(band, i) in item.bands" :key="i" :y="band.y" width="100%" :height="band.h" :style="{ fill: band.color }" />
                  </g>
                  <g v-if="item.block.state === 'serving'" class="fills">
                    <defs><clipPath :id="`${item.id}-fill`"><path :d="item.fill" /></clipPath></defs>
                    <g :clip-path="`url(#${item.id}-fill)`">
                      <rect v-for="(band, i) in item.bands" :key="i" :y="band.y" width="100%" :height="band.h + 0.5" :style="{ fill: band.color }" />
                    </g>
                  </g>
                  <path v-if="item.block.state === 'pending'" :d="item.path" fill="none" stroke-width="4" stroke-dasharray="8 6" :stroke="`url(#${item.id}-edge)`" />
                </template>
              </g>
            </svg>
            <!-- 名字跟着滚动停在人名下面，长的色块滚过去也看得到是谁。 -->
            <div class="pointer-events-none sticky z-1" :class="[item.block.kind === 'perm' ? 'ps-7 pe-1' : item.size === 'narrow' ? 'ps-2 pe-1' : 'ps-4 pe-3', item.size === 'small' ? 'pt-1' : 'pt-3', item.block.state === 'missed' && 'text-muted']" :style="{ top: `${HEAD}px` }">
              <p class="font-display group-hover:underline" :class="[item.size === 'small' ? 'truncate text-sm font-extrabold' : item.block.state === 'done' ? 'truncate text-base font-medium' : item.size === 'narrow' ? 'truncate text-base font-extrabold' : 'truncate text-lead font-extrabold']">
                {{ item.block.title }}<span v-if="item.size === 'small' && item.lines.length" class="ms-2 font-sans text-meta font-normal">{{ item.lines.at(-1)!.text }}</span>
              </p>
              <template v-if="item.size !== 'small'">
                <!-- 窄块里时间那行折行，不截断：几点、超了多久是要看的。 -->
                <p v-for="(line, i) in item.lines" v-show="line.text && item.h > 60 + i * 22" :key="i" class="text-sm" :class="[line.strong && 'font-semibold', item.size === 'narrow' && i > 0 ? 'text-balance' : 'truncate']">{{ line.text }}</p>
              </template>
            </div>
            <button type="button" class="absolute inset-0 z-2 w-full cursor-pointer focus-visible:-outline-offset-2" :aria-label="item.label" :title="item.label" :data-block="item.block.key" @click="open(item.block, $event)" />
          </div>
        </div>
      </div>
    </section>
    <div v-if="hiddenRight.length" class="absolute end-0 top-0 z-20 bg-page ps-2 pe-4 pt-2 sm:pe-8">
      <UButton color="neutral" variant="ghost" trailing-icon="i-lucide-chevron-right" :label="`还有 ${hiddenRight.length} 位`" :aria-label="`右边还有 ${hiddenRight.length} 位发型师，滚过去看`" data-testid="day-more" @click="showRight" />
    </div>
    <!-- 键盘焦点框画在最上层：画在滚动区自己身上，会被钟点栏和人名条盖掉半圈。 -->
    <div class="pointer-events-none absolute inset-1 z-30 hidden rounded-card border border-inverted peer-focus-visible:block" aria-hidden="true" />
  </div>
</template>

<style scoped>
.clock {
  display: inline-block;
  line-height: 60px;
  letter-spacing: -0.06em;
  font-variant-numeric: tabular-nums;
}
</style>
