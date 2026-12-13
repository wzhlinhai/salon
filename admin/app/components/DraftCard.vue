<script setup lang="ts">
import type { Draft, DraftView } from '~/composables/useDrafts'

// 一张 AI 草稿：谁在什么时候说了什么、AI 理解成什么，以及确认、修改、拒绝。
// 卡片显示的内容和确认时带的版本都取自传进来的这一份（人看到的就是要确认的）；
// 状态取收件箱里的最新一份。草稿在别处被改过时不让在这张旧卡片上确认，免得确认了没见过的内容。
// compact：放在「问 AI」对话里（样稿 24）。上面的话已经说明了是谁说的，卡片只画要确认的东西：
// 一句摘要和「草稿」签，下面一项一行（项目、做的人、价钱），主按钮写这一步要做的事（「确认开单」），旁边「改」「不要」。
const props = defineProps<{ draft: Draft | DraftView, compact?: boolean }>()
const emit = defineEmits<{ open: [id: string] }>()

const api = useApi()
const toast = useToast()
const { drafts, load, staffName } = useDrafts()
// 确认、拒绝的结果会转进起草它的 AI 对话，面板开着时取一次，好看到结果和 AI 接着说的话。
const { editDraft, refresh: refreshChat } = useAiChat()
// 开单、新建顾客直接弹表单改；其余草稿在 AI 面板里说怎么改。
const formEditable = computed(() => ['open_order', 'create_customer'].includes(props.draft.operation))
const editModal = useTemplateRef('editModal')

function modify() {
  if (formEditable.value) editModal.value?.begin(current.value)
  else editDraft(props.draft)
}

const current = computed<Draft>(() => drafts.value.find(row => row.id === props.draft.id) ?? props.draft)
const isPending = computed(() => current.value.status === 'pending')
const stale = computed(() => isPending.value && current.value.version !== props.draft.version)
const canConfirm = computed(() => isPending.value && !stale.value && current.value.can_confirm !== false)

interface PreviewLine { item_name: string, price: string, staff: { staff_name: string }[] }

// 代码预览（工单 #492）：高风险草稿由代码按参数和当前数据算出一句标题和改前→改后的关键数字。
// 有代码标题时它做主标题，AI 写的摘要降为副标题——人核对的是代码算的，不是模型说的。
interface PreviewRow { label: string, value: string }
interface CodePreview { title?: unknown, rows?: unknown, lines?: unknown }

const codePreview = computed(() => 'preview' in props.draft ? props.draft.preview as CodePreview | null : null)
const previewLines = computed<PreviewLine[]>(() => Array.isArray(codePreview.value?.lines) ? codePreview.value.lines as PreviewLine[] : [])
const previewRows = computed<PreviewRow[]>(() => Array.isArray(codePreview.value?.rows) ? codePreview.value.rows as PreviewRow[] : [])
const codeTitle = computed(() => typeof codePreview.value?.title === 'string' ? codePreview.value.title : '')
const heading = computed(() => codeTitle.value || props.draft.summary)
const previewError = computed(() => 'preview_error' in props.draft ? props.draft.preview_error : '')

// 草稿组（工单 #422）：一张草稿里连着办的几步，整组一次确认、要么全办成要么一步不办。
// 每步一行：步号、操作说明，能认出名字或开单明细的带上；确认后办成的步打勾。组合草稿不能改，只能拒绝后让 AI 重新起草。
interface StepLine { seq: number, title: string, detail: string, lines: PreviewLine[], done: boolean, highRisk: boolean }

function stepDetail(step: { params: unknown, preview: unknown }) {
  for (const source of [step.preview, step.params]) {
    const name = source && typeof source === 'object' ? (source as { name?: unknown }).name : undefined
    if (typeof name === 'string' && name) return name
  }
  return ''
}

// 内容取传进来的这一份（人看到的就是要确认的）；办没办成取收件箱里的最新一份，在详情里确认后也能打上勾。
const steps = computed<StepLine[]>(() => (props.draft.steps ?? []).map((step) => {
  const preview = step.preview as { lines?: PreviewLine[] } | null
  const latest = current.value.steps?.find(row => row.seq === step.seq) ?? step
  return {
    seq: step.seq,
    // 操作说明只取第一句（「新建项目，设置种类、标准价……」只留「新建项目」），细节看后面的名字和明细。
    title: step.title.split(/[，,]/)[0] || step.operation,
    detail: stepDetail(step),
    lines: Array.isArray(preview?.lines) ? preview.lines : [],
    done: !!latest.result,
    highRisk: step.high_risk
  }
}))
const isGroup = computed(() => steps.value.length > 0)

