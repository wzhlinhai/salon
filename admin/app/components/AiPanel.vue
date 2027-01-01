<script setup lang="ts">
import { fieldQuestion } from '~/utils/fillCard'
import type { AiSkill } from '~/utils/aiAttachment'
import { isImeKey } from '~/utils/ime'
import { contextualStarters, starterGroups, type QuickStarter } from '~/utils/pageContext'

// 「问 AI」：从底部输入框原位往上长，不遮暗、不挡后面的页面，可以边看边问；也可以全屏。
// 人说的话是浅灰圆气泡靠右，AI 的回话不套气泡就是正文；
// 查到的资料、已执行的更改、待确认的草稿分别显示，同一轮可以同时有这三种结果。
const { open, entries, sending, streaming, editing, input: text, conversationId, loadingConversation, rewinding, stopping, syncing, expanded, attachments, skill, canSteer, canSubmit, stop, attach, detach, submit: submitComposed, send, startNew, rewind, revise, setExpanded, restoreExpanded } = useAiChat()
const { can } = useMe()
const route = useRoute()
const intro = '查询直接返回；部分更改直接执行，草稿须确认。'
const rewindLabel = '撤回本条及之后的消息，已执行的更改不撤销'
const scroller = ref<HTMLElement | null>(null)
const input = useTemplateRef<{ textareaRef?: HTMLTextAreaElement }>('input')

// 还没说话时按当前页面上下文和本人权限出快捷入口。
// 要起草的（开单、预约、充值）点了先把开头填进输入框，上面一行提示要说什么，人补完再发；只是问数的直接发。
const quick = computed<QuickStarter[]>(() => contextualStarters(currentPageContext(), route.path, can))
const starter = ref<QuickStarter | null>(null)
// 全屏地方大，按类分开列，默认选第一类。
const groups = computed(() => starterGroups(currentPageContext(), route.path, can))
const groupLabel = ref('')
const group = computed(() => groups.value.find(g => g.label === groupLabel.value) ?? groups.value[0])

async function pick(q: QuickStarter) {
  if (q.ask) {
    await send(q.ask)
    return
  }
  // 已经打了字就不覆盖，把开头加在前面。
  const prefix = q.prefix ?? ''
  // 换一条时去掉上一条填的开头，只留人自己打的字。
  const last = starter.value?.prefix ?? ''
  const typed = (last && text.value.startsWith(last) ? text.value.slice(last.length) : text.value).trim()
  text.value = typed.startsWith(prefix) ? typed : prefix + typed
  starter.value = q
  await nextTick()
  const el = input.value?.textareaRef
  el?.focus()
  el?.setSelectionRange(text.value.length, text.value.length)
}

// 开头删掉了、或者发出去了，提示就收起。
watch(text, (value) => {
  if (starter.value && !value.startsWith(starter.value.prefix ?? '')) starter.value = null
})

// AI 在回话、旧对话在打开、正在撤回、正在取记录（点卡片后、确认草稿后）时，不发新话也不撤回：这时发的话会被丢下。
const busy = computed(() => sending.value || loadingConversation.value || rewinding.value || syncing.value)
// AI 在回话时例外：可以接着补充，也可以停止。输入框空着时右下角是停止，打了字就是发送。
const steerable = computed(() => canSteer())
const showStop = computed(() => sending.value && !text.value.trim() && !attachments.value.length && !skill.value)

// 撤回后点的按钮跟着那句话没了，焦点放回输入框。
async function focusEnd() {
  await nextTick()
  const el = input.value?.textareaRef
  el?.focus()
  el?.setSelectionRange(text.value.length, text.value.length)
}

async function rewindAt(index: number) {
  if (await rewind(index)) await focusEnd()
}

// 修改自己说的一句话：气泡原位换成输入框，改完一次发出；取消或 Esc 就照旧。没发成时输入框带着改过的字重新打开。
const revising = ref<{ id: string, text: string } | null>(null)
const reviseInput = useTemplateRef<{ textareaRef?: HTMLTextAreaElement }[]>('reviseInput')

async function startRevise(id: string, content: string) {
  revising.value = { id, text: content }
  await nextTick()
  const el = reviseInput.value?.[0]?.textareaRef
  el?.focus()
  el?.setSelectionRange(content.length, content.length)
}

