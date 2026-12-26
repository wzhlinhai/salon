<script setup lang="ts">
import { MONEY_KIND_LABELS, type MoneyKind } from '~/utils/colorDay'
import { chartTicks, tickLabel } from '~/utils/chartScale'

// 本月：一个大数，下面每天一根柱。点一天，右上写那天的实收、客数和各类项目的收入。
export interface MonthDay { day: string, revenue: number, guests: number, parts?: { kind: MoneyKind, value: number }[] }

const props = defineProps<{ days: MonthDay[], daysInMonth: number, total: string, label: string }>()
const picked = defineModel<string>({ required: true })

const peak = computed(() => Math.max(0, ...props.days.map(day => day.revenue)))
const share = (value: number) => peak.value > 0 ? Math.max(0, value) / peak.value : 0
const current = computed(() => props.days.find(day => day.day === picked.value))
const dayParts = computed(() => (current.value?.parts ?? []).filter(part => part.value).map(part => `${MONEY_KIND_LABELS[part.kind]} ${yuan(part.value)}`))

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
  <section aria-label="本月每天的实收" :style="{ '--days': daysInMonth }" data-testid="month-columns">
    <div class="flex flex-wrap items-end justify-between gap-x-10 gap-y-4">
      <div>
        <p class="text-base text-muted">{{ label }}</p>
        <p class="text-amount font-semibold tracking-tight tabular-nums" data-testid="month-total">{{ total }}</p>
      </div>
      <div v-if="current" class="text-end tabular-nums max-sm:text-start" aria-live="polite" data-testid="month-day">
        <p class="text-lead font-semibold">{{ monthDay(current.day) }}<span class="ms-3">{{ yuan(current.revenue) }}</span></p>
        <p class="min-h-5 text-meta text-muted">{{ [current.guests ? `${formatGuest(current.guests)} 位顾客` : '无顾客', ...dayParts].join('，') }}</p>
      </div>
    </div>

    <div class="plot relative mt-8">
      <span v-for="tick in chartTicks(peak)" :key="tick" class="tick" :style="{ '--at': share(tick) }" aria-hidden="true">{{ tickLabel(tick) }}</span>
      <div ref="row" class="days relative h-full" @keydown="move">
        <button
          v-for="day in days"
          :key="day.day"
          type="button"
          class="grid-cell group flex h-full min-w-0 cursor-pointer flex-col items-center justify-end px-px sm:px-[3px]"
          :aria-label="`${monthDay(day.day)}，${yuan(day.revenue)}`"
          :aria-pressed="day.day === picked"
          :tabindex="day.day === picked ? 0 : -1"
          @click="picked = day.day"
        >
          <i class="block min-h-0.5 w-full max-w-16 rounded-tick transition-colors" :class="day.day === picked ? 'bg-ink' : 'bg-bar group-hover:bg-(--ui-border-field)'" :style="{ height: `${share(day.revenue) * 100}%` }" />
        </button>
      </div>
    </div>
    <div class="days me-10 pt-2 text-center text-meta text-dimmed tabular-nums max-md:text-xs" aria-hidden="true">
      <span v-for="n in daysInMonth" :key="n" :class="[current && Number(current.day.slice(8)) === n ? 'text-default' : n !== 1 && n % 5 && 'max-lg:invisible']">{{ n }}</span>
    </div>
  </section>
</template>

<style scoped>
.days {
  display: grid;
  grid-template-columns: repeat(var(--days), minmax(0, 1fr));
}
.plot { height: 260px; padding-right: 40px; }
.tick { position: absolute; left: 0; right: 0; bottom: calc(100% * var(--at)); height: 0; line-height: 0; text-align: right; font-size: 12px; font-variant-numeric: tabular-nums; color: var(--ui-text-dimmed); pointer-events: none; }
.tick::before { content: ""; position: absolute; left: 0; right: 40px; top: 0; border-top: 1px solid var(--color-line); }
</style>
