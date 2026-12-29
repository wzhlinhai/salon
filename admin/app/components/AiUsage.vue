<script setup lang="ts">
import type { components } from '~/utils/api'

// AI 用量（#405）：本店近 7 个营业日的模型调用次数、token、缓存命中率和估算花费，只读。
// 花费只在后端算得出时显示（没配单价时为空，整列不出）。
type Summary = components['schemas']['UsageSummary']
type Figures = components['schemas']['UsageFigures']

const api = useApi()
const summary = ref<Summary | null>(null)
const { loading, error, load } = usePageLoad({
  fetch: () => [api.POST('/api/ops/ai_usage_summary', { body: {} })],
  apply: ([result]) => {
    summary.value = result.data!
  },
  hasData: () => !!summary.value
})

onMounted(load)

const showCost = computed(() => !!summary.value && [summary.value.total, ...summary.value.days].some(f => f.estimated_cost != null))

const tokenFormat = new Intl.NumberFormat('zh-CN')

function tokens(n: number): string {
  return tokenFormat.format(n)
}

function rate(f: Figures): string {
  return f.cache_hit_rate == null ? '—' : `${Math.round(f.cache_hit_rate * 100)}%`
}

function cost(f: Figures): string {
  return f.estimated_cost == null ? '—' : `¥${f.estimated_cost}`
}
</script>

<template>
  <section data-setting="ai_usage">
    <h3 class="mb-1 text-lead font-semibold">AI 用量（近 7 个营业日）</h3>
    <LoadError v-if="error" title="AI 用量加载失败" :hint="error" @retry="load()" />
    <ListSkeleton v-else-if="loading" :rows="3" />
    <div v-else-if="summary" class="-mx-2 overflow-x-auto">
      <table class="data-table w-full">
        <thead class="text-left">
          <tr>
            <th scope="col" class="whitespace-nowrap">营业日</th>
            <th scope="col" class="text-right whitespace-nowrap">调用</th>
            <th scope="col" class="text-right whitespace-nowrap">失败</th>
            <th scope="col" class="text-right whitespace-nowrap">输入 token</th>
            <th scope="col" class="text-right whitespace-nowrap">缓存命中</th>
            <th scope="col" class="text-right whitespace-nowrap">输出 token</th>
            <th v-if="showCost" scope="col" class="text-right whitespace-nowrap">估算花费</th>
          </tr>
        </thead>
        <tbody>
          <tr v-for="d in summary.days" :key="d.day">
            <td class="tabular-nums whitespace-nowrap">{{ d.day }}</td>
            <td class="text-right tabular-nums">{{ d.calls }}</td>
            <td class="text-right tabular-nums">{{ d.failures }}</td>
            <td class="text-right tabular-nums">{{ tokens(d.input_tokens) }}</td>
            <td class="text-right tabular-nums">{{ rate(d) }}</td>
            <td class="text-right tabular-nums">{{ tokens(d.output_tokens) }}</td>
            <td v-if="showCost" class="text-right tabular-nums">{{ cost(d) }}</td>
          </tr>
          <tr data-usage-total class="font-medium">
            <td>合计</td>
            <td class="text-right tabular-nums">{{ summary.total.calls }}</td>
            <td class="text-right tabular-nums">{{ summary.total.failures }}</td>
            <td class="text-right tabular-nums">{{ tokens(summary.total.input_tokens) }}</td>
            <td class="text-right tabular-nums">{{ rate(summary.total) }}</td>
            <td class="text-right tabular-nums">{{ tokens(summary.total.output_tokens) }}</td>
            <td v-if="showCost" class="text-right tabular-nums">{{ cost(summary.total) }}</td>
          </tr>
        </tbody>
      </table>
    </div>
  </section>
</template>