async function cancelRevise() {
  revising.value = null
  await focusEnd()
}

async function submitRevise(index: number) {
  const draft = revising.value
  if (!draft?.text.trim() || busy.value) return
  revising.value = null
  void focusEnd()
  if (!(await revise(index, draft.text)) && entries.value.some(e => e.id === draft.id)) revising.value = draft
}

function onReviseKeydown(event: KeyboardEvent, index: number) {
  if (isImeKey(event)) return
  if (event.key === 'Escape') {
    // 只收起这一处，不关面板。
    event.preventDefault()
    event.stopPropagation()
    void cancelRevise()
  } else if (event.key === 'Enter' && !event.shiftKey) {
    event.preventDefault()
    void submitRevise(index)
  }
}

// 换了对话，没改完的不带过去。
watch(conversationId, () => {
  revising.value = null
})

async function submit() {
  if (!canSubmit()) return
  starter.value = null
  await submitComposed()
}

function pickSkill(picked: AiSkill) {
  skill.value = picked
}

async function addFiles(files: File[]) {
  void attach(files)
  await focusEnd()
}

// 粘贴截图直接当附件；从 Excel 复制的格子同时带字和图，按字粘贴。
function onPaste(event: ClipboardEvent) {
  const files = [...event.clipboardData?.files ?? []]
  if (!files.length || event.clipboardData?.getData('text/plain')) return
  event.preventDefault()
  void addFiles(files)
}

// 把图片、文件拖进面板。拖的是文字时照浏览器原来的做法。
const dragging = ref(false)

function onDragover(event: DragEvent) {
  if (!event.dataTransfer?.types.includes('Files')) return
  event.preventDefault()
  dragging.value = true
}

function onDragleave(event: DragEvent) {
  const panel = event.currentTarget
  if (panel instanceof Node && event.relatedTarget instanceof Node && panel.contains(event.relatedTarget)) return
  dragging.value = false
}

function onDrop(event: DragEvent) {
  dragging.value = false
  const files = [...event.dataTransfer?.files ?? []]
  if (!files.length) return
  event.preventDefault()
  void addFiles(files)
}

// 面板不是模态的：打开不抢焦点，点外面不关；拖放整个面板都接。
const panelEvents = {
  onOpenAutoFocus: (event: Event) => event.preventDefault(),
  onInteractOutside: (event: Event) => event.preventDefault(),
  onDragover,
  onDragleave,
  onDrop
}

function onKeydown(event: KeyboardEvent) {
  // 回车发送，Shift+回车换行；输入法选字时的回车不发送。
  if (event.key !== 'Enter' || event.shiftKey || isImeKey(event)) return
  event.preventDefault()
  void submit()
}

// 打开时把焦点放在输入框，不让对话框自动聚焦标题栏的按钮：从指令框回车打开时，回车会误按到"新对话"。
// 滑出动画还没完人就点了面板里的东西（比如历史下拉、「＋」菜单）时不抢焦点，不然刚打开的下拉会被关掉。
function focusInput() {
  const active = document.activeElement
  if (active?.closest('[data-testid="ai-history"], [role="menu"]') || scroller.value?.closest('[role="dialog"]')?.contains(active)) return
  input.value?.textareaRef?.focus()
}

// 侧栏还是全屏记在本机，下次打开照上次的样子。
onMounted(() => {
  try {
    restoreExpanded()
  } catch {
    // 本机存不了就用侧栏。
  }
  // 首次通过懒加载打开面板时 open 已为 true，补一次聚焦输入框。
  if (open.value) nextTick(focusInput)
})

// 面板不是模态的，关掉时自己把焦点放回打开它的地方；人已经点到别处就不抢。
let opener: HTMLElement | null = null
const rememberOpener = () => {
  opener = document.activeElement instanceof HTMLElement ? document.activeElement : null
}
if (open.value) rememberOpener()
watch(open, value => value && rememberOpener(), { flush: 'sync' })

function returnFocus() {
  if (document.activeElement === document.body && opener?.isConnected) opener.focus()
}

function toggleExpanded() {
  setExpanded(!expanded.value)
}