const statusBadge = computed(() => {
  switch (current.value.status) {
    case 'confirmed': return { label: '已确认', tone: 'bg-tag-gray' }
    case 'confirmed_modified': return { label: '改后确认', tone: 'bg-tag-gray' }
    case 'rejected': return { label: '已拒绝', tone: 'bg-tag-gray' }
    case 'expired': return { label: '已过期', tone: 'bg-tag-gray' }
    default: return { label: '待确认', tone: 'bg-tag-yellow' }
  }
})

// 主按钮写这一步要做的事，认不出的操作写「确认」。
const confirmLabels: Record<string, string> = { open_order: '确认开单', create_customer: '确认建档', create_appointment: '确认预约' }
const confirmLabel = computed(() => {
  if (isGroup.value) return '整组确认'
  return props.compact ? confirmLabels[props.draft.operation] ?? '确认' : '确认'
})

const confirming = ref(false)

async function confirm() {
  if (confirming.value || !canConfirm.value) return
  confirming.value = true
  try {
    const { data, error } = await api.POST('/api/ops/confirm_draft', { body: { id: props.draft.id, version: props.draft.version } })
    if (!data) {
      toast.add({ title: errorText(error), color: 'error' })
      return
    }
    toast.add({ title: '已确认', color: 'success' })
    // 确认后让收银台、预约看板这类订阅了相关数据的页面重新取数（#616）。
    notifyDataChanged(data.changes)
    void refreshChat()
  } finally {
    confirming.value = false
    // 失败也刷新：草稿可能已被别人处理或改过版本。
    void load()
  }
}

const reject = useModalForm()
const { open: rejectOpen, saving: rejecting } = reject
const rejectReason = ref('')

function beginReject() {
  reject.begin(() => {
    rejectReason.value = ''
  })
}

async function saveReject() {
  const reason = rejectReason.value.trim()
  if (!reason) return
  await reject.save(async (still) => {
    const { data, error } = await api.POST('/api/ops/reject_draft', { body: { id: current.value.id, reason } })
    if (!still()) return
    if (!data) {
      toast.add({ title: errorText(error), color: 'error' })
      // 草稿可能已被别人处理，刷新后卡片显示真实状态。
      void load()
      return
    }
    rejectOpen.value = false
    toast.add({ title: '已拒绝', color: 'success' })
    void load()
    void refreshChat()
  })
}
</script>

