<script setup lang="ts">
// 近 31 天里还没日结的日子，点一天过去对账。没有就整块不出现。
const props = defineProps<{ today: string, day: string, refreshKey: number }>()
const emit = defineEmits<{ go: [day: string] }>()

const SHORT = 3
const api = useApi()
const days = ref<string[]>([])
const failed = ref('')
const all = ref(false)
const action = useGuardedAction()
const kept = useKept('cashier-pending', { days }, () => [props.today])

async function load() {
  failed.value = ''
  await action.run(async (current) => {
    const { data, error } = await fetchPendingDays(api, props.today)
    if (!current()) return
    if (data) {
      days.value = data
      kept.save()
      return
    }
    kept.drop()
    failed.value = errorText(error)
  })
}

onMounted(load)
watch(() => props.refreshKey, load)
const others = computed(() => days.value.filter(d => d !== props.day))
// 只多出一天就直接列出来，不为一行放「展开」。
const long = computed(() => others.value.length > SHORT + 1)
</script>

<template>
  <LoadError v-if="failed" whole title="未日结的日子加载失败" :hint="failed" @retry="load()" />
  <BoxSection v-else-if="others.length" rows :title="day === today ? '未日结' : '其他未日结'" data-testid="pending-days">
    <template #aside>{{ others.length }} 天</template>
    <ul class="row-list [--row-inset:12px]">
      <li v-for="d in all || !long ? others : others.slice(0, SHORT)" :key="d" class="-mx-3">
        <button type="button" class="flex min-h-11 w-full items-center justify-between rounded-md px-3 text-base hover:bg-row-hover" :data-pending-day="d" @click="emit('go', d)"><span class="tabular-nums">{{ shortDate(d) }}<span class="ms-2 text-dimmed">{{ weekdayOf(d) }}</span></span><UIcon name="i-lucide-chevron-right" class="size-4 text-dimmed" aria-hidden="true" /></button>
      </li>
    </ul>
    <ShowAll v-model="all" :total="others.length" :short="SHORT + 1" unit="天" />
  </BoxSection>
</template>
