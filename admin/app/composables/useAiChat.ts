import type { DraftView } from '~/composables/useDrafts'
import type { components } from '~/utils/api'
import type { AiAnalysis } from '~/utils/aiAnalysis'
import type { FillCard } from '~/utils/fillCard'
import type { ResultCard } from '~/utils/resultCard'
import { newActionChanges } from '~/utils/dataChanged'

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
  actions?: components['schemas']['ActionView'][]
  // AI 这条回答前写代码分析数据的记录（图、代码、输出）；没有时不放。
  analyses?: AiAnalysis[]
  // AI 开单时后端认不准（重名顾客等）给的点选卡片（#615）；员工点一下补全，起好的草稿挂到这条回答的 drafts。没有时不放。
  choices?: FillCard[]
  // AI 查到的报表、顾客、名单另画的结果卡片（#616）：只带操作和参数，卡片按本人权限再取数。没有时不放。
  cards?: ResultCard[]
  failed?: boolean
}

// 正在用一句话修改的草稿。
export interface DraftEditing {
  id: string
  summary: string
}

type ConversationDetail = components['schemas']['ConversationDetail']

export const MAX_MESSAGE = 4000
const EXPANDED_KEY = 'salon-ai-expanded'
// 说出去的话进了收件箱，由后台的 AI 去办；面板先跟流，流断了每秒取一次对话，等它办完。
const POLL_MS = 1000
// 最多等 5 分钟；连着 3 次取不到才算出错（偶尔断网不打断等待）。
const POLL_LIMIT = 300
const POLL_ERRORS = 3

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
    failed: m.failed || undefined
  }))
}

function draftIds(list: ChatEntry[]): Set<string> {
  return new Set(list.flatMap(e => e.drafts ?? []).map(d => d.id))
}

function actionIds(list: ChatEntry[]): Set<string> {
  return new Set(list.flatMap(e => e.actions ?? []).map(a => a.id))
}

function sleep(ms: number) {
  return new Promise(resolve => setTimeout(resolve, ms))
}

// 正在跟的流；换对话、清空时断掉。只在浏览器里用，不放进 useState。
let streamAbort: AbortController | null = null