<template>
  <article data-testid="draft-card" :data-draft-id="current.id" class="box flex flex-col gap-2">
    <header v-if="compact" class="flex items-start gap-2 border-b border-dashed border-default pb-2">
      <button
        type="button"
        data-testid="draft-summary"
        class="min-w-0 flex-1 text-left text-sm font-medium text-pretty hover:underline"
        @click="emit('open', props.draft.id)"
      >
        {{ heading }}
      </button>
      <span v-if="props.draft.high_risk" data-testid="draft-high-risk" class="tag shrink-0 bg-tag-red">高风险</span>
      <span class="tag shrink-0" :class="isPending ? 'bg-tag-pink' : statusBadge.tone">{{ isPending ? '草稿 · 待确认' : statusBadge.label }}</span>
    </header>
    <header v-else class="flex items-center gap-2 text-xs text-muted">
      <span class="tag shrink-0 bg-ai-soft text-ai">AI 起草</span>
      <span class="min-w-0 truncate"><span data-testid="draft-initiator">{{ staffName(current.initiator) }}</span>发起 · <span class="tabular-nums">{{ formatStamp(props.draft.created_at) }}</span></span>
      <span v-if="props.draft.high_risk" data-testid="draft-high-risk" class="tag ms-auto shrink-0 bg-tag-red">高风险</span>
      <span v-if="!isPending" class="tag shrink-0" :class="[statusBadge.tone, props.draft.high_risk ? '' : 'ms-auto']">{{ statusBadge.label }}</span>
    </header>

    <button
      v-if="!compact"
      type="button"
      data-testid="draft-summary"
      class="block w-full text-left text-sm font-semibold text-pretty hover:underline"
      @click="emit('open', props.draft.id)"
    >
      {{ heading }}
    </button>
    <p v-if="codeTitle" data-testid="draft-ai-summary" class="text-xs text-muted text-pretty">AI 摘要：{{ props.draft.summary }}</p>

    <p v-if="!compact && props.draft.utterance" data-testid="draft-utterance" class="text-xs text-muted text-pretty">“{{ props.draft.utterance }}”</p>

    <ol v-if="isGroup" data-testid="draft-steps" class="space-y-2 text-meta" :class="compact ? '' : 'rounded-md bg-elevated p-2'">
      <li v-for="step in steps" :key="step.seq" data-testid="draft-step" class="flex gap-2">
        <span class="w-4 shrink-0 text-dimmed tabular-nums">{{ step.seq }}</span>
        <div class="min-w-0 flex-1 space-y-1">
          <p class="flex items-baseline gap-2">
            <span data-testid="draft-step-title" class="min-w-0 text-pretty text-default">{{ step.title }}</span>
            <span v-if="step.detail" class="min-w-0 truncate text-muted">{{ step.detail }}</span>
            <span v-if="step.highRisk" data-testid="draft-step-high-risk" class="tag shrink-0 bg-tag-red">高风险</span>
            <UIcon v-if="step.done" name="i-lucide-check" class="ms-auto size-3.5 shrink-0 self-center text-muted" aria-label="已办成" />
          </p>
          <ul v-if="step.lines.length" class="space-y-1 text-muted">
            <li v-for="(line, index) in step.lines" :key="index" class="flex gap-2">
              <span class="truncate text-default">{{ line.item_name }}</span>
              <span class="truncate">{{ line.staff.map(s => s.staff_name).join('、') }}</span>
              <span class="ms-auto tabular-nums text-default">{{ yuanFixed(line.price) }}</span>
            </li>
          </ul>
        </div>
      </li>
    </ol>
    <p v-if="isGroup && isPending" class="text-meta text-muted">整组一次确认，要么全部办成，要么一步都不办。</p>

    <ul v-if="previewLines.length" class="space-y-1 text-meta text-muted" :class="compact ? '' : 'rounded-md bg-elevated p-2'">
      <li v-for="(line, index) in previewLines" :key="index" class="flex gap-2">
        <span class="truncate text-default" :class="compact ? 'text-sm' : 'font-medium'">{{ line.item_name }}</span>
        <span class="truncate">{{ line.staff.map(s => s.staff_name).join('、') }}</span>
        <span class="ms-auto tabular-nums text-default">{{ yuanFixed(line.price) }}</span>
      </li>
    </ul>
    <dl v-if="previewRows.length" data-testid="draft-preview-rows" class="space-y-1 text-meta" :class="compact ? '' : 'rounded-md bg-elevated p-2'">
      <div v-for="(row, index) in previewRows" :key="index" data-testid="draft-preview-row" class="flex gap-2">
        <dt class="shrink-0 text-muted">{{ row.label }}</dt>
        <dd class="ms-auto min-w-0 text-right tabular-nums text-default">{{ row.value }}</dd>
      </div>
    </dl>
    <p v-if="previewError" class="rounded-md bg-tag-yellow/60 px-2 py-2 text-meta">{{ previewError }}</p>
    <p v-if="current.status === 'rejected' && current.reject_reason" class="text-meta text-muted">
      拒绝原因：{{ current.reject_reason }}
    </p>

    <p v-if="stale" class="mt-auto text-meta text-ink-yellow" data-testid="draft-stale">
      这张草稿已经改过，<ULink to="/inbox" class="underline">到待处理里看最新内容</ULink>。
    </p>
    <footer v-else-if="isPending" class="mt-auto flex items-center gap-2 pt-1">
      <UButton v-if="canConfirm" color="neutral" :loading="confirming" data-testid="draft-confirm" class="min-h-8 px-3" :class="compact ? 'flex-1 justify-center' : ''" @click="confirm">{{ confirmLabel }}</UButton>
      <span v-else class="flex-1 text-meta text-muted text-pretty">你目前不能确认这张草稿。</span>
      <UButton v-if="!isGroup" color="neutral" variant="outline" data-testid="draft-modify" class="min-h-8 px-3" @click="modify">修改</UButton>
      <UButton color="neutral" variant="outline" data-testid="draft-reject" class="min-h-8 px-3" @click="beginReject">拒绝</UButton>
    </footer>

    <DraftEditModal v-if="formEditable" ref="editModal" @saved="load()" />

    <UModal v-model:open="rejectOpen" title="拒绝草稿" :description="heading">
      <template #body>
        <UFormField label="原因" required>
          <UTextarea v-model="rejectReason" :rows="2" autofocus class="w-full" placeholder="例如：顾客改约了" data-testid="reject-reason" />
        </UFormField>
      </template>
      <template #footer>
        <ModalActions @cancel="rejectOpen = false">
          <template v-if="!rejectReason.trim()" #leading><span class="text-meta text-muted">先写拒绝原因</span></template>
          <UButton color="error" :loading="rejecting" :disabled="!rejectReason.trim()" :title="rejectReason.trim() ? undefined : '先写拒绝原因'" data-testid="reject-submit" @click="saveReject">拒绝</UButton>
        </ModalActions>
      </template>
    </UModal>
  </article>
</template>
