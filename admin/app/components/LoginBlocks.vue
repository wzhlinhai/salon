<script setup lang="ts">
// 登录页左边的「此刻」：日期、钟点，下面一张一天的排班。竖线停在现在，过了的变灰、正在做的是蓝、还没到的淡蓝，跟着真的时间走。
// 排班是画的，没有人名和真数据；钟点以外读屏跳过。
const OPEN = 9 * 60
const CLOSE = 22 * 60
// 每行一位发型师：[从几点, 做多久]，单位小时。
const rows = [
  [[9.5, 1], [11, 2.5], [14.5, 1], [16, 3], [19.75, 1]],
  [[10, 2], [13, 1], [14.75, 2.25], [18, 1.5]],
  [[9.25, 0.75], [10.75, 1.25], [12.75, 3], [16.5, 1], [18.25, 2.5]],
  [[11.5, 1], [13.25, 1.5], [15.5, 2], [18.5, 1], [20, 1.25]],
  [[10.25, 3], [14, 1], [15.75, 1.25], [17.75, 2.25]],
  [[9.75, 1], [12, 1.5], [14.25, 2.75], [17.5, 1], [19.25, 1.5]]
]

const now = ref(storeClock(new Date()))
const timer = setInterval(() => {
  now.value = storeClock(new Date())
}, 5000)
onBeforeUnmount(() => clearInterval(timer))

const pct = (minutes: number) => `${(minutes - OPEN) / (CLOSE - OPEN) * 100}%`
const blocks = computed(() => rows.map(row => row.map(([from, long]) => {
  const start = from! * 60
  const end = start + long! * 60
  const tone = end <= now.value.minutes ? 'bg-settled' : start <= now.value.minutes ? 'bg-serving' : 'bg-booked'
  return { tone, style: { left: pct(start), width: `calc(${long! * 60 / (CLOSE - OPEN) * 100}% - 3px)` } }
})))
const open = computed(() => now.value.minutes > OPEN && now.value.minutes < CLOSE)
</script>

<template>
  <div class="flex flex-col justify-between gap-12 bg-side px-(--gutter) py-10 lg:p-16 min-[1700px]:p-18!">
    <div>
      <p class="text-lead text-muted">{{ shortDate(now.day) }} {{ weekdayOf(now.day) }}</p>
      <p class="clock" data-testid="login-clock">{{ now.time }}</p>
    </div>
    <div class="relative space-y-2 max-lg:hidden" aria-hidden="true">
      <div v-for="(row, y) in blocks" :key="y" class="relative h-[clamp(36px,6.4dvh,64px)] rounded-md bg-page">
        <i v-for="(block, i) in row" :key="i" class="absolute inset-y-0 rounded-md transition-colors duration-1000" :class="block.tone" :style="block.style" />
      </div>
      <i v-if="open" class="absolute -inset-y-3 w-px bg-now" :style="{ left: pct(now.minutes) }" />
    </div>
  </div>
</template>

<style scoped>
.clock { margin-inline-start: -0.04em; font-family: var(--font-display); font-size: var(--text-clock); font-weight: 600; line-height: 1.1; letter-spacing: -0.02em; }
</style>
