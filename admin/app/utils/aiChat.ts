import { toRef, type Ref } from 'vue'
import type { components } from './api'
import type { AiAnalysis } from './aiAnalysis'
import type { FillCard } from './fillCard'
import type { ResultCard } from './resultCard'
import { applyStreamEvent, type StreamEvent, type StreamingReply } from './aiStream'
import { attachmentKind, defaultContent, MAX_ATTACHMENTS, type AiAttachment, type AiSkill, type PendingAttachment } from './aiAttachment'
import { newActionChanges } from './dataChanged'

// 这个文件不用 Nuxt 的自动导入，单元测试（test/unit）能直接引；页面和组件用 composables/useAiChat.ts。
type ActionView = components['schemas']['ActionView']
type DraftView = components['schemas']['DraftView']
type ConversationDetail = components['schemas']['ConversationDetail']
type SendAIMessageInput = components['schemas']['SendAIMessageInput']

// 一条对话记录。content 是显示给人看的话；修改草稿时发给 AI 的话另带草稿编号，由服务端存成 sent。
// role 为 event 的是系统转来的草稿处理结果（「草稿「…」已确认」），显示成一行灰字。
// failed：AI 的话是失败说明（服务端存的，或只在本页显示的发送失败）；人的话标 failed 是没发出去，服务端没存。
// id 是服务端保存的消息编号，人说的话靠它撤回；没发成的话没有。
export interface ChatEntry {
  id?: string
  role: 'user' | 'assistant' | 'event'
  content: string
  editing?: string
  drafts?: DraftView[]
  // AI 在这条回答里直接办了的低风险操作（#644）：显示「已改：…」和撤回按钮；没有时不放。
  actions?: ActionView[]
  // AI 这条回答前写代码分析数据的记录（图、代码、输出）；没有时不放。
  analyses?: AiAnalysis[]
  // AI 开单时后端认不准（重名顾客等）给的点选卡片（#615）；员工点一下补全，起好的草稿挂到这条回答的 drafts。没有时不放。
  choices?: FillCard[]
  // AI 查到的报表、顾客、名单另画的结果卡片（#616）：只带操作和参数，卡片按本人权限再取数。没有时不放。
  cards?: ResultCard[]
  failed?: boolean
  // 员工的定时任务到点发的话，不是当场打的：气泡上标「定时任务」，不能修改。
  scheduled?: boolean
  // AI 正在回话时补充的话，服务端的记录里还没看到它：取回记录时留着，不被旧记录冲掉。
  local?: boolean
  // 随这句话发的图片和文件；没有时不放。
  attachments?: AiAttachment[]
  // 这句话选的技能（显示的名字）；没选时不放。
  skill?: string
}

// 一句话除了文字还带的东西。
interface MessageExtras {
  attachments: PendingAttachment[]
  skill: AiSkill | null
}
const NO_EXTRAS: MessageExtras = { attachments: [], skill: null }

// 正在用一句话修改的草稿。
export interface DraftEditing {
  id: string
  summary: string
}

export interface AiChatState {
  open: boolean
  entries: ChatEntry[]
  sending: boolean
  editing: DraftEditing | null
  // 当前对话；null 是还没说话的新对话，第一句回来后由服务端给出。
  conversationId: string | null
  title: string
  loadingConversation: boolean
  // 正在撤回：这时不发新话，免得新话接在要删的消息后面。
  rewinding: boolean
  // 点了停止，等 AI 停下来。
  stopping: boolean
  // 全屏还是侧栏，记在本机。
  expanded: boolean
  // 面板输入框里的字。AI 还在回上一句时，从别处说的话先放在这里，不丢。
  input: string
  // 输入框里加好还没发的附件和选的技能。
  attachments: PendingAttachment[]
  skill: AiSkill | null
  // 发出或打开时记下号码；换人登录、开新对话、换到别的对话都会换号，旧结果到达时丢弃。
  generation: number
  // 草稿确认或拒绝后正在取一次对话：这时不发新话、不撤回，免得取回的旧记录盖住刚说的话或把撤回的话换回来。
  syncing: boolean
  // 点选卡片提交后要取一次记录，但当时正忙（见 reload）。
  reloadWanted: boolean
  // 草稿确认或拒绝后要跟 AI 的后续回话，但当时正在取记录（见 refresh）。
  refreshWanted: boolean
  streaming: StreamingReply | null
  undoingActions: string[]
  // 同一笔更改只能撤回一次。仅在本次登录记住服务端已证实的撤回，不能让迟到的旧快照重新给出按钮。
  undoneActions: Set<string>
}

