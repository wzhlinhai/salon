<script setup lang="ts">
import type { components } from '~/utils/api'

type Turn = components['schemas']['AIChatTurn']
type Detail = components['schemas']['AIChatTurnDetail']
type Step = components['schemas']['AIChatTraceStep']

// AI 面板右上角的「调用过程」（#639）：当前对话每一轮 AI 是怎么办的——员工的话、模型回复、每次工具调用的参数和结果。
// 给出了问题时排查用，平时不占眼。一轮展开时才取它的步骤；参数和结果默认折叠，失败的标红。
// 内容是真实的（店里的人本来就能看业务数据），全部按文本显示，不用 v-html：工具结果里可能有顾客备注。
const props = defineProps<{ conversationId: string }>()

const api = useApi()
const listGuard = useRequestGuard()

const open = ref(false)
const turns = ref<Turn[]>([])
const loading = ref(false)
const loadError = ref('')
const details = ref<Record<string, Detail>>({})
const detailErrors = ref<Record<string, string>>({})

const stepLabels: Record<Step['kind'], string> = {
  user: '员工',
  event: '系统转来',
  notice: '系统提示',
  reply: 'AI 回复',
  tool_call: '工具'
}

async function load() {
  const current = listGuard.next()
  loading.value = true
  loadError.value = ''
  details.value = {}
  detailErrors.value = {}
  try {
    const { data, error } = await api.POST('/api/ops/list_ai_chat_turns', { body: { conversation_id: props.conversationId } })
    if (!current()) return
    turns.value = data?.turns ?? []
    loadError.value = data ? '' : errorText(error)
  } catch (error) {
    if (current()) loadError.value = errorText(error)
  } finally {
    if (current()) loading.value = false
  }
}

// 换了对话或关上面板，之前的请求结果作废。
watch(open, (value) => {
  if (value) void load()
  else listGuard.invalidate()
})
watch(() => props.conversationId, () => {
  if (open.value) void load()
})
// 开着看的时候又说了一句：这一轮办完（不再发送中）就重取列表，不用关了再开。
const { sending } = useAiChat()
watch(sending, (value, before) => {
  if (open.value && before && !value) void load()
})

async function loadDetail(turn: Turn) {
  if (turn.expired || details.value[turn.id]) return
  const current = listGuard.hold()
  detailErrors.value[turn.id] = ''
  const { data, error } = await api.POST('/api/ops/get_ai_chat_turn', { body: { conversation_id: props.conversationId, id: turn.id } })
  if (!current()) return
  if (data) details.value[turn.id] = data
  else detailErrors.value[turn.id] = errorText(error)
}

function onToggle(event: Event, turn: Turn) {
  if ((event.target as HTMLDetailsElement).open) void loadDetail(turn)
}

function turnFacts(turn: Turn): string {
  const parts: string[] = []
  if (turn.duration_ms !== null && turn.duration_ms !== undefined) parts.push(turnDurationText(turn.duration_ms))
  if (turn.tool_calls) parts.push(`${turn.tool_calls} 次工具`)
  return parts.join(' · ')
}
</script>

<template>
  <UButton
    color="neutral"
    variant="ghost"
    size="sm"
    icon="i-lucide-list-tree"
    aria-label="调用过程"
    data-testid="ai-trace-open"
    @click="open = true"
  />
  <USlideover v-model:open="open" side="right" title="调用过程" description="这段对话每一轮 AI 怎么办的，保留 7 天" :ui="{ content: 'max-w-2xl' }">
    <template #body>
      <p v-if="loadError" class="text-sm text-muted" data-testid="ai-trace-error">{{ loadError }}</p>
      <ListSkeleton v-else-if="loading" :rows="3" />
      <p v-else-if="!turns.length" class="text-sm text-muted" data-testid="ai-trace-empty">这段对话还没有调用过程。</p>
      <ol v-else class="divide-y divide-default border-y border-default text-sm" data-testid="ai-trace-turns">
        <li v-for="turn in turns" :key="turn.id" class="py-2" data-testid="ai-trace-turn">
          <details @toggle="onToggle($event, turn)">
            <summary class="flex cursor-pointer items-center gap-3">
              <span class="shrink-0 tabular-nums">{{ formatStamp(turn.started_at) }}</span>
              <span class="min-w-0 flex-1 truncate text-meta text-muted tabular-nums">{{ turnFacts(turn) }}</span>
              <span v-if="turn.expired" class="shrink-0 text-meta text-muted">已过期</span>
              <span v-else-if="!turn.ok" class="tag bg-tag-red shrink-0" data-testid="ai-trace-turn-failed">没办成</span>
              <span v-else-if="turn.failed_tool_calls" class="tag bg-tag-red shrink-0" data-testid="ai-trace-turn-failed">{{ turn.failed_tool_calls }} 次工具失败</span>
            </summary>
            <div class="mt-3 space-y-3 ps-1">
              <p v-if="turn.expired" class="text-muted" data-testid="ai-trace-expired">调用过程已过期（只保留 7 天）。</p>
              <p v-else-if="detailErrors[turn.id]" class="text-muted">{{ detailErrors[turn.id] }}</p>
              <ListSkeleton v-else-if="!details[turn.id]" :rows="2" />
              <p v-else-if="details[turn.id]!.expired" class="text-muted" data-testid="ai-trace-expired">调用过程已过期（只保留 7 天）。</p>
              <template v-else>
                <p v-if="details[turn.id]!.turn.failure" class="text-error">出错：{{ details[turn.id]!.turn.failure }}</p>
                <ol class="space-y-3" data-testid="ai-trace-steps">
                  <li v-for="(step, index) in details[turn.id]!.steps" :key="index" :data-step-kind="step.kind">
                    <template v-if="step.kind === 'tool_call'">
                      <details data-testid="ai-trace-call">
                        <summary class="cursor-pointer text-muted">
                          用了 <span class="font-mono">{{ step.tool_name }}</span>
                          <span v-if="step.failed" class="tag bg-tag-red ms-2" data-testid="ai-trace-call-failed">失败</span>
                          <span v-else-if="!step.finished" class="ms-2 text-meta">没等到结果</span>
                        </summary>
                        <p class="mt-2 text-meta text-muted">参数</p>
                        <pre class="mt-1 whitespace-pre-wrap break-all rounded-md bg-elevated p-2 font-mono text-meta">{{ prettyArguments(step.arguments) }}</pre>
                        <template v-if="step.finished">
                          <p class="mt-2 text-meta text-muted">结果<template v-if="step.result_truncated">（太长，只存了开头一段）</template></p>
                          <pre class="mt-1 whitespace-pre-wrap break-all rounded-md bg-elevated p-2 font-mono text-meta" :class="step.failed ? 'text-error' : ''">{{ step.result }}</pre>
                        </template>
                      </details>
                    </template>
                    <template v-else>
                      <p class="text-meta text-muted">{{ stepLabels[step.kind] }}</p>
                      <pre class="whitespace-pre-wrap break-words font-sans text-pretty" :class="step.kind === 'notice' || step.kind === 'event' ? 'text-muted' : ''">{{ step.text }}</pre>
                    </template>
                  </li>
                </ol>
              </template>
            </div>
          </details>
        </li>
      </ol>
    </template>
  </USlideover>
</template>
