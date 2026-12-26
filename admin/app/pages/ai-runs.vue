<script setup lang="ts">
import type { components } from '~/utils/api'
import { LOG_PAGE_SIZE } from '~/utils/paging'
import { END_REASONS, RUN_STATUS_LABELS, endReasonLabel, runCostText, runEventLabel, runPlanText, runTitle, runUsageText } from '~/utils/aiRuns'

// AI 运行记录（工单 #462）：门店 AI 和本人的 AI 每次被事情叫起来做了什么。
// 列表一行一次运行：为了什么事、现在什么状态、出没出错、计划做到哪；点开从右侧滑出这一次的经过。
// 范围规则同 AI 记忆：门店的只有老板能看，「我的」只有本人能看。员工和 AI 的对话在对话页看，不在这里。
definePageMeta({ title: 'AI 运行记录' })

type Schema = components['schemas']
type Run = Schema['AIRun']
type Detail = Schema['AIRunDetail']
type Step = Schema['AIRunStep']
type Scope = 'store' | 'me'

const api = useApi()
const toast = useToast()
const { me } = useMe()

const owner = computed(() => !!me.value?.is_owner)
const scope = ref<Scope>('me')
const tabs = [
  { key: 'store' as const, label: '门店' },
  { key: 'me' as const, label: '个人' }
]

// 游标是上一页最后一条的 updated_at 和 id：useCursorList 只给 id，按 id 在已读到的里找回 updated_at。
const runs: ReturnType<typeof useCursorList<Run>> = useCursorList<Run>(async (beforeId): Promise<{ data?: Run[], error?: unknown }> => {
  const last: Run | undefined = beforeId ? runs.items.value.find(run => run.id === beforeId) : undefined
  const { data, error } = await api.POST('/api/ops/list_ai_runs', {
    body: { scope: scope.value, limit: LOG_PAGE_SIZE, ...(last ? { before_id: last.id, before_updated_at: last.updated_at } : {}) }
  })
  return { data: data?.runs, error }
}, { inlineError: true })
const { items, hasMore, loading, error: loadError } = runs
const loaded = ref(false)

async function load() {
  loaded.value = false
  void loadEnds()
  await runs.reload()
  loaded.value = true
}

// 最近 7 个营业日每次运行怎么结束的（工单 #495）：看护栏有没有起作用；读不出来不挡列表，只是不显示。
const ends = ref<Schema['AIRunEndDay'][]>([])
const endsGuard = useRequestGuard()

async function loadEnds() {
  const current = endsGuard.next()
  ends.value = []
  const { data } = await api.POST('/api/ops/ai_run_end_summary', { body: { scope: scope.value } })
  if (!current() || !data) return
  ends.value = [...data.days].reverse()
}

// 只列出现过的结束原因，没有一次运行时整块不显示。
const endColumns = computed(() => END_REASONS.filter(reason => ends.value.some(day => (day.reasons[reason] ?? 0) > 0)))

watch(scope, () => {
  detailOpen.value = false
  void load()
})

// 老板先看门店的：改范围会由上面的 watch 去读，不再另读一次。
onMounted(() => {
  if (owner.value) scope.value = 'store'
  else void load()
})

const statusTag: Record<string, string> = { waiting: 'bg-tag-yellow', closed: 'bg-tag-gray' }

function runMeta(run: Run) {
  return [
    run.events.count ? `${run.events.count} 个事件` : '',
    runPlanText(run.plan),
    run.end_reason && run.end_reason !== 'natural' ? endReasonLabel(run.end_reason) : '',
    runCostText(run.usage)
  ].filter(Boolean).join('，')
}

// 详情：换一次运行或换范围时，上一次还没回来的结果作废。
const detailOpen = ref(false)
const selected = ref<Run>()
const detail = ref<Detail>()
const detailError = ref('')
const detailGuard = useRequestGuard()
// 存档的工具结果全文，按 tool_call_id 存；换一次运行时清掉。
const fullResults = ref<Record<string, string>>({})
const fullLoading = ref<Record<string, boolean>>({})