// 全屏时内容区不铺满，居中一栏，读起来不累。
const phone = usePhone()
// 平时停在底部输入框的位置，输入那一行就是面板的最下面一行。
const docked = computed(() => !expanded.value && !phone.value)
const column = computed(() => expanded.value ? 'mx-auto w-full max-w-3xl' : '')
// 全屏又还没说话时，形象、大标题和输入卡一起落在页面正中，常用的事按类列在输入卡下面。
const centered = computed(() => expanded.value && !entries.value.length && !loadingConversation.value)
const ui = computed(() => ({
  content: `divide-y-0 ${docked.value ? 'ai-dock rounded-bubble shadow-lift' : 'inset-0 h-full max-h-none max-w-none sm:max-w-none'}`,
  wrapper: 'flex-1 min-w-0',
  close: 'static',
  // 顶栏左右和内容区一样留 16：形象和正文首字、关闭按钮的悬停底色和输入卡右边对齐（默认 sm 是 24）。
  header: docked.value ? 'px-3 pt-3 sm:px-3' : 'px-4 sm:px-4',
  body: 'p-0 sm:p-0 flex min-h-0 flex-col',
  footer: `ai-chat border-t-0 pt-0 ${docked.value ? 'px-2 pb-1.5 sm:px-2 sm:pt-0 sm:pb-1.5' : 'px-4 pb-4 sm:px-4'} ${centered.value ? 'flex-1 items-start' : ''}`
}))

// 对话里的小操作（复制、修改、撤回）：图标 14px、按钮 24px，比正文字还小一点，颜色再淡一档，不压过对话本身。
const tinyAction = { leadingIcon: 'size-3.5', base: 'size-6 text-dimmed hover:text-muted' }

// 给每条消息一个稳定的本地键：撤回/修改删掉后面的消息后，复用的节点与复制态不会串位。
const entryUids = new WeakMap<object, string>()
let nextEntryUid = 0

function entryKey(entry: (typeof entries.value)[number]) {
  let uid = entryUids.get(entry)
  if (!uid) {
    uid = entry.id ? `id:${entry.id}` : `local:${++nextEntryUid}`
    entryUids.set(entry, uid)
  }
  return uid
}

// AI 回话下面的复制按钮：复制整段话，按钮变成勾一会儿再变回来。剪贴板用不了（非安全来源等）就什么也不做。
const copied = ref<string | null>(null)
let copyTimer: ReturnType<typeof setTimeout> | undefined

function clearCopyTimer() {
  if (copyTimer) {
    clearTimeout(copyTimer)
    copyTimer = undefined
  }
}

async function copy(key: string, content: string) {
  try {
    await navigator.clipboard.writeText(content)
  } catch {
    return
  }
  clearCopyTimer()
  copied.value = key
  copyTimer = setTimeout(() => {
    if (copied.value === key) copied.value = null
    copyTimer = undefined
  }, 1500)
}

onBeforeUnmount(clearCopyTimer)

watch(() => [
  entries.value.length,
  sending.value,
  streaming.value?.text.length,
  streaming.value?.tool,
  streaming.value?.plan.length,
  streaming.value?.actions?.length,
  streaming.value?.cards?.length,
  streaming.value?.choices?.length
], async () => {
  await nextTick()
  scroller.value?.scrollTo({ top: scroller.value.scrollHeight })
})

// 整条回复结束后播报一次，避免流式逐字播报打断读屏。
const replyStatus = ref('')
watch(sending, (now, prev) => {
  if (now) {
    replyStatus.value = ''
    return
  }
  if (!prev) return
  const last = entries.value.at(-1)
  if (last?.role === 'assistant') {
    replyStatus.value = last.failed ? 'AI 回复失败' : 'AI 已回复'
  }
})
</script>

