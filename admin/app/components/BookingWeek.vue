<script setup lang="ts">
import { businessDayOf } from '~/utils/bookingBoard'

// 正在看的这天往后七天，每天约了几位；点一下换到那天。
const props = defineProps<{ day: string, dayEnd: string, inScope: (staffId: string) => boolean }>()
const emit = defineEmits<{ pick: [day: string] }>()

const api = useApi()
const guard = useRequestGuard()
const counts = ref<Record<string, number> | null>(null)
const kept = useKept('booking-week', { counts }, () => [props.day])
const days = computed(() => Array.from({ length: 7 }, (_, i) => addDays(props.day, i + 1)))

async function load() {
  const current = guard.next()
  const { data } = await api.POST('/api/ops/list_appointments', { body: { from: days.value[0]!, to: days.value[6]! } })
  if (!current()) return
  if (!data) return kept.drop()
  const out = Object.fromEntries(days.value.map(day => [day, 0]))
  for (const entry of data.entries) {
    if (entry.kind !== 'appointment' || entry.status === 'cancelled' || !props.inScope(entry.staff.id)) continue
    const day = businessDayOf(entry.starts_at, props.dayEnd)
    if (day in out) out[day]!++
  }
  counts.value = out
  kept.save()
}

watch(() => props.day, () => {
  counts.value = null
  void load()
})
void load()
onDataChanged(['appointments'], () => void load())
</script>

<template>
  <section class="ruled" data-testid="booking-week">
    <h2 class="text-lead font-semibold">接下来一周</h2>
    <div class="week mt-1 tabular-nums">
      <button v-for="date in days" :key="date" type="button" class="rounded-card px-4 py-3 text-start transition-colors hover:bg-row-hover" @click="emit('pick', date)">
        <span class="block text-sm text-dimmed">{{ weekdayOf(date) }}</span>
        <b class="my-1 block text-title" :class="counts?.[date] ? 'font-semibold' : 'font-normal text-dimmed'">{{ counts ? counts[date] : '–' }}</b>
        <span class="block text-sm whitespace-nowrap text-dimmed">{{ shortDate(date) }}</span>
      </button>
    </div>
  </section>
</template>

<style scoped>
.week { display: grid; grid-template-columns: repeat(7, minmax(0, 1fr)); margin-inline: -16px; }
@media (width < 60rem) { .week { grid-template-columns: repeat(auto-fill, minmax(112px, 1fr)); } }
</style>
