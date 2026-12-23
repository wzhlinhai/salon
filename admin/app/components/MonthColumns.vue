<script setup lang="ts">
import { MONEY_KIND_LABELS, type MoneyKind } from '~/utils/colorDay'

// 一个月：每天一根柱，颜色是做了什么，高度是收了多少。点一天看那天的数。
// parts 还没读到的那天先画成灰的，高度已经是对的，颜色到了再补上，柱子不会跳。
export interface MonthDay { day: string, revenue: number, guests: number, parts?: { kind: MoneyKind, value: number }[] }

const props = defineProps<{ days: MonthDay[], daysInMonth: number, total: string, label: string }>()
const picked = defineModel<string>({ required: true })

const max = computed(() => Math.max(...props.days.map(day => day.revenue), 1))
const bars = computed(() => props.days.map((day) => {
  const sum = day.parts?.reduce((all, part) => all + part.value, 0) ?? 0
  return {
    ...day,
    date: Number(day.day.slice(8)),
    height: Math.max(day.revenue, 0) / max.value * 100,
    bands: sum ? day.parts!.map(part => ({ ...part, share: part.value / sum * 100 })) : []
  }
}))
const current = computed(() => bars.value.find(bar => bar.day === picked.value))
const kinds = computed(() => [...new Set(props.days.flatMap(day => day.parts?.map(part => part.kind) ?? []))])
// 图例只有这一份：这个月出现过的颜色都列，点中的那天做了的带上金额。
const legend = computed(() => kinds.value.map(kind => ({ kind, value: current.value?.parts?.find(part => part.kind === kind)?.value ?? 0 })))

const colorOf = (kind: MoneyKind) => kind === 'goods' ? 'var(--color-goods)' : `var(--color-${kind})`

// 左右键在日子之间走，一整排只占一个 Tab 位。
const row = useTemplateRef<HTMLElement>('row')

function move(event: KeyboardEvent) {
  const step = { ArrowLeft: -1, ArrowRight: 1, Home: -99, End: 99 }[event.key]
  if (!step) return
  event.preventDefault()
  const index = Math.min(props.days.length - 1, Math.max(0, props.days.findIndex(day => day.day === picked.value) + step))
  picked.value = props.days[index]!.day
  nextTick(() => row.value?.querySelector<HTMLElement>('[aria-pressed="true"]')?.focus())
}
</script>

<template>
  <section aria-label="这个月每天的实收" :style="{ '--days': daysInMonth }" data-testid="month-columns">
    <div class="flex flex-wrap items-end justify-between gap-x-10 gap-y-2">
      <p>
        <span class="total block font-display font-thin tabular-nums" data-testid="month-total">{{ total }}</span>
        <span class="font-display text-lead font-extrabold">{{ label }}</span>
      </p>
      <!-- 点中的那天 -->
      <div v-if="current" class="min-h-24 text-end tabular-nums max-sm:text-start" aria-live="polite" data-testid="month-day">
        <p class="font-display text-lead font-extrabold">{{ monthDay(current.day) }}<span class="ms-4">{{ yuan(current.revenue) }}</span></p>
        <p class="text-sm">{{ current.guests ? `${formatGuest(current.guests)} 位客` : '没有客人' }}</p>
        <ul class="flex flex-wrap justify-end gap-x-4 text-sm max-sm:justify-start">
          <li v-for="part in legend" :key="part.kind" class="flex items-center gap-2" :class="!part.value && 'text-muted'"><i class="size-3 rounded-tick" :style="{ background: colorOf(part.kind) }" aria-hidden="true" />{{ MONEY_KIND_LABELS[part.kind] }}{{ part.value ? ` ${yuan(part.value)}` : '' }}</li>
        </ul>
      </div>
    </div>

    <div ref="row" class="bars days mt-6 border-b-2 border-inverted" @keydown="move">
      <button
        v-for="bar in bars"
        :key="bar.day"
        type="button"
        class="grid-cell group flex h-full min-w-0 cursor-pointer flex-col justify-end px-px sm:px-[3px]"
        :aria-label="`${monthDay(bar.day)}，${yuan(bar.revenue)}`"
        :aria-pressed="bar.day === picked"
        :tabindex="bar.day === picked ? 0 : -1"
        @click="picked = bar.day"
      >
        <span class="flex w-full flex-col-reverse overflow-hidden rounded-t-md bg-elevated group-hover:opacity-80" :style="{ height: `${bar.height}%` }">
          <i v-for="band in bar.bands" :key="band.kind" class="block w-full" :style="{ height: `${band.share}%`, background: colorOf(band.kind) }" />
        </span>
      </button>
    </div>
    <!-- 手机上一格只有 11px：点中的那天比格子宽，居中压住两边，两边的数字让开。 -->
    <div class="days text-center text-meta max-md:text-xs max-md:tracking-tighter tabular-nums" aria-hidden="true">
      <span v-for="n in daysInMonth" :key="n" class="mt-1 py-1" :class="[current?.date === n ? 'rounded-md bg-inverted font-semibold text-inverted max-md:min-w-6 max-md:justify-self-center' : n > days.length ? 'text-dimmed max-md:-mx-px' : 'max-md:-mx-px', current?.date !== n && ((n !== 1 && n % 5) || Math.abs(n - (current?.date ?? -9)) === 1) && 'max-md:invisible']">{{ n }}</span>
    </div>
  </section>
</template>

<style scoped>
.total {
  font-size: var(--text-poster);
  line-height: 1.12;
  /* 逗号的尾巴伸出行框，垫一点才不压到下面的字。 */
  padding-bottom: 0.1em;
  letter-spacing: -0.06em;
  margin-inline-start: -0.04em;
}

.days {
  display: grid;
  grid-template-columns: repeat(var(--days), minmax(0, 1fr));
}

.bars {
  height: clamp(180px, 38vh, 420px);
}
</style>