<template>
  <USlideover
    v-model:open="open"
    side="bottom"
    :modal="false"
    :overlay="false"
    :content="panelEvents"
    :ui="ui"
    data-testid="ai-panel"
    @after:enter="focusInput"
    @after:leave="returnFocus"
  >
    <template #title>
      <span class="flex min-w-0 items-center gap-1"><AiMark class="size-7 shrink-0" /><span class="sr-only">问 AI</span><AiHistory /></span>
    </template>
    <template #actions>
      <AiTasks />
      <AiChatTrace v-if="conversationId" :conversation-id="conversationId" />
      <UButton
        color="neutral"
        variant="ghost"
        size="sm"
        icon="i-lucide-message-circle-plus"
        aria-label="新对话"
        title="新对话"
        data-testid="ai-new"
        @click="startNew"
      />
      <UButton
        color="neutral"
        variant="ghost"
        size="sm"
        :icon="expanded ? 'i-lucide-minimize-2' : 'i-lucide-maximize-2'"
        :aria-label="expanded ? '退出全屏' : '全屏'"
        :title="expanded ? '退出全屏' : '全屏'"
        :aria-pressed="expanded"
        data-testid="ai-expand"
        @click="toggleExpanded"
      />
    </template>
    <template #close="{ ui: slideUi }">
      <UButton
        color="neutral"
        variant="ghost"
        size="sm"
        icon="i-lucide-x"
        aria-label="关闭"
        title="关闭"
        data-slot="close"
        :class="slideUi.close({ class: ui.close })"
      />
    </template>

    <template #body>
      <div ref="scroller" class="flex-1 overflow-y-auto p-4" data-testid="ai-messages">
        <div class="flex min-h-full flex-col gap-4" :class="column">
          <ListSkeleton v-if="loadingConversation" :rows="3" />
          <!-- 全屏时形象和大标题居中，挨着下面的输入卡。 -->
          <div v-else-if="centered" class="flex flex-1 flex-col items-center justify-end gap-6 pb-8 text-center">
            <span class="grid size-20 place-items-center rounded-full bg-fill"><AiMark class="size-14" /></span>
            <div class="space-y-2">
              <p class="text-title font-semibold text-highlighted">门店 AI 助手</p>
              <p class="text-sm text-muted text-balance">{{ intro }}</p>
            </div>
          </div>
          <!-- 侧栏还没说话时，形象和一句招呼落在底部，挨着输入框。 -->
          <div v-else-if="!entries.length" class="flex flex-1 flex-col justify-end gap-3 pb-2">
            <span v-if="!docked" class="grid size-16 place-items-center rounded-full bg-fill"><AiMark class="size-11" /></span>
            <p class="text-base font-semibold text-highlighted">门店 AI 助手</p>
            <p class="text-sm text-muted text-balance">{{ intro }}</p>
            <!-- 正在改一张草稿时不列：这时发的话都算在改那张草稿上。 -->
            <ul v-if="quick.length && !editing" class="-mx-2" data-testid="ai-quick">
              <li v-for="q in quick" :key="q.label">
                <button type="button" class="flex w-full items-center gap-3 rounded-md px-2 py-2 text-start text-sm text-default hover:bg-hover focus-visible:bg-hover focus-visible:outline-2 focus-visible:outline-primary" :disabled="sending" @click="pick(q)">
                  <UIcon :name="q.icon" class="size-5 shrink-0 text-muted" aria-hidden="true" />
                  {{ q.label }}
                </button>
              </li>
            </ul>
          </div>
          <div v-for="(entry, index) in entries" :key="entryKey(entry)" :data-role="entry.role" data-testid="ai-entry">
            <!-- 人说的话：悬停时气泡下面靠右出复制、修改、撤回，平时不占眼；按钮悬停底色的右边和气泡右边对齐。没发成的话服务端没存，只能复制。 -->
            <div v-if="entry.role === 'user'" class="group flex flex-col items-end gap-1">
              <AiAttachments v-if="entry.attachments?.length" :items="entry.attachments" class="max-w-[85%] justify-end" />
              <!-- one-input-exempt: 气泡就是输入框，里面的多行输入不再画底 -->
              <div v-if="revising && revising.id === entry.id" class="w-full rounded-bubble bg-elevated p-2" data-testid="ai-revise-form">
                <UTextarea
                  ref="reviseInput"
                  v-model="revising.text"
                  variant="none"
                  :rows="1"
                  autoresize
                  :maxrows="8"
                  :maxlength="MAX_MESSAGE"
                  aria-label="修改这句话"
                  class="w-full"
                  :ui="{ base: 'px-2 py-1 text-sm' }"
                  data-testid="ai-revise-input"
                  @keydown="onReviseKeydown($event, index)"
                />
                <div class="mt-1 flex items-center justify-end gap-2">
                  <UButton color="neutral" variant="ghost" size="sm" data-testid="ai-revise-cancel" @click="cancelRevise">取消</UButton>
                  <UButton color="neutral" variant="solid" size="sm" :disabled="!revising.text.trim() || busy" data-testid="ai-revise-send" @click="submitRevise(index)">重新发送</UButton>
                </div>
              </div>
              <div v-else class="w-fit max-w-[85%] rounded-bubble bg-elevated px-4 py-2 text-sm whitespace-pre-wrap text-highlighted">
                <p v-if="entry.scheduled" class="mb-1 text-xs text-muted" data-testid="ai-scheduled">定时任务</p>
                <p v-if="entry.editing" class="mb-1 text-xs text-muted">修改：{{ entry.editing }}</p>
                <p v-if="entry.skill" class="mb-1 text-xs text-muted" data-testid="ai-entry-skill">技能：{{ entry.skill }}</p>
                <span>{{ entry.content }}</span>
              </div>
              <div v-if="!revising || revising.id !== entry.id" class="flex opacity-0 transition-opacity group-hover:opacity-100 focus-within:opacity-100 any-pointer-coarse:opacity-100" data-testid="ai-user-actions">
                <UButton
                  color="neutral"
                  variant="ghost"
                  size="xs"
                  :icon="copied === entryKey(entry) ? 'i-lucide-check' : 'i-lucide-copy'"
                  :aria-label="copied === entryKey(entry) ? '已复制' : '复制'"
                  :ui="tinyAction"
                  @click="copy(entryKey(entry), entry.content)"
                />
                <template v-if="entry.id && !entry.failed">
                  <UButton v-if="!entry.scheduled" color="neutral" variant="ghost" size="xs" icon="i-lucide-pencil" aria-label="修改" :ui="tinyAction" :disabled="busy" data-testid="ai-revise" @click="startRevise(entry.id, entry.content)" />
                  <UButton color="neutral" variant="ghost" size="xs" icon="i-lucide-undo-2" :aria-label="rewindLabel" :title="rewindLabel" :ui="tinyAction" :disabled="busy" data-testid="ai-rewind" @click="rewindAt(index)" />
                </template>
              </div>
            </div>
            <!-- 草稿处理结果：系统转来的一行灰字，不是谁说的话。 -->
            <p v-else-if="entry.role === 'event'" class="flex items-center gap-2 text-xs text-muted" data-testid="ai-event">
              <UIcon name="i-lucide-info" class="size-3.5 shrink-0" aria-hidden="true" />
              {{ entry.content }}
            </p>
            <!-- AI 的话：复制按钮紧贴正文，和人那边气泡到按钮的距离看着一样（正文行高下面已经留了半行空，按钮不再加间距）；下面有草稿卡时隔 4px。 -->
            <!-- 回答没存下来时，服务端会把执行回执挂在最后一条消息上，不一定是 AI 的话。 -->
            <div v-if="entry.role === 'assistant' || entry.actions?.length" :class="entry.role === 'assistant' ? '' : 'mt-2'">
              <div class="space-y-3">
                <AiText v-if="entry.role === 'assistant'" :text="entry.content" :class="entry.failed ? 'text-ink-red' : 'text-highlighted'" data-testid="ai-reply" />
                <template v-if="conversationId">
                  <AiAnalysis v-for="analysis in entry.analyses ?? []" :key="analysis.id" :conversation-id="conversationId" :analysis="analysis" />
                </template>
                <div v-if="entry.actions?.length" class="space-y-1">
                  <AiAction v-for="action in entry.actions" :key="action.id" :action="action" />
                </div>
                <AiResultCard v-for="card in entry.cards ?? []" :key="card.tool_call_id" :card="card" />
                <template v-if="entry.id">
                  <AiChoiceCard v-for="card in entry.choices ?? []" :key="card.tool_call_id" :card="card" :message-id="entry.id" />
                </template>
                <DraftCard v-for="draft in entry.drafts ?? []" :key="draft.id" :draft="draft" compact />
              </div>
              <UButton
                v-if="entry.role === 'assistant' && !entry.failed"
                color="neutral"
                variant="ghost"
                size="xs"
                :icon="copied === entryKey(entry) ? 'i-lucide-check' : 'i-lucide-copy'"
                :aria-label="copied === entryKey(entry) ? '已复制' : '复制'"
                :ui="tinyAction"
                :class="entry.drafts?.length || entry.actions?.length ? 'mt-1' : undefined"
                data-testid="ai-copy"
                @click="copy(entryKey(entry), entry.content)"
              />
            </div>
          </div>
          <!-- AI 分几步办的事：计划清单，做完的打勾、正在做的加深；回答存库后收起。 -->
          <ul v-if="sending && streaming?.plan.length" class="space-y-1 text-sm" data-testid="ai-plan">
            <li v-for="(item, i) in streaming.plan" :key="i" class="flex items-start gap-2" :data-status="item.status">
              <UIcon :name="item.status === 'done' ? 'i-lucide-circle-check' : item.status === 'in_progress' ? 'i-lucide-circle-dot' : 'i-lucide-circle'" class="mt-0.5 size-4 shrink-0" :class="item.status === 'pending' ? 'text-dimmed' : 'text-muted'" aria-hidden="true" />
              <span :class="item.status === 'in_progress' ? 'text-highlighted' : item.status === 'done' ? 'text-muted line-through' : 'text-muted'">{{ item.step }}</span>
            </li>
          </ul>
          <!-- AI 边想边说：流里来的字、实时执行回执、结果卡片和待选卡片先显示在这里，存库后换成取回的那条。 -->
          <AiText v-if="sending && streaming?.text" :text="streaming.text" class="text-highlighted" data-testid="ai-streaming" />
          <div v-if="sending && streaming?.actions?.length" class="space-y-1" data-testid="ai-streaming-actions">
            <AiAction v-for="action in streaming.actions" :key="action.id" :action="action" />
          </div>
          <template v-if="sending && streaming?.cards?.length">
            <AiResultCard v-for="card in streaming.cards" :key="card.tool_call_id" :card="card" />
          </template>
          <section
            v-for="card in (sending ? streaming?.choices ?? [] : [])"
            :key="card.tool_call_id"
            class="box flex flex-col gap-2"
            data-testid="ai-streaming-choice"
          >
            <p v-for="field in card.fields" :key="field.path" class="text-sm text-muted">
              {{ fieldQuestion(field) }}
            </p>
            <p v-if="!card.fields.length && card.ask" class="text-sm text-muted text-pretty">
              {{ card.ask }}
            </p>
          </section>
          <p v-if="sending" role="status" aria-live="polite" class="flex items-center gap-2 text-sm text-muted" data-testid="ai-thinking">
            <UIcon name="i-lucide-loader-circle" class="size-4 animate-spin" aria-hidden="true" />
            {{ stopping ? '正在停止…' : streaming?.tool ? `正在${streaming.tool}…` : '处理中…' }}
          </p>
          <p role="status" aria-live="polite" class="sr-only">{{ replyStatus }}</p>
        </div>
      </div>
    </template>

    <template #footer>
      <div class="w-full space-y-2" :class="column">
        <div v-if="editing" class="flex items-center gap-2 text-xs text-muted" data-testid="ai-editing">
          <UIcon name="i-lucide-pencil" class="size-3.5 shrink-0" aria-hidden="true" />
          <span class="truncate">修改：{{ editing.summary }}</span>
          <UButton color="neutral" variant="ghost" size="xs" icon="i-lucide-x" aria-label="取消修改" class="ms-auto" @click="editing = null" />
        </div>
        <!-- 全屏时提示占用上面的空白，输入卡不往下挪。 -->
        <p v-else-if="starter" class="flex items-center gap-2 text-xs text-muted" :class="centered && '-mt-6'" data-testid="ai-starter">
          <UIcon :name="starter.icon" class="size-3.5 shrink-0" aria-hidden="true" />
          <span class="text-pretty">{{ starter.hint }}</span>
        </p>
        <div v-if="skill" class="flex items-center gap-2 text-xs text-muted" data-testid="ai-skill">
          <UIcon name="i-lucide-list-checks" class="size-3.5 shrink-0" aria-hidden="true" />
          <span class="truncate">技能：{{ skill.title }}</span>
          <UButton color="neutral" variant="ghost" size="xs" icon="i-lucide-x" aria-label="不用这个技能" class="ms-auto" @click="skill = null" />
        </div>
        <AiAttachments v-if="attachments.length" :items="attachments" removable @remove="detach($event.key)" />
        <!-- 平时就是面板的最下面一行，和页面底部那条输入框在同一个位置；全屏时是一张输入卡。圆形的发送按钮在右下角。 -->
        <!-- one-input-exempt: 外面这张纸才是输入框，里面的多行输入不再画底 -->
        <div :class="[docked ? 'flex items-end rounded-bubble bg-page' : 'rounded-sheet bg-default shadow-dock', dragging ? 'outline-2 outline-dashed outline-primary' : '']" data-testid="ai-composer">
          <AiAddMenu v-if="docked" class="shrink-0 p-1.5" @files="addFiles" @skill="pickSkill" @refocus="focusEnd" />
          <UTextarea
            ref="input"
            v-model="text"
            variant="none"
            :rows="centered ? 2 : 1"
            autoresize
            :maxrows="8"
            :maxlength="MAX_MESSAGE"
            :placeholder="dragging ? '松开就加上' : editing ? '请输入修改要求' : steerable ? '可继续补充或更正' : '输入问题或指令，例如「明天下午的空闲员工」'"
            :aria-label="editing ? '请输入修改要求' : '向 AI 发送指令'"
            class="w-full"
            :ui="{ base: docked ? 'px-1 py-2.5 text-sm' : 'px-4 pt-3 pb-1 text-sm' }"
            data-testid="ai-input"
            @keydown="onKeydown"
            @paste="onPaste"
          />
          <div class="flex items-center" :class="docked ? 'shrink-0 p-1.5' : 'justify-between px-2 pb-2'">
            <AiAddMenu v-if="!docked" @files="addFiles" @skill="pickSkill" @refocus="focusEnd" />
            <UButton
              v-if="showStop"
              color="neutral"
              variant="solid"
              size="sm"
              icon="i-lucide-square"
              class="disabled:bg-panel disabled:text-dimmed/50 disabled:opacity-100"
              aria-label="停止"
              title="停止"
              :loading="stopping"
              :disabled="!steerable"
              data-testid="ai-stop"
              @click="stop"
            />
            <UButton
              v-else
              color="neutral"
              variant="solid"
              size="sm"
              icon="i-lucide-arrow-up"
              class="disabled:bg-panel disabled:text-dimmed/50 disabled:opacity-100"
              aria-label="发送"
              :loading="busy && !steerable"
              :disabled="!canSubmit()"
              data-testid="ai-send"
              @click="submit"
            />
          </div>
        </div>
        <div v-if="centered && group && !editing" class="pt-4">
          <div role="group" aria-label="常用的事分类" class="flex flex-wrap gap-1" data-testid="ai-quick-groups">
            <button
              v-for="g in groups"
              :key="g.label"
              type="button"
              class="flex min-h-8 items-center gap-2 rounded-full px-3 text-sm transition-colors focus-visible:outline-2 focus-visible:outline-primary"
              :class="g === group ? 'bg-picked text-highlighted' : 'text-muted hover:bg-hover hover:text-default'"
              :aria-pressed="g === group"
              @click="groupLabel = g.label"
            >
              <UIcon :name="g.icon" class="size-4 shrink-0" aria-hidden="true" />
              {{ g.label }}
            </button>
          </div>
          <ul class="pt-2" data-testid="ai-quick">
            <li v-for="q in group.items" :key="q.label">
              <button type="button" class="flex w-full items-center gap-3 rounded-md px-3 py-2 text-start text-sm text-default hover:bg-hover focus-visible:bg-hover focus-visible:outline-2 focus-visible:outline-primary" :disabled="sending" @click="pick(q)">
                <UIcon :name="q.icon" class="size-4 shrink-0 text-muted" aria-hidden="true" />
                {{ q.label }}
              </button>
            </li>
          </ul>
        </div>
      </div>
    </template>
  </USlideover>
</template>