async function openDetail(run: Run) {
  selected.value = run
  detail.value = undefined
  detailError.value = ''
  fullResults.value = {}
  fullLoading.value = {}
  detailOpen.value = true
  const current = detailGuard.next()
  const { data, error } = await api.POST('/api/ops/get_ai_run', { body: { scope: scope.value, id: run.id } })
  if (!current()) return
  if (data) detail.value = data
  else detailError.value = errorText(error)
}

async function loadFull(step: Step) {
  const run = selected.value
  if (!run || fullLoading.value[step.tool_call_id]) return
  const current = detailGuard.hold()
  fullLoading.value[step.tool_call_id] = true
  try {
    const { data, error } = await api.POST('/api/ops/get_ai_run_tool_result', { body: { scope: scope.value, run_id: run.id, tool_call_id: step.tool_call_id } })
    if (!current()) return
    if (!data) {
      toast.add({ title: errorText(error), color: 'error' })
      return
    }
    fullResults.value[step.tool_call_id] = data.content
  } finally {
    if (current()) fullLoading.value[step.tool_call_id] = false
  }
}

const stepLabels: Record<Step['role'], string> = { user: '任务', assistant: 'AI', tool: '工具结果', notice: '提醒' }

// 每次工具调用成没成（工单 #490）：按调用编号找错误文字，失败的在「用了 X」旁标红、展开看得到错误；没失败的不显示什么。
const failedCalls = computed(() => new Map((detail.value?.tool_calls ?? []).filter(call => call.failed).map(call => [call.tool_call_id, call.error])))
const toolCallCount = computed(() => detail.value?.tool_calls?.length ?? 0)
const eventStatusLabels: Record<string, string> = { pending: '排队中', running: '执行中', done: '已完成', failed: '失败' }
const subRunStatusLabels: Record<string, string> = { running: '执行中', done: '已完成', failed: '失败' }

function prettyPayload(payload: unknown) {
  return typeof payload === 'string' ? payload : JSON.stringify(payload, null, 2)
}
</script>

