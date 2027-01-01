<script setup lang="ts">
import { alertSince, alertText, draftRows, fillRows, operationName, resultFigures, secondsText, unused, type AiResults } from '~/utils/aiResults'

// AI 成效：AI 起的草稿有多少被采纳，一句话能不能办成，哪类事常被拒绝或撤回，只读。
const api = useApi()
const SHORT = 10
const RANGES = [{ key: '7', label: '近 7 天' }, { key: '30', label: '近 30 天' }, { key: '90', label: '近 90 天' }] as const
const range = ref<typeof RANGES[number]['key']>('7')
const results = ref<AiResults | null>(null)
const showAll = ref(false)
const { error, load } = usePageLoad({
  fetch: () => [api.POST('/api/ops/get_ai_health_metrics', { body: { days: Number(range.value) } })],
  apply: ([result]) => {
    results.value = result.data!
  },
  hasData: () => !!results.value
})
onMounted(load)
// 换了天数，旧数不能留着冒充新的那一段。
watch(range, () => {
  results.value = null
  showAll.value = false
  void load()
})

const rank = (rows: { label: string, value: number }[]) => rows.map(r => ({ key: r.label, name: r.label, value: r.value, display: `${countText(r.value)} 次` }))
const operations = computed(() => results.value?.execution.by_operation ?? [])
const speed = computed(() => {
  const l = results.value?.latency_and_cost
  return l
    ? [
        { label: '开始回复，一般要', text: secondsText(l.first_reply_p50_ms) },
        { label: '开始回复，慢的时候', text: secondsText(l.first_reply_p90_ms) },
        { label: '整段答完，一般要', text: secondsText(l.total_p50_ms) }
      ].filter(row => row.text)
    : []
})
</script>

<template>
  <div data-testid="ai-results">
    <SettingsHead title="AI 成效">
      <ViewTabs v-model="range" track label="统计时间" testid="ai-results-range" :items="[...RANGES]" />
    </SettingsHead>
    <LoadError v-if="error" title="AI 成效加载失败" :hint="error" @retry="load()" />
    <div v-else class="space-y-6">
      <BoxSection v-if="results?.active_alerts.length" title="需要留意" sub data-testid="ai-results-alerts">
        <ul class="space-y-3"><li v-for="alert in results.active_alerts" :key="alert.kind" class="flex flex-wrap items-baseline gap-x-4"><span class="text-pretty">{{ alertText(alert) }}</span><span class="text-meta whitespace-nowrap text-muted tabular-nums">{{ alertSince(alert) }}</span></li></ul>
      </BoxSection>
      <EmptyState v-if="results && unused(results)" title="这段时间还没有人用过 AI" />
      <template v-else>
        <FigureStrip :items="results ? resultFigures(results) : undefined" />
        <ListSkeleton v-if="!results" />
        <template v-else>
          <div class="grid items-start gap-6 lg:grid-cols-2">
            <BoxSection v-if="results.execution.drafts_total" title="草稿最后怎样了" sub data-testid="ai-results-drafts">
              <template #aside>共 {{ countText(results.execution.drafts_total) }} 份</template>
              <ReportRank class="mt-0!" :rows="rank(draftRows(results)).map(r => ({ ...r, display: r.display.replace('次', '份') }))" />
            </BoxSection>
            <BoxSection v-if="results.slotfill.total" title="一句话交代的事" sub data-testid="ai-results-fills">
              <template #aside>共 {{ countText(results.slotfill.total) }} 次</template>
              <ReportRank class="mt-0!" :rows="rank(fillRows(results))" />
            </BoxSection>
          </div>
          <BoxSection v-if="operations.length" title="各类事" flush sub data-testid="ai-results-operations">
            <div class="overflow-x-auto">
              <table class="roster lines">
                <thead>
                  <tr>
                    <th scope="col">事情</th>
                    <th v-for="label in ['原样确认', '改后确认', '被拒绝', '过期', '直接做', '又撤回']" :key="label" scope="col" class="text-right">{{ label }}</th>
                  </tr>
                </thead>
                <tbody>
                  <tr v-for="o in showAll ? operations : operations.slice(0, SHORT)" :key="o.operation" :data-operation="o.operation">
                    <td class="font-medium whitespace-nowrap">{{ operationName(o.operation) }}</td>
                    <td v-for="(n, i) in [o.confirmed, o.confirmed_modified, o.rejected, o.expired, o.direct, o.undone]" :key="i" class="text-right" :class="!n && 'text-dimmed'">{{ countText(n) }}</td>
                  </tr>
                </tbody>
              </table>
            </div>
            <div class="px-5 pb-2 empty:hidden"><ShowAll v-model="showAll" :total="operations.length" :short="SHORT" unit="类" /></div>
          </BoxSection>
          <BoxSection v-if="speed.length" title="回复速度" sub data-testid="ai-results-speed">
            <template #aside>对话 {{ countText(results.execution.chat_turns) }} 轮</template>
            <dl class="grid grid-cols-3 gap-6"><div v-for="row in speed" :key="row.label"><dt class="text-meta text-muted">{{ row.label }}</dt><dd class="text-figure font-medium tabular-nums">{{ row.text }}</dd></div></dl>
          </BoxSection>
        </template>
      </template>
    </div>
  </div>
</template>