// AI 对话面板：侧栏搜索、首页指令框和草稿卡片的"修改"都往同一个右侧面板里说话，不另开页面。
// 对话由服务端按人保存：每次只发这一句，前文由服务端从这个对话里取；历史对话可以打开接着聊。
export function useAiChat() {
  const api = useApi()
  const { me } = useMe()
  const { load: loadDrafts } = useDrafts()
  const open = useState<boolean>('ai-open', () => false)
  const entries = useState<ChatEntry[]>('ai-entries', () => [])
  const sending = useState<boolean>('ai-sending', () => false)
  const editing = useState<DraftEditing | null>('ai-editing', () => null)
  // 当前对话；null 是还没说话的新对话，第一句回来后由服务端给出。
  const conversationId = useState<string | null>('ai-conversation', () => null)
  const title = useState<string>('ai-title', () => '')
  const loadingConversation = useState<boolean>('ai-loading-conversation', () => false)
  // 正在撤回：这时不发新话，免得新话接在要删的消息后面。
  const rewinding = useState<boolean>('ai-rewinding', () => false)
  // 全屏还是侧栏，记在本机。
  const expanded = useState<boolean>('ai-expanded', () => false)
  // 面板输入框里的字。AI 还在回上一句时，从别处说的话先放在这里，不丢。
  const input = useState<string>('ai-input', () => '')
  // 发出或打开时记下号码；换人登录、开新对话、换到别的对话都会换号，旧结果到达时丢弃。
  const generation = useState<number>('ai-generation', () => 0)
  // 草稿确认或拒绝后正在取一次对话：这时不发新话、不撤回，免得取回的旧记录盖住刚说的话或把撤回的话换回来。
  const syncing = useState<boolean>('ai-syncing', () => false)
  // 点选卡片提交后要取一次记录，但当时正忙（见 reload）。
  const reloadWanted = useState<boolean>('ai-reload-wanted', () => false)
  // 草稿确认或拒绝后要跟 AI 的后续回话，但当时正在取记录（见 refresh）。
  const refreshWanted = useState<boolean>('ai-refresh-wanted', () => false)
  const streaming = useState<StreamingReply | null>('ai-streaming', () => null)
  const undoingActions = useState<string[]>('ai-undoing-actions', () => [])
  // 同一笔更改只能撤回一次。仅在本次登录记住服务端已证实的撤回，不能让迟到的旧快照重新给出按钮。
  const undoneActions = useState('ai-undone-actions', () => new Set<string>())

  // 回执属于对话，不属于开关侧栏时会卸载的组件。只按服务端返回的结果更新原来那一笔。
  async function undoAction(action: components['schemas']['ActionView']) {
    const { id } = action
    const session = undoneActions.value
    if (!action.undoable || action.undone || session.has(id) || undoingActions.value.includes(id)) return
    const conversation = conversationId.value
    undoingActions.value.push(id)
    try {
      const { data, error } = await api.POST('/api/ops/undo_ai_action', { body: { id } })
      if (session !== undoneActions.value) return
      if (!data) {
        if (conversation === conversationId.value) useToast().add({ title: errorText(error), color: 'error' })
        return
      }
      if (data.id !== id || !data.undone) return
      session.add(id)
      notifyDataChanged(data.changes)
      if (conversation !== conversationId.value) return
      const receipt = entries.value.flatMap(entry => entry.actions ?? []).find(row => row.id === id)
        ?? streaming.value?.actions?.find(row => row.id === id)
      if (!receipt) return
      Object.assign(receipt, data)
      useToast().add({ title: '已撤回', color: 'success' })
    } finally {
      if (session === undoneActions.value) undoingActions.value = undoingActions.value.filter(item => item !== id)
    }
  }

  // 先跟着流把 AI 边想边说的字、直接执行的操作和卡片实时显示出来，读到 done（回答已存库）就交给下面取一次记录；
  // 连不上或中途断了也交给下面，照旧每秒取一次。流最多跟到轮询的时限。
  async function stream(current: number, notifiedActions: Set<string>) {
    const id = conversationId.value
    if (!id) return
    streamAbort?.abort()
    const controller = new AbortController()
    streamAbort = controller
    const timer = setTimeout(() => controller.abort(), POLL_MS * POLL_LIMIT)
    try {
      await followStream(`${useRuntimeConfig().public.apiBase}/api/ai/conversations/${id}/stream`, getToken(), controller.signal, (event) => {
        if (current !== generation.value) return
        // 流里来了事件说明还在办：和轮询看到 pending 一样，算 AI 在回话。
        sending.value = true
        if (event.kind === 'action' && !notifiedActions.has(event.action.id)) {
          notifiedActions.add(event.action.id)
          if (event.action.changes?.length) notifyDataChanged(event.action.changes)
        }
        streaming.value = applyStreamEvent(streaming.value, event)
      })
    } finally {
      clearTimeout(timer)
      if (streamAbort === controller) streamAbort = null
    }
  }

  // 等后台的 AI 把这个对话在收件箱里的事办完：先跟流，再照服务端的记录显示。
  async function follow(current: number, target?: DraftEditing | null) {
    const notifiedActions = new Set<string>()
    try {
      await stream(current, notifiedActions)
      if (current !== generation.value) return
      await poll(current, target, notifiedActions)
    } finally {
      // 取回的记录和清掉流式文字在同一轮里改，页面不会同时显示两份回答。
      if (current === generation.value) streaming.value = null
    }
  }

  // 取服务端的记录，还在排队或正在跑（pending）就隔一秒再取。
  // 换了对话（generation 变了）就不再等。办完后有新草稿时刷新待确认；改草稿那句 AI 没办成时，重说仍是在改这张。
  async function poll(current: number, target?: DraftEditing | null, alreadyNotified?: ReadonlySet<string>) {
    const known = draftIds(entries.value)
    const knownActions = new Set([...actionIds(entries.value), ...(alreadyNotified ?? [])])
    let errors = 0
    for (let round = 0; round < POLL_LIMIT; round++) {
      const id = conversationId.value
      if (!id) return
      const { data, error } = await api.POST('/api/ops/get_ai_conversation', { body: { id } })
      if (current !== generation.value) return
      if (!data) {
        if (++errors >= POLL_ERRORS) {
          entries.value.push({ role: 'assistant', content: errorText(error), failed: true })
          return
        }
      } else {
        errors = 0
        title.value = data.title
        // 服务端记录没变时不替换，本页显示的发送失败（服务端没存）留着，还能复制重发。
        const fresh = toEntries(data.messages, undoneActions.value)
        const saved = entries.value.filter(e => e.id)
        if (fresh.length !== saved.length || fresh.some((e, i) => e.id !== saved[i]?.id)) {
          entries.value = fresh
        } else {
          // 消息不变也可能新增回执、在别处撤回或失去撤回资格。只更新回执，保留本地没发成的话。
          saved.forEach((entry, i) => {
            entry.actions = fresh[i]?.actions
          })
        }
        if (!data.pending) {
          // AI 这一轮直接办了事：让订阅了相关数据的页面重新取数（#616）。
          notifyDataChanged(newActionChanges(knownActions, fresh.flatMap(e => e.actions ?? [])))
          if ([...draftIds(entries.value)].some(d => !known.has(d)) || target) void loadDrafts()
          if (target && entries.value.at(-1)?.failed && !editing.value) editing.value = target
          return
        }
        sending.value = true
      }
      await sleep(POLL_MS)
      if (current !== generation.value) return
    }
    entries.value.push({ role: 'assistant', content: 'AI 还在处理，稍后从历史对话里打开这个对话查看。', failed: true })
  }

  async function send(text: string) {
    const content = text.trim().slice(0, MAX_MESSAGE)
    if (!content || sending.value || syncing.value || loadingConversation.value || rewinding.value || !me.value) return
    const target = editing.value
    editing.value = null
    // 记下这句的位置：发出后给它补上消息编号（发出期间不能撤回，位置不会变）。
    const at = entries.value.push({ role: 'user', content, editing: target?.summary }) - 1
    const current = generation.value
    sending.value = true
    try {
      // draft_id 让后端允许这次对话改这张（之前起草的）草稿；不带时 AI 只能改本次对话起草的。
      const { data, error } = await api.POST('/api/ops/send_ai_message', {
        body: {
          conversation_id: conversationId.value ?? undefined,
          content,
          sent: target ? `请修改草稿 ${target.id}（${target.summary}）：${content}`.slice(0, MAX_MESSAGE) : undefined,
          editing: target?.summary,
          draft_id: target?.id,
          // 员工在哪个页面、正在看什么，随这句话带给 AI（见 usePageContext.ts）。
          context: currentPageContext()
        }
      })
      if (current !== generation.value) return
      if (!data) {
        entries.value.push({ role: 'assistant', content: errorText(error), failed: true })
        // 没发出去的那句服务端没存，标成失败，重说一遍即可。
        const asked = entries.value[at]
        if (asked) asked.failed = true
        // 修改草稿那句没发成，重说时仍然是在改这张草稿。
        if (target && !editing.value) editing.value = target
        return
      }
      conversationId.value = data.conversation_id
      title.value = data.title
      const saved = entries.value[at]
      if (saved) saved.id = data.message_id
      await follow(current, target)
    } finally {
      if (current === generation.value) sending.value = false
      catchUp(current)
    }
  }

  // 草稿确认或拒绝后，结果会转进起草它的对话，AI 可能接着说话：面板里有对话时取一次（面板关着也取，下次打开就是最新的），还在办就等它办完。
  // 正忙（在回话、取记录、打开对话、撤回）时先记下，忙完再跟，免得错过这次确认后 AI 接着说的话。
  async function refresh() {
    if (!conversationId.value) return
    if (sending.value || syncing.value || loadingConversation.value || rewinding.value) {
      refreshWanted.value = true
      return
    }
    refreshWanted.value = false
    const current = generation.value
    syncing.value = true
    try {
      await follow(current)
    } finally {
      if (current === generation.value) {
        sending.value = false
        syncing.value = false
      }
      catchUp(current)
    }
  }

  // 点选卡片提交后（#615）卡片和这条回答的草稿在服务端变了，但消息没增减：取一次记录整份换上。
  // 取的时候占着 syncing，和 refresh、发话互斥，旧结果不会盖住新的；忙着时先记下，忙完再取。
  // 取的过程中又点了一张卡片，取完再取一次，最后显示的总是最后一次提交之后的记录。
  async function reload() {
    const id = conversationId.value
    if (!id) return
    if (sending.value || syncing.value || loadingConversation.value || rewinding.value) {
      reloadWanted.value = true
      return
    }
    const current = generation.value
    syncing.value = true
    try {
      do {
        reloadWanted.value = false
        const { data } = await api.POST('/api/ops/get_ai_conversation', { body: { id } })
        if (current !== generation.value) return
        if (!data) break
        title.value = data.title
        entries.value = toEntries(data.messages, undoneActions.value)
      } while (reloadWanted.value)
    } finally {
      if (current === generation.value) syncing.value = false
      catchUp(current)
    }
  }

  // 忙着时没做成的 refresh、reload，忙完补上；refresh 先，它跟完再补 reload。
  function catchUp(current: number) {
    if (current !== generation.value) return
    if (refreshWanted.value) void refresh()
    else if (reloadWanted.value) void reload()
  }

  // 打开面板并说一句话；没有话时只打开面板。AI 还在回上一句、或旧对话还在打开时，这句话放进输入框等人再发。
  function ask(text = '') {
    open.value = true
    if (!text.trim()) return
    if (sending.value || syncing.value || loadingConversation.value) {
      input.value = text
      return
    }
    void send(text)
  }

  // 草稿卡片上的"修改"：打开面板，下一句话用来修改这张草稿。
  function editDraft(draft: DraftEditing) {
    editing.value = { id: draft.id, summary: draft.summary }
    open.value = true
  }

  // 清掉面板里的对话（不动服务端），之前发出还没回来的结果作废。
  function clear() {
    generation.value++
    streamAbort?.abort()
    streamAbort = null
    streaming.value = null
    entries.value = []
    editing.value = null
    conversationId.value = null
    title.value = ''
    sending.value = false
    syncing.value = false
    reloadWanted.value = false
    refreshWanted.value = false
    loadingConversation.value = false
    rewinding.value = false
  }

  // 新对话：面板留着，输入框里的字也留着。
  function startNew() {
    clear()
  }

  // 打开一个历史对话，接着聊。
  async function openConversation(id: string) {
    clear()
    conversationId.value = id
    const current = generation.value
    let pending: boolean
    loadingConversation.value = true
    try {
      const { data, error } = await api.POST('/api/ops/get_ai_conversation', { body: { id } })
      if (current !== generation.value) return
      if (!data) {
        conversationId.value = null
        entries.value = [{ role: 'assistant', content: errorText(error), failed: true }]
        return
      }
      title.value = data.title
      entries.value = toEntries(data.messages, undoneActions.value)
      pending = data.pending
    } finally {
      if (current === generation.value) loadingConversation.value = false
    }
    if (current !== generation.value) return
    if (!pending) {
      catchUp(current)
      return
    }
    // 上一句还在办：像刚发出一样等它办完。
    sending.value = true
    try {
      await follow(current)
    } finally {
      if (current === generation.value) sending.value = false
      catchUp(current)
    }
  }

  // 撤回人说的一句话：服务端删掉这句和之后的全部消息（含 AI 的回话和别的话），草稿照旧留在待确认。
  // 一句不剩时服务端连对话一起删，面板回到新对话。成功返回 true，出错时提示原因。
  async function rewind(index: number): Promise<boolean> {
    const entry = entries.value[index]
    const id = conversationId.value
    if (!entry?.id || entry.role !== 'user' || !id || sending.value || syncing.value || loadingConversation.value || rewinding.value) return false
    const current = generation.value
    rewinding.value = true
    let result
    try {
      result = await api.POST('/api/ops/rewind_ai_conversation', { body: { id, message_id: entry.id } })
    } finally {
      if (current === generation.value) rewinding.value = false
    }
    catchUp(current)
    if (current !== generation.value) return false
    const { data, error } = result
    if (!data) {
      useToast().add({ title: errorText(error), color: 'error' })
      return false
    }
    // 正在改的草稿不受影响：撤回不删草稿，「修改：…」照旧留着。
    entries.value = entries.value.slice(0, index)
    if (data.emptied) {
      conversationId.value = null
      title.value = ''
    }
    return true
  }

  // 修改人说的一句话：先撤回，再把原话放回输入框，人改完重发。输入框里已经打了字的，原话放前面，打的字留着。
  async function revise(index: number): Promise<boolean> {
    const content = entries.value[index]?.content ?? ''
    if (!(await rewind(index))) return false
    const typed = input.value.trim()
    input.value = typed ? `${content}\n${typed}` : content
    return true
  }

  // 本机存不了（隐私模式等）也照样切换，只是下次不记得。
  function setExpanded(value: boolean) {
    expanded.value = value
    try {
      localStorage.setItem(EXPANDED_KEY, value ? '1' : '0')
    } catch {
      // 不记也行。
    }
  }

  function restoreExpanded() {
    expanded.value = localStorage.getItem(EXPANDED_KEY) === '1'
  }

  // 换人登录或退出：清空对话、关上面板。
  function reset() {
    clear()
    undoneActions.value = new Set<string>()
    undoingActions.value = []
    input.value = ''
    open.value = false
  }

  return { open, entries, undoingActions, undoAction, sending, streaming, editing, input, conversationId, title, loadingConversation, rewinding, syncing, expanded, send, ask, editDraft, startNew, openConversation, refresh, reload, rewind, revise, setExpanded, restoreExpanded, reset }
}