export function createAiChatState(): AiChatState {
  return {
    open: false,
    entries: [],
    sending: false,
    editing: null,
    conversationId: null,
    title: '',
    loadingConversation: false,
    rewinding: false,
    stopping: false,
    expanded: false,
    input: '',
    attachments: [],
    skill: null,
    generation: 0,
    syncing: false,
    reloadWanted: false,
    refreshWanted: false,
    streaming: null,
    undoingActions: [],
    undoneActions: new Set<string>()
  }
}

export type ApiResult<T> = { data?: T, error?: unknown }

// 对话会话依赖的外部能力（发请求、读流、计时、提示等）：生产环境接真实流与 api，单测接假 adapter。
export interface AiChatAdapter {
  hasUser: () => boolean
  sendMessage: (body: SendAIMessageInput) => Promise<ApiResult<{ conversation_id: string, title: string, message_id: string }>>
  uploadAttachment: (file: File) => Promise<ApiResult<AiAttachment>>
  getConversation: (id: string) => Promise<ApiResult<ConversationDetail>>
  rewindConversation: (id: string, messageId: string) => Promise<ApiResult<{ emptied: boolean }>>
  stopConversation: (id: string) => Promise<ApiResult<{ stopped: boolean }>>
  undoAction: (id: string) => Promise<ApiResult<ActionView>>
  followStream: (conversationId: string, signal: AbortSignal, onEvent: (event: StreamEvent) => void) => Promise<unknown>
  sleep: (ms: number) => Promise<void>
  setTimeout: (fn: () => void, ms: number) => unknown
  clearTimeout: (handle: unknown) => void
  describeError: (error: unknown) => string
  toast: (title: string, color: 'success' | 'error') => void
  notifyDataChanged: (changes: readonly string[] | undefined) => void
  loadDrafts: () => void | Promise<void>
  currentPageContext: () => SendAIMessageInput['context']
  saveExpanded?: (value: boolean) => void
  loadExpanded?: () => boolean
}

export interface StreamSlot {
  abort: AbortController | null
}

export const MAX_MESSAGE = 4000
// 说出去的话进了收件箱，由后台的 AI 去办；面板先跟流，流断了每秒取一次对话，等它办完。
export const POLL_MS = 1000
// 最多等 5 分钟；连着 3 次取不到才算出错（偶尔断网不打断等待）。
export const POLL_LIMIT = 300
export const POLL_ERRORS = 3
// 一次等待里最多重新接几次流：补充的话没赶上这次回答时，AI 会紧接着再回一次。
const FOLLOW_ROUNDS = 20

function toEntries(messages: ConversationDetail['messages'], undone: Set<string>): ChatEntry[] {
  return messages.map(m => ({
    id: m.id,
    role: m.role,
    content: m.content,
    editing: m.editing ?? undefined,
    drafts: m.drafts,
    actions: m.actions?.length
      ? m.actions.map((action) => {
          if (action.undone) undone.add(action.id)
          return undone.has(action.id) ? { ...action, undone: true, undoable: false } : action
        })
      : undefined,
    analyses: m.analyses?.length ? m.analyses : undefined,
    choices: m.choices?.length ? m.choices : undefined,
    cards: m.cards?.length ? m.cards : undefined,
    failed: m.failed || undefined,
    scheduled: m.scheduled || undefined,
    attachments: m.attachments?.length ? m.attachments : undefined,
    skill: m.skill || undefined
  }))
}

// 本页先显示出来的那一句，等服务端的记录来了再换掉。
function localEntry(content: string, target: DraftEditing | null, extras: MessageExtras): ChatEntry {
  return {
    role: 'user',
    content,
    editing: target?.summary,
    attachments: extras.attachments.length ? extras.attachments.map(({ id, kind, name, truncated }) => ({ id: id!, kind, name, truncated })) : undefined,
    skill: extras.skill?.title
  }
}

function draftIds(list: ChatEntry[]): Set<string> {
  return new Set(list.flatMap(e => e.drafts ?? []).map(d => d.id))
}

