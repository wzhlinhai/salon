// AI 回答的流式事件（工单 #464）：后端 GET /api/ai/conversations/{id}/stream 发标准 SSE。
// 要带 Authorization 头，EventSource 带不了，所以用 fetch 读流，这里自己拆事件。
// 工单 #489 起每个事件带 run（这一次发话的运行编号，同一轮相同、下一轮不同；后端没带就是 undefined），
// done 带结果：ok、drafts（附草稿编号）、failed（附给人看的原因）。字段见 backend/README.md「事件字段」。

import type { components } from '~/utils/api'
import type { FillCard } from '~/utils/fillCard'
import type { ResultCard } from '~/utils/resultCard'

export type StreamActionView = components['schemas']['ActionView']

export interface PlanStep {
  step: string
  status: 'pending' | 'in_progress' | 'done'
}

export type StreamOutcome = 'ok' | 'drafts' | 'failed'

export interface StreamDone {
  kind: 'done'
  run?: string
  outcome: StreamOutcome
  draftIds?: string[]
  reason?: string
}

// AI 正在回的这句：流里来的文字、正在做的事（工具的中文名）、计划清单，以及实时收到的已执行操作、点选卡片和结果卡片。存库后由取回的记录替换。
// run 是正在显示的这一轮的运行编号（工单 #489）：别的轮的 reset 不清它，新一轮的字从空白开始。
export interface StreamingReply {
  text: string
  tool: string
  plan: PlanStep[]
  actions?: StreamActionView[]
  choices?: FillCard[]
  cards?: ResultCard[]
  run?: string
}

export type StreamEvent
  = | { kind: 'delta', text: string, run?: string }
    | { kind: 'tool', label: string, run?: string }
    | { kind: 'plan', items: PlanStep[], run?: string }
    | { kind: 'action', action: StreamActionView, run?: string }
    | { kind: 'choices', card: FillCard, run?: string }
    | { kind: 'card', card: ResultCard, run?: string }
    | { kind: 'reset', run?: string }
    | StreamDone

// 把收到的文字按 SSE 拆成事件：空行结束一个事件，「:」开头的是心跳注释，不认识的事件名和坏数据丢掉。
// 一次收到的块可能断在事件中间，没拆完的部分留在 rest 里，和下一块拼起来再拆。
export function parseSSE(buffer: string): { events: StreamEvent[], rest: string } {
  const text = buffer.replace(/\r\n?/g, '\n')
  const blocks = text.split('\n\n')
  const rest = blocks.pop() ?? ''
  const events: StreamEvent[] = []
  for (const block of blocks) {
    let name = 'message'
    const data: string[] = []
    for (const line of block.split('\n')) {
      if (line.startsWith(':')) continue
      const colon = line.indexOf(':')
      const field = colon < 0 ? line : line.slice(0, colon)
      const value = colon < 0 ? '' : line.slice(colon + 1).replace(/^ /, '')
      if (field === 'event') name = value
      else if (field === 'data') data.push(value)
    }
    const event = toEvent(name, data.join('\n'))
    if (event) events.push(event)
  }
  return { events, rest }
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return !!value && typeof value === 'object' && !Array.isArray(value)
}

function toEvent(name: string, raw: string): StreamEvent | null {
  let data: Record<string, unknown>
  try {
    data = raw ? JSON.parse(raw) : {}
  } catch {
    return null
  }
  const run = typeof data.run_id === 'string' && data.run_id ? { run: data.run_id } : {}
  if (name === 'delta' && typeof data.text === 'string') return { kind: 'delta', text: data.text, ...run }
  if (name === 'tool' && typeof data.label === 'string') return { kind: 'tool', label: data.label, ...run }
  if (name === 'plan' && Array.isArray(data.items)) return { kind: 'plan', items: (data.items as PlanStep[]).filter(i => typeof i?.step === 'string' && ['pending', 'in_progress', 'done'].includes(i.status)), ...run }
  if (name === 'action' && isRecord(data.action) && typeof data.action.id === 'string' && typeof data.action.summary === 'string') {
    return { kind: 'action', action: data.action as unknown as StreamActionView, ...run }
  }
  if (name === 'choices' && isRecord(data.card) && typeof data.card.op === 'string') {
    return { kind: 'choices', card: data.card as unknown as FillCard, ...run }
  }
  if (name === 'card' && isRecord(data.card) && typeof data.card.op === 'string' && typeof data.card.kind === 'string') {
    return { kind: 'card', card: data.card as unknown as ResultCard, ...run }
  }
  if (name === 'reset') return { kind: 'reset', ...run }
  if (name === 'done') return toDone(data, run)
  return null
}

