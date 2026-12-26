<script setup lang="ts">
// 报表顶栏（DESIGN.md 报表）：左边按日 / 按月，右边一个范围按钮写着现在查的是哪段，点开弹层里挑快捷范围或自己填起止；
// 范围超限或填错时在下面写一句为什么不查。dayOnly：接口只按营业日查的报表（员工业绩）不出按日 / 按月切换。
import type { Granularity, ReportRange } from '~/utils/report'

const props = defineProps<{ today: string, dayOnly?: boolean }>()
const range = defineModel<ReportRange>({ required: true })

const open = ref(false)
const granularityItems: { label: string, key: Granularity }[] = [{ label: '按日', key: 'day' }, { label: '按月', key: 'month' }]
const granularity = computed({
  get: () => range.value.granularity,
  set: value => (range.value = switchGranularity(range.value, value, props.today))
})
const presets = computed(() => rangePresets(range.value.granularity, props.today))
const preset = computed(() => presetOf(range.value, props.today))
const problem = computed(() => rangeProblem(range.value, props.dayOnly))
const month = computed(() => range.value.granularity === 'month')

// 按钮上的起止：今年的日子省掉年份，月份照写。
const span = computed(() => {
  const { from, to } = range.value
  const short = (v: string) => (!month.value && v.slice(0, 4) === props.today.slice(0, 4) ? v.slice(5) : v)
  if (!from || !to) return '自定义'
  return from === to ? short(from) : `${short(from)} 至 ${short(to)}`
})

const earlier = computed(() => stepRange(range.value, -1, props.today))
const later = computed(() => stepRange(range.value, 1, props.today))

function choose(value: ReportRange) {
  range.value = value
  open.value = false
}

function setFrom(value: string) {
  range.value = { ...range.value, from: value }
}

function setTo(value: string) {
  range.value = { ...range.value, to: value }
}
</script>

<template>
  <div data-testid="report-range">
    <PageActions>
      <div class="flex flex-wrap items-center gap-x-5 gap-y-2">
        <ViewTabs v-if="!dayOnly" v-model="granularity" :items="granularityItems" label="按日或按月" />
        <!-- 范围按钮两边「‹ ›」：本月、上月这类整月一下翻一个月，不用点开弹层。 -->
        <div class="flex min-w-0 items-center gap-1">
          <UButton color="neutral" variant="link" square icon="i-lucide-chevron-left" class="hover:bg-fill" aria-label="上一期" data-testid="range-earlier" :disabled="!earlier" @click="earlier && choose(earlier)" />
          <UPopover v-model:open="open" :content="{ align: 'end', sideOffset: 4 }">
            <button
              type="button"
              class="inline-flex h-8 max-w-full items-center gap-2 rounded-full bg-fill px-3.5 text-sm transition-colors hover:bg-fill-hover data-[state=open]:bg-fill-hover"
              aria-label="统计区间"
              data-testid="range-trigger"
            >
              <span v-if="preset" class="font-medium">{{ preset }}</span>
              <span class="truncate tabular-nums" :class="preset ? 'text-muted' : 'font-medium'">{{ span }}</span>
            </button>
            <template #content>
              <div class="w-72 p-2 text-sm" data-testid="range-popover">
                <ul role="group" aria-label="快捷范围">
                  <li v-for="p in presets" :key="p.label">
                    <button
                      type="button"
                      class="flex w-full items-center gap-2 h-8 rounded-md px-3 text-start transition-colors"
                      :class="preset === p.label ? 'bg-page font-medium shadow-picked' : 'hover:bg-page'"
                      :aria-pressed="preset === p.label"
                      @click="choose(p.range)"
                    >
                      <span class="flex-1">{{ p.label }}</span>
                    </button>
                  </li>
                </ul>
                <div class="px-3 pt-3 pb-2">
                  <p class="mb-2 text-meta text-muted">自定义</p>
                  <div class="flex items-center gap-2">
                    <DateInput :key="`from-${range.granularity}`" :model-value="range.from" :month="month" :max="today" size="sm" class="min-w-0 flex-1" aria-label="开始" @update:model-value="setFrom" />
                    <span class="text-meta text-muted">至</span>
                    <DateInput :key="`to-${range.granularity}`" :model-value="range.to" :month="month" :max="today" size="sm" class="min-w-0 flex-1" aria-label="结束" @update:model-value="setTo" />
                  </div>
                </div>
              </div>
            </template>
          </UPopover>
          <UButton color="neutral" variant="link" square icon="i-lucide-chevron-right" class="hover:bg-fill" aria-label="下一期" data-testid="range-later" :disabled="!later" @click="later && choose(later)" />
        </div>
      </div>
    </PageActions>
    <p v-if="problem" class="text-meta" data-testid="range-problem">{{ problem }}</p>
  </div>
</template>