function actionIds(list: ChatEntry[]): Set<string> {
  return new Set(list.flatMap(e => e.actions ?? []).map(a => a.id))
}

// AI 对话会话状态机：所有互斥锁（sending/syncing/loadingConversation/rewinding）、generation 过期丢弃、
// 「忙时先记下、忙完再补」（refreshWanted/reloadWanted）、流式跟随与轮询兜底都在这里。
export function createAiChatSession(
  stateRef: Ref<AiChatState>,
  adapter: AiChatAdapter,
  streamSlot: StreamSlot = { abort: null }
) {
  const s = stateRef.value
  let nextAttachment = 0

  // 回执属于对话，不属于开关侧栏时会卸载的组件。只按服务端返回的结果更新原来那一笔。
  async function undoAction(action: ActionView) {
    const { id } = action
    const session = s.undoneActions
    if (!action.undoable || action.undone || session.has(id) || s.undoingActions.includes(id)) return
    const conversation = s.conversationId
    s.undoingActions.push(id)
    try {
      const { data, error } = await adapter.undoAction(id)
      if (session !== s.undoneActions) return
      if (!data) {
        if (conversation === s.conversationId) adapter.toast(adapter.describeError(error), 'error')
        return
      }
      if (data.id !== id || !data.undone) return
      session.add(id)
      adapter.notifyDataChanged(data.changes)
      if (conversation !== s.conversationId) return
      const receipt = s.entries.flatMap(entry => entry.actions ?? []).find(row => row.id === id)
        ?? s.streaming?.actions?.find(row => row.id === id)
      if (!receipt) return
      Object.assign(receipt, data)
      adapter.toast('已撤回', 'success')
    } finally {
      if (session === s.undoneActions) s.undoingActions = s.undoingActions.filter(item => item !== id)
    }
  }

  // 先跟着流把 AI 边想边说的字、直接执行的操作和卡片实时显示出来，读到 done（回答已存库）就交给下面取一次记录；
  // 连不上或中途断了也交给下面，照旧每秒取一次。流最多跟到轮询的时限。
  // 返回流是不是完整读到了 done（断线、取消不算）。
  async function stream(current: number, notifiedActions: Set<string>): Promise<boolean> {
    const id = s.conversationId
    if (!id) return false
    streamSlot.abort?.abort()
    const controller = new AbortController()
    streamSlot.abort = controller
    const timer = adapter.setTimeout(() => controller.abort(), POLL_MS * POLL_LIMIT)
    try {
      const end = await adapter.followStream(id, controller.signal, (event) => {
        if (current !== s.generation) return
        // 流里来了事件说明还在办：和轮询看到 pending 一样，算 AI 在回话。
        s.sending = true
        if (event.kind === 'action' && !notifiedActions.has(event.action.id)) {
          notifiedActions.add(event.action.id)
          if (event.action.changes?.length) adapter.notifyDataChanged(event.action.changes)
        }
        s.streaming = applyStreamEvent(s.streaming, event)
      })
      return end !== 'lost'
    } finally {
      adapter.clearTimeout(timer)
      if (streamSlot.abort === controller) streamSlot.abort = null
    }
  }

  // 等后台的 AI 把这个对话在收件箱里的事办完：先跟流，再照服务端的记录显示。
  async function follow(current: number, target?: DraftEditing | null) {
    const notifiedActions = new Set<string>()
    const known = draftIds(s.entries)
    try {
      for (let round = 0; round < FOLLOW_ROUNDS; round++) {
        const done = await stream(current, notifiedActions)
        if (current !== s.generation) return
        // 读到 done 却还有话没办完（补充的话没赶上这次回答）：回头再接一次流，下一句也能边想边说。
        if (!await poll(current, known, target, notifiedActions, done && round < FOLLOW_ROUNDS - 1)) return
        s.streaming = null
      }
    } finally {
      // 取回的记录和清掉流式文字在同一轮里改，页面不会同时显示两份回答。
      if (current === s.generation) s.streaming = null
    }
  }

  // 取服务端的记录，还在排队或正在跑（pending）就隔一秒再取。
  // 换了对话（generation 变了）就不再等。办完后有新草稿时刷新待确认；改草稿那句 AI 没办成时，重说仍是在改这张。
  // more 为真时，取到一次还在办就返回 true，由 follow 重新接流；其余情况都等到办完，返回 false。
  async function poll(current: number, known: ReadonlySet<string>, target?: DraftEditing | null, alreadyNotified?: ReadonlySet<string>, more = false): Promise<boolean> {
    const knownActions = new Set([...actionIds(s.entries), ...(alreadyNotified ?? [])])
    let errors = 0
    for (let round = 0; round < POLL_LIMIT; round++) {
      const id = s.conversationId
      if (!id) return false
      const { data, error } = await adapter.getConversation(id)
      if (current !== s.generation) return false
      if (!data) {
        if (++errors >= POLL_ERRORS) {
          s.entries.push({ role: 'assistant', content: adapter.describeError(error), failed: true })
          return false
        }
      } else {
        errors = 0
        s.title = data.title
        // 服务端记录没变时不替换，本页显示的发送失败（服务端没存）留着，还能复制重发。
        const fresh = toEntries(data.messages, s.undoneActions)
        const saved = s.entries.filter(e => e.id && !e.local)
        const ids = new Set(fresh.map(e => e.id))
        if (fresh.length !== saved.length || fresh.some((e, i) => e.id !== saved[i]?.id)) {
          // 刚补充的话可能还没进这份记录，接在后面留着。
          s.entries = [...fresh, ...s.entries.filter(e => e.local && !(e.id && ids.has(e.id)))]
        } else {
          // 消息不变也可能新增回执、在别处撤回或失去撤回资格。只更新回执，保留本地没发成的话。
          saved.forEach((entry, i) => {
            entry.actions = fresh[i]?.actions
          })
        }
        if (!data.pending) {
          // AI 这一轮直接办了事：让订阅了相关数据的页面重新取数（#616）。
          adapter.notifyDataChanged(newActionChanges(knownActions, fresh.flatMap(e => e.actions ?? [])))
          if ([...draftIds(s.entries)].some(d => !known.has(d)) || target) void adapter.loadDrafts()
          if (target && s.entries.at(-1)?.failed && !s.editing) s.editing = target
          return false
        }
        s.sending = true
        if (more) return true
      }
      await adapter.sleep(POLL_MS)
      if (current !== s.generation) return false
    }
    s.entries.push({ role: 'assistant', content: 'AI 处理中，请稍后在历史对话中查看。', failed: true })
    return false
  }

  const isBusy = () => s.sending || s.syncing || s.loadingConversation || s.rewinding

  // AI 正在回话、对话已经有编号：这时可以停止，也可以接着补充。
  const canSteer = () => s.sending && !!s.conversationId && !s.loadingConversation && !s.rewinding

  type FlagKey = 'sending' | 'syncing' | 'loadingConversation' | 'rewinding'

  async function withFlag<T>(flag: FlagKey, current: number, fn: () => Promise<T>, opts: { clearSending?: boolean, thenCatchUp?: boolean } = {}): Promise<T> {
    s[flag] = true
    try {
      return await fn()
    } finally {
      if (current === s.generation) {
        s[flag] = false
        if (opts.clearSending) s.sending = false
        if (!s.sending) s.stopping = false
      }
      if (opts.thenCatchUp !== false) catchUp(current)
    }
  }

  // 发给服务端的一句话。draft_id 让后端允许这次对话改这张（之前起草的）草稿；不带时 AI 只能改本次对话起草的。
  function messageBody(content: string, target: DraftEditing | null, extras: MessageExtras): SendAIMessageInput {
    return {
      conversation_id: s.conversationId ?? undefined,
      content,
      sent: target ? `请修改草稿 ${target.id}（${target.summary}）：${content}`.slice(0, MAX_MESSAGE) : undefined,
      editing: target?.summary,
      draft_id: target?.id,
      attachment_ids: extras.attachments.length ? extras.attachments.map(a => a.id!) : undefined,
      skill: extras.skill?.name,
      // 员工在哪个页面、正在看什么，随这句话带给 AI（见 usePageContext.ts）。
      context: adapter.currentPageContext()
    }
  }

  // 没发出去的话放回输入框；里面已经打了字的，接在后面留着。
  function putBack(content: string) {
    const typed = s.input.trim()
    s.input = typed ? `${content}\n${typed}` : content
  }

  // 没发出去的附件和技能放回输入框，重说时不用再选一遍；放不下的（这期间又加满了）不放。
  function putBackExtras(extras: MessageExtras) {
    s.attachments = [...extras.attachments, ...s.attachments].slice(0, MAX_ATTACHMENTS)
    s.skill ??= extras.skill
  }

  // 往输入框里加图片或文件：马上占一个位置，传好了补上编号；传不成就去掉并说明原因。
  async function attach(files: readonly File[]) {
    const room = MAX_ATTACHMENTS - s.attachments.length
    if (files.length > room) adapter.toast(`一句话最多带 ${MAX_ATTACHMENTS} 个附件`, 'error')
    await Promise.all(files.slice(0, Math.max(0, room)).map(async (file) => {
      const key = ++nextAttachment
      s.attachments.push({ key, kind: attachmentKind(file), name: file.name || '图片', truncated: false })
      let result: ApiResult<AiAttachment>
      try {
        result = await adapter.uploadAttachment(file)
      } catch (error) {
        result = { error }
      }
      // 传的过程中被去掉了，或者换了人登录。
      const item = s.attachments.find(a => a.key === key)
      if (!item) return
      if (result.data) {
        Object.assign(item, result.data)
        return
      }
      s.attachments = s.attachments.filter(a => a.key !== key)
      adapter.toast(adapter.describeError(result.error), 'error')
    }))
  }

  function detach(key: number) {
    s.attachments = s.attachments.filter(a => a.key !== key)
  }

  // 输入框里的东西现在能不能发：有字、有附件或选了技能，附件都传好了，AI 没在忙别的。
  const canSubmit = () => (!!s.input.trim() || s.attachments.length > 0 || !!s.skill)
    && s.attachments.every(a => a.id) && (!isBusy() || canSteer())

  // 把输入框里的字、附件和技能一起发出去。
  async function submit() {
    if (!canSubmit()) return
    const extras = { attachments: s.attachments, skill: s.skill }
    const content = s.input.trim() || defaultContent(extras.attachments, extras.skill)
    s.input = ''
    s.attachments = []
    s.skill = null
    await send(content, extras)
  }

  // AI 还在回话时补充一句：正在进行的回答会把它一起算上，没赶上的紧接着再回一次。
  async function steer(content: string, extras: MessageExtras) {
    const target = s.editing
    s.editing = null
    const current = s.generation
    s.entries.push({ ...localEntry(content, target, extras), local: true })
    const added = s.entries.at(-1)!
    const { data, error } = await adapter.sendMessage(messageBody(content, target, extras))
    if (current !== s.generation) return
    if (!data) {
      s.entries = s.entries.filter(e => e !== added)
      putBack(content)
      putBackExtras(extras)
      if (target && !s.editing) s.editing = target
      adapter.toast(adapter.describeError(error), 'error')
      return
    }
    // 记录可能先一步取到了这句：本地的那份去掉，不显示两遍。
    if (s.entries.some(e => e.id === data.message_id)) s.entries = s.entries.filter(e => e !== added)
    else added.id = data.message_id
    // 正在等的那次可能刚好已经结束：再跟一次，忙着时先记下。
    await refresh()
  }

  // 停止正在进行的回答：服务端停下来后照常发 done，取回的记录里写着「已停止」和停止前办了什么。
  async function stop() {
    const id = s.conversationId
    if (!id || !canSteer() || s.stopping) return
    const current = s.generation
    s.stopping = true
    const { data, error } = await adapter.stopConversation(id)
    if (current !== s.generation || data) return
    s.stopping = false
    adapter.toast(adapter.describeError(error), 'error')
  }

  async function send(text: string, extras: MessageExtras = NO_EXTRAS) {
    const content = text.trim().slice(0, MAX_MESSAGE)
    if (!content || !adapter.hasUser()) return
    if (canSteer()) return steer(content, extras)
    if (isBusy()) return
    const target = s.editing
    s.editing = null
    // 记下这句的位置：发出后给它补上消息编号（发出期间不能撤回，位置不会变）。
    const at = s.entries.push(localEntry(content, target, extras)) - 1
    const current = s.generation
    await withFlag('sending', current, async () => {
      const { data, error } = await adapter.sendMessage(messageBody(content, target, extras))
      if (current !== s.generation) return
      if (!data) {
        s.entries.push({ role: 'assistant', content: adapter.describeError(error), failed: true })
        // 没发出去的那句服务端没存，标成失败，重说一遍即可。
        const asked = s.entries[at]
        if (asked) asked.failed = true
        putBackExtras(extras)
        // 修改草稿那句没发成，重说时仍然是在改这张草稿。
        if (target && !s.editing) s.editing = target
        return
      }
      s.conversationId = data.conversation_id
      s.title = data.title
      const saved = s.entries[at]
      if (saved) saved.id = data.message_id
      await follow(current, target)
    })
  }

  // 草稿确认或拒绝后，结果会转进起草它的对话，AI 可能接着说话：面板里有对话时取一次（面板关着也取，下次打开就是最新的），还在办就等它办完。
  // 正忙（在回话、取记录、打开对话、撤回）时先记下，忙完再跟，免得错过这次确认后 AI 接着说的话。
  async function refresh() {
    if (!s.conversationId) return
    if (isBusy()) {
      s.refreshWanted = true
      return
    }
    s.refreshWanted = false
    const current = s.generation
    await withFlag('syncing', current, () => follow(current), { clearSending: true })
  }

  // 点选卡片提交后（#615）卡片和这条回答的草稿在服务端变了，但消息没增减：取一次记录整份换上。
  // 取的时候占着 syncing，和 refresh、发话互斥，旧结果不会盖住新的；忙着时先记下，忙完再取。
  // 取的过程中又点了一张卡片，取完再取一次，最后显示的总是最后一次提交之后的记录。
  async function reload() {
    const id = s.conversationId
    if (!id) return
    if (isBusy()) {
      s.reloadWanted = true
      return
    }
    const current = s.generation
    await withFlag('syncing', current, async () => {
      do {
        s.reloadWanted = false
        const { data } = await adapter.getConversation(id)
        if (current !== s.generation) return
        if (!data) break
        s.title = data.title
        s.entries = toEntries(data.messages, s.undoneActions)
      } while (s.reloadWanted)
    })
  }

  // 忙着时没做成的 refresh、reload，忙完补上；refresh 先，它跟完再补 reload。
  function catchUp(current: number) {
    if (current !== s.generation) return
    if (s.refreshWanted) void refresh()
    else if (s.reloadWanted) void reload()
  }

  // 打开面板并说一句话；没有话时只打开面板。AI 还在回上一句、同步、撤回或旧对话还在打开时，这句话放进输入框等人再发。
  function ask(text = '') {
    s.open = true
    if (!text.trim()) return
    if (isBusy()) {
      s.input = text
      return
    }
    void send(text)
  }

  // 草稿卡片上的"修改"：打开面板，下一句话用来修改这张草稿。
  function editDraft(draft: DraftEditing) {
    s.editing = { id: draft.id, summary: draft.summary }
    s.open = true
  }

  // 清掉面板里的对话（不动服务端），之前发出还没回来的结果作废。
  function clear() {
    s.generation++
    streamSlot.abort?.abort()
    streamSlot.abort = null
    s.streaming = null
    s.entries = []
    s.editing = null
    s.conversationId = null
    s.title = ''
    s.sending = false
    s.syncing = false
    s.reloadWanted = false
    s.refreshWanted = false
    s.loadingConversation = false
    s.rewinding = false
    s.stopping = false
  }

  // 新对话：面板留着，输入框里的字也留着。
  function startNew() {
    clear()
  }

  // 打开一个历史对话，接着聊。
  async function openConversation(id: string) {
    clear()
    s.conversationId = id
    const current = s.generation
    const pending = await withFlag('loadingConversation', current, async () => {
      const { data, error } = await adapter.getConversation(id)
      if (current !== s.generation) return null
      if (!data) {
        s.conversationId = null
        s.entries = [{ role: 'assistant', content: adapter.describeError(error), failed: true }]
        return null
      }
      s.title = data.title
      s.entries = toEntries(data.messages, s.undoneActions)
      return data.pending
    }, { thenCatchUp: false })
    if (current !== s.generation || pending === null) return
    if (!pending) return catchUp(current)
    // 上一句还在办：像刚发出一样等它办完。
    await withFlag('sending', current, () => follow(current))
  }

  // 从提醒打开一个对话：面板里正开着它时只取最新的。
  async function showConversation(id: string) {
    s.open = true
    if (id === s.conversationId) await refresh()
    else await openConversation(id)
  }

  // 撤回人说的一句话：服务端删掉这句和之后的全部消息（含 AI 的回话和别的话），草稿照旧留在待确认。
  // 一句不剩时服务端连对话一起删，面板回到新对话。成功返回 true，出错时提示原因。
  async function rewind(index: number): Promise<boolean> {
    const entry = s.entries[index]
    const id = s.conversationId
    if (!entry?.id || entry.role !== 'user' || !id || isBusy()) return false
    const messageId = entry.id
    const current = s.generation
    const result = await withFlag('rewinding', current, () => adapter.rewindConversation(id, messageId), { thenCatchUp: false })
    if (current !== s.generation) return false
    const { data, error } = result
    if (!data) {
      adapter.toast(adapter.describeError(error), 'error')
      catchUp(current)
      return false
    }
    // 正在改的草稿不受影响：撤回不删草稿，「修改：…」照旧留着。
    s.entries = s.entries.slice(0, index)
    if (data.emptied) {
      s.conversationId = null
      s.title = ''
      s.refreshWanted = false
      s.reloadWanted = false
    } else {
      catchUp(current)
    }
    return true
  }

  // 修改人说的一句话：在原处改完一次提交，服务端把这句和之后的消息换成新的（原来带的附件和技能照旧），AI 照新的重新回答。
  // 没提交成时什么都不变，提示原因并返回 false。
  async function revise(index: number, text: string): Promise<boolean> {
    const content = text.trim().slice(0, MAX_MESSAGE)
    const entry = s.entries[index]
    if (!content || !entry?.id || entry.role !== 'user' || !s.conversationId || isBusy()) return false
    const messageId = entry.id
    const before = s.entries
    const current = s.generation
    s.entries = [...before.slice(0, index), { role: 'user', content, editing: entry.editing, attachments: entry.attachments, skill: entry.skill }]
    return withFlag('sending', current, async () => {
      const { data, error } = await adapter.sendMessage({
        conversation_id: s.conversationId ?? undefined, content, replace_message_id: messageId, context: adapter.currentPageContext()
      })
      if (current !== s.generation) return true
      if (!data) {
        s.entries = before
        adapter.toast(adapter.describeError(error), 'error')
        return false
      }
      s.title = data.title
      s.entries[index]!.id = data.message_id
      await follow(current)
      return true
    })
  }

  // 本机存不了（隐私模式等）也照样切换，只是下次不记得。
  function setExpanded(value: boolean) {
    s.expanded = value
    try {
      adapter.saveExpanded?.(value)
    } catch {
      // 不记也行。
    }
  }

  function restoreExpanded() {
    if (adapter.loadExpanded) s.expanded = adapter.loadExpanded()
  }

  // 换人登录或退出：清空对话、关上面板。
  function reset() {
    clear()
    s.undoneActions = new Set<string>()
    s.undoingActions = []
    s.input = ''
    s.attachments = []
    s.skill = null
    s.open = false
  }

  return {
    open: toRef(s, 'open'),
    entries: toRef(s, 'entries'),
    undoingActions: toRef(s, 'undoingActions'),
    sending: toRef(s, 'sending'),
    streaming: toRef(s, 'streaming'),
    editing: toRef(s, 'editing'),
    input: toRef(s, 'input'),
    attachments: toRef(s, 'attachments'),
    skill: toRef(s, 'skill'),
    conversationId: toRef(s, 'conversationId'),
    title: toRef(s, 'title'),
    loadingConversation: toRef(s, 'loadingConversation'),
    rewinding: toRef(s, 'rewinding'),
    stopping: toRef(s, 'stopping'),
    syncing: toRef(s, 'syncing'),
    expanded: toRef(s, 'expanded'),
    undoAction,
    canSteer,
    stop,
    attach,
    detach,
    canSubmit,
    submit,
    send,
    ask,
    editDraft,
    startNew,
    openConversation,
    showConversation,
    refresh,
    reload,
    rewind,
    revise,
    setExpanded,
    restoreExpanded,
    reset
  }
}