// 老后端的 done 没有 outcome，按 ok 算；认不出的 outcome 也按 ok，前端照旧去取会话记录。
function toDone(data: Record<string, unknown>, run: { run?: string }): StreamDone {
  if (data.outcome === 'failed') return { kind: 'done', outcome: 'failed', reason: typeof data.reason === 'string' ? data.reason : '', ...run }
  if (data.outcome === 'drafts' && Array.isArray(data.draft_ids)) {
    return { kind: 'done', outcome: 'drafts', draftIds: data.draft_ids.filter((id): id is string => typeof id === 'string'), ...run }
  }
  return { kind: 'done', outcome: 'ok', ...run }
}

// 跟着一个会话的流读到 done 为止：返回那条 done；连不上、中途断了或被取消返回 'lost'，调用方退回轮询。
export async function followStream(url: string, token: string | null, signal: AbortSignal, onEvent: (event: StreamEvent) => void): Promise<StreamDone | 'lost'> {
  let response: Response
  try {
    response = await fetch(url, { headers: token ? { Authorization: `Bearer ${token}` } : {}, signal })
  } catch {
    return 'lost'
  }
  if (!response.ok || !response.body) return 'lost'
  const reader = response.body.pipeThrough(new TextDecoderStream()).getReader()
  let buffer = ''
  try {
    for (;;) {
      const { value, done } = await reader.read()
      if (done) return 'lost'
      const parsed = parseSSE(buffer + value)
      buffer = parsed.rest
      for (const event of parsed.events) {
        if (event.kind === 'done') return event
        onEvent(event)
      }
    }
  } catch {
    return 'lost'
  } finally {
    // 读到 done 或出错都把连接断掉，后端随之取消订阅。
    void reader.cancel().catch(() => {})
  }
}

function upsertByKey<T>(list: readonly T[] | undefined, item: T, keyOf: (v: T) => string | undefined): T[] {
  const prev = list ? [...list] : []
  const key = keyOf(item)
  if (!key) return [...prev, item]
  const index = prev.findIndex(existing => keyOf(existing) === key)
  if (index >= 0) {
    prev[index] = item
    return prev
  }
  return [...prev, item]
}

// 把流里的一条事件叠到正在显示的回答上。没带 run 的（老后端）都当作同一轮。
// done 不改显示：读到 done 后由调用方取回存库的记录替换。
export function applyStreamEvent(last: StreamingReply | null, event: StreamEvent): StreamingReply | null {
  const sameRun = !event.run || !last?.run || event.run === last.run
  // reset 只清它指的那一轮；别的轮（比如上一句晚到的重试）不动正在显示的这轮。
  if (event.kind === 'reset') return sameRun ? { text: '', tool: '', plan: [], run: event.run ?? last?.run } : last
  if (event.kind === 'done') return last
  // 换了一轮：上一轮的字、清单和实时卡片不接着拼，从空白开始。
  const shown: StreamingReply = last && sameRun ? last : { text: '', tool: '', plan: [] }
  const run = event.run ?? shown.run
  if (event.kind === 'delta') return { ...shown, text: shown.text + event.text, tool: '', run }
  // 调工具前说的是过渡话（「我先查一下」），不是回答：换成正在用的工具，回答从工具之后重新显示。
  if (event.kind === 'tool') return { ...shown, text: '', tool: event.label, run }
  if (event.kind === 'action') return { ...shown, actions: upsertByKey(shown.actions, event.action, a => a.id), run }
  if (event.kind === 'choices') return { ...shown, choices: upsertByKey(shown.choices, event.card, c => c.tool_call_id), run }
  if (event.kind === 'card') return { ...shown, cards: upsertByKey(shown.cards, event.card, c => c.tool_call_id), run }
  return { ...shown, plan: event.items, run }
}
