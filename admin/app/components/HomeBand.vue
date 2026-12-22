<script setup lang="ts">
import { BAND_STATE_LABELS, dayBand } from '~/utils/dayBand'
import type { StoreDay } from '~/composables/useStoreDay'

// 首页的今日色带：一人一条，横轴是钟点。服务中的块像染膏上色一样，从左往右随时间变深；
// 颜色说的是状态，不是人。窄屏放不下，由下面的时间线代替。
const props = defineProps<{ date: string, day: StoreDay }>()
const { can } = useMe()
const NuxtLinkComponent = resolveComponent('NuxtLink')

const band = computed(() => dayBand(props.day.entries.value, props.day.walkIns.value, props.day.now.value, props.date, UNNAMED_CUSTOMER))

type Block = (typeof band.value.rows)[number]['blocks'][number]

function target(block: Block) {
  if (block.state === 'serving' && block.orderId && can('order.create')) return `/cashier?order=${block.orderId}`
  return '/bookings'
}

function label(block: Block) {
  return [block.title, block.detail, `${storeTime(block.startsAt)}–${storeTime(block.endsAt)}`, BAND_STATE_LABELS[block.state]].filter(Boolean).join(' · ')
}
</script>

<template>
  <section v-if="band.rows.length" class="hidden min-w-0 md:block" aria-label="今日排班色带" data-testid="home-band">
    <div class="band">
      <div class="relative col-start-2 h-6 text-xs text-muted tabular-nums" aria-hidden="true">
        <span v-for="hour in band.hours" :key="hour.label" class="absolute top-0" :style="{ left: `${hour.left}%` }">{{ hour.label }}</span>
      </div>
      <template v-for="row in band.rows" :key="row.staff.id">
        <p class="flex min-w-0 items-center pe-3 text-sm font-medium" :title="row.staff.name"><span class="truncate">{{ row.staff.name }}</span></p>
        <div class="track" :style="{ height: `${row.lanes * 36 + 8}px` }">
          <i v-for="hour in band.hours" :key="hour.label" class="hour" :style="{ left: `${hour.left}%` }" aria-hidden="true" />
          <component
            :is="NuxtLinkComponent"
            v-for="block in row.blocks"
            :key="block.key"
            :to="target(block)"
            class="block"
            :class="`block-${block.state}`"
            :style="{ 'left': `${block.left}%`, 'width': `calc(${block.width}% - 2px)`, 'top': `${block.lane * 36 + 4}px`, '--progress': `${block.progress}%` }"
            :data-state="block.state"
            :title="label(block)"
            :aria-label="label(block)"
          >
            <span class="truncate font-medium">{{ block.title }}</span>
            <span v-if="block.detail" class="truncate text-toned">{{ block.detail }}</span>
          </component>
          <i v-if="band.now !== null" class="now" :style="{ left: `${band.now}%` }" aria-hidden="true" />
        </div>
      </template>
    </div>
  </section>
</template>

<style scoped>
.band {
  display: grid;
  grid-template-columns: 5rem minmax(0, 1fr);
}
.track {
  position: relative;
  border-top: 1px solid var(--color-line);
}
.hour,
.now {
  position: absolute;
  top: 0;
  bottom: 0;
  width: 1px;
  background: var(--color-line);
  pointer-events: none;
}
.now {
  /* 压在块下面：服务中的块里，上色的边就是现在。 */
  width: 2px;
  margin-left: -1px;
  background: var(--color-wine);
}
.block {
  position: absolute;
  z-index: 1;
  display: flex;
  align-items: center;
  gap: 6px;
  height: 32px;
  padding-inline: 8px;
  overflow: hidden;
  border-radius: 6px;
  font-size: var(--text-meta);
  white-space: nowrap;
  background: var(--color-white);
  box-shadow: inset 0 0 0 1px var(--ui-border-accented);
}
.block:hover {
  box-shadow: inset 0 0 0 1px var(--color-ink);
}
.block-serving {
  background: linear-gradient(to right, var(--color-develop-on) var(--progress), var(--color-develop) var(--progress));
  box-shadow: none;
}
.block-done {
  color: var(--ui-text-muted);
  background: var(--ui-bg-elevated);
  box-shadow: none;
}
.block-late {
  background: var(--color-notice);
  box-shadow: inset 0 0 0 1px var(--color-ink-yellow);
}
.block-pending {
  box-shadow: none;
  outline: 1px dashed var(--ui-text-muted);
  outline-offset: -1px;
}
.block-missed {
  color: var(--ui-text-muted);
  text-decoration: line-through;
}
.block-hold {
  color: var(--ui-text-muted);
  background: var(--color-hatch);
  box-shadow: none;
}
.block:focus-visible {
  outline: 2px solid var(--color-wine);
  outline-offset: 1px;
}
</style>