<template>
  <div class="space-y-6">
    <ViewTabs v-if="owner" v-model="scope" :items="tabs" label="AI 类型" testid="runs-scope" />

    <div class="items-start" :class="endColumns.length ? 'home-two' : ''">
      <ListView :loading="!loaded && !loadError" :error="loadError" :empty="!items.length" error-title="运行记录加载失败" empty-title="暂无运行记录" @retry="load()">
        <section data-testid="runs-list">
          <h2 class="text-lead font-semibold">运行记录</h2>
          <ul class="mt-1">
            <li v-for="run in items" :key="run.id" :data-run="run.id">
              <button type="button" class="-mx-3 flex w-[calc(100%+24px)] items-start gap-3 border-b border-line px-3 py-3 text-start hover:bg-row-hover" @click="openDetail(run)">
                <span class="min-w-0 flex-1">
                  <span class="flex items-center gap-2 text-base font-medium">
                    <span class="min-w-0 truncate" data-testid="run-title">{{ runTitle(run) }}</span>
                    <span v-if="run.last_error" class="tag bg-tag-red shrink-0" data-testid="run-failed">有错误</span>
                  </span>
                  <span v-if="run.status === 'waiting' && run.waiting_for" class="mt-0.5 block truncate text-meta text-muted" data-testid="run-waiting">等待：{{ run.waiting_for }}</span>
                  <span v-else-if="run.last_error" class="mt-0.5 block truncate text-meta text-muted" data-testid="run-error">{{ run.last_error }}</span>
                  <span v-if="runMeta(run)" class="mt-0.5 block text-meta text-dimmed tabular-nums" data-testid="run-meta">{{ runMeta(run) }}</span>
                </span>
                <span class="flex shrink-0 flex-col items-end gap-1">
                  <span v-if="statusTag[run.status]" class="tag" :class="statusTag[run.status]" data-testid="run-status">{{ RUN_STATUS_LABELS[run.status] }}</span>
                  <span v-else class="text-meta font-semibold" data-testid="run-status">{{ RUN_STATUS_LABELS[run.status] }}</span>
                  <span class="text-meta text-muted tabular-nums">{{ formatStamp(run.updated_at) }}</span>
                </span>
              </button>
            </li>
          </ul>
          <UButton v-if="hasMore" :loading="loading" size="sm" color="neutral" variant="ghost" class="mt-2" data-testid="runs-more" @click="runs.loadMore">加载更多</UButton>
        </section>
      </ListView>
      <section v-if="endColumns.length" data-testid="runs-ends">
        <h2 class="text-lead font-semibold">近 7 天结束方式</h2>
        <div class="-mx-3 overflow-x-auto px-3">
          <table class="roster">
            <thead class="text-left">
              <tr>
                <th scope="col">营业日</th>
                <th v-for="reason in endColumns" :key="reason" scope="col" class="text-right">{{ endReasonLabel(reason) }}</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="day in ends" :key="day.day" :data-day="day.day">
                <td class="tabular-nums whitespace-nowrap">{{ day.day }}</td>
                <td v-for="reason in endColumns" :key="reason" class="text-right tabular-nums" :data-reason="reason">{{ day.reasons[reason] ?? 0 }}</td>
              </tr>
            </tbody>
          </table>
        </div>
      </section>
    </div>

    <USlideover v-model:open="detailOpen" :modal="false" side="right" :title="selected ? runTitle(selected) : ''" :ui="{ content: 'max-w-2xl' }">
      <template #body>
        <p v-if="detailError" class="text-sm text-muted" data-testid="run-detail-error">{{ detailError }}</p>
        <ListSkeleton v-else-if="!detail" :rows="4" />
        <div v-else class="space-y-8" data-testid="run-detail">
          <p class="text-sm">
            <span v-if="detail.run.status === 'waiting' && detail.run.waiting_for" class="font-medium" data-testid="run-detail-status">等待：{{ detail.run.waiting_for }}</span>
            <span v-else class="font-medium" data-testid="run-detail-status">{{ RUN_STATUS_LABELS[detail.run.status] }}</span>
            <span v-if="detail.run.end_reason" class="block text-muted" data-testid="run-detail-end">最近结束方式：{{ endReasonLabel(detail.run.end_reason) }}</span>
            <span v-if="detail.run.last_error" class="block text-error" data-testid="run-detail-failure">错误：{{ detail.run.last_error }}</span>
            <span v-if="toolCallCount" class="block text-muted tabular-nums" data-testid="run-detail-tools">调用 {{ toolCallCount }} 次工具<template v-if="failedCalls.size">，<span class="text-error">{{ failedCalls.size }} 次失败</span></template></span>
            <span v-if="runUsageText(detail.run.usage)" class="block text-muted tabular-nums" data-testid="run-detail-usage">{{ runUsageText(detail.run.usage) }}</span>
            <span v-if="detail.verify.rejects" class="block text-muted" data-testid="run-detail-verify">收尾校验未通过 {{ detail.verify.rejects }} 次<template v-if="detail.verify.last_reason">，最近一次：{{ detail.verify.last_reason }}</template></span>
          </p>

          <section v-if="detail.plan.length" data-testid="run-detail-plan">
            <h2 class="sec">计划<span class="ms-auto font-normal text-dimmed tabular-nums">{{ runPlanText(detail.run.plan) }}</span></h2>
            <ul class="space-y-1 text-sm">
              <li v-for="(item, index) in detail.plan" :key="index" class="flex items-start gap-2">
                <UIcon :name="item.status === 'done' ? 'i-lucide-circle-check' : item.status === 'in_progress' ? 'i-lucide-circle-dot' : 'i-lucide-circle'" class="mt-0.5 size-4 shrink-0 text-muted" aria-hidden="true" />
                <span :class="item.status === 'done' ? 'text-muted line-through' : ''">{{ item.step }}</span>
              </li>
            </ul>
          </section>

          <section data-testid="run-detail-steps">
            <h2 class="sec">执行过程</h2>
            <ol class="space-y-3">
              <li v-for="(step, index) in detail.steps" :key="index" class="text-sm" :data-step-role="step.role">
                <p class="text-meta text-muted">{{ stepLabels[step.role] }}<span v-if="step.role === 'tool' && failedCalls.has(step.tool_call_id)" class="tag bg-tag-red ms-2" data-testid="run-step-failed">失败</span></p>
                <pre v-if="step.text" class="whitespace-pre-wrap break-words font-sans text-pretty" :class="step.role === 'notice' ? 'text-muted' : ''">{{ step.role === 'tool' && fullResults[step.tool_call_id] !== undefined ? fullResults[step.tool_call_id] : step.text }}</pre>
                <UButton
                  v-if="step.role === 'tool' && step.archived && fullResults[step.tool_call_id] === undefined"
                  size="xs"
                  color="neutral"
                  variant="ghost"
                  :loading="fullLoading[step.tool_call_id]"
                  data-testid="run-step-full"
                  @click="loadFull(step)"
                >
                  仅显示开头，查看全文
                </UButton>
                <details v-for="call in step.tool_calls" :key="call.id" class="mt-1">
                  <summary class="cursor-pointer text-muted">调用 <span class="font-mono">{{ call.name }}</span><span v-if="failedCalls.has(call.id)" class="tag bg-tag-red ms-2" data-testid="run-call-failed">失败</span></summary>
                  <p v-if="failedCalls.has(call.id)" class="mt-1 whitespace-pre-wrap break-words text-error" data-testid="run-call-error">{{ failedCalls.get(call.id) }}</p>
                  <pre class="mt-1 whitespace-pre-wrap break-all rounded-md bg-elevated p-2 font-mono text-meta">{{ prettyArguments(call.arguments) }}</pre>
                </details>
              </li>
            </ol>
          </section>

          <section v-if="detail.subruns.length" data-testid="run-detail-subruns">
            <h2 class="sec">子任务</h2>
            <ul class="row-list text-sm">
              <li v-for="sub in detail.subruns" :key="sub.parent_tool_call_id" class="space-y-1 py-2">
                <p class="flex gap-2"><span class="min-w-0 flex-1">{{ sub.task }}</span><span class="shrink-0 text-meta text-muted">{{ subRunStatusLabels[sub.status] ?? sub.status }}</span></p>
                <p v-if="sub.conclusion" class="whitespace-pre-wrap text-muted">{{ sub.conclusion }}</p>
              </li>
            </ul>
          </section>

          <section data-testid="run-detail-events">
            <h2 class="sec">触发事件</h2>
            <ul class="row-list text-sm">
              <li v-for="event in detail.events" :key="event.id" class="py-2">
                <details>
                  <summary class="flex cursor-pointer items-center gap-3">
                    <span class="min-w-0 flex-1 truncate">{{ runEventLabel(event.kind) }}</span>
                    <span v-if="event.status === 'failed'" class="tag bg-tag-red shrink-0">失败</span>
                    <span v-else class="shrink-0 text-meta text-muted">{{ eventStatusLabels[event.status] ?? event.status }}</span>
                    <span class="shrink-0 text-meta text-muted tabular-nums">{{ formatStamp(event.created_at) }}</span>
                  </summary>
                  <p v-if="event.last_error" class="mt-1 text-error">{{ event.last_error }}</p>
                  <pre class="mt-1 whitespace-pre-wrap break-all rounded-md bg-elevated p-2 font-mono text-meta">{{ prettyPayload(event.payload) }}</pre>
                </details>
              </li>
            </ul>
          </section>
        </div>
      </template>
    </USlideover>
  </div>
</template>
