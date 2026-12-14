<script setup lang="ts">
import type { components } from '~/utils/api'

// AI 用量（#405）：本店近 7 个营业日的模型调用次数、token、缓存命中率和估算花费，只读。
// 花费只在后端算得出时显示（没配单价时为空，整列不出）。
type Summary = components['schemas']['UsageSummary']
type Figures = components['schemas']['UsageFigures']

const api = useApi()
const summary = ref<Summary | null>(null)
const error = ref('')
const loading = ref(false)

async function load() {
  loading.value = true
  const { data, error: e } = await api.POST('/api/ops/ai_usage_summary', { body: {} })
  loading.value = false
  if (e || !data) {
    error.value = errorText(e)
    return
  }
  error.value = ''
  summary.value = data
}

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
    <h2 class="sec">AI 用量</h2>
    <p class="mb-2 text-meta text-muted text-pretty">近 7 个营业日 AI 调用模型的次数和 token；没返回用量的调用只计次数。</p>
    <div v-if="error" class="flex items-center gap-2 text-sm">
      <span class="text-error">{{ error }}</span>
      <UButton size="sm" color="neutral" variant="ghost" :loading="loading" @click="load">重试</UButton>
    </div>
    <div v-else-if="summary" class="overflow-x-auto">
      <table class="data-table">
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
