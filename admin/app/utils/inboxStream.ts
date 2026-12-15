// 员工待处理收件箱的实时推送（GET /api/ai/inbox/stream）：
// 和对话流一样需要带 Authorization 头，所以用 fetch 读标准 SSE 流，这里拆事件。
import { followSSEStream, parseSSEBlocks } from './sse'

export type InboxStreamEventKind = 'inbox_changed' | 'urgent_reminder' | 'draft_created'

export interface InboxStreamEvent {
  kind: InboxStreamEventKind
  reminder_id?: string
  draft_id?: string
  tier?: string
}

const VALID_KINDS = new Set<string>(['inbox_changed', 'urgent_reminder', 'draft_created'])

// 按 SSE 空行拆事件：心跳注释、不认识的事件和坏 JSON 都丢掉，未拆完的片段留在 rest 里。
export function parseInboxSSE(buffer: string): { events: InboxStreamEvent[], rest: string } {
  return parseSSEBlocks(buffer, toInboxEvent)
}

function toInboxEvent(name: string, raw: string): InboxStreamEvent | null {
  let data: Record<string, unknown>
  try {
    data = raw ? JSON.parse(raw) : {}
  } catch {
    return null
  }
  const kind = typeof data.kind === 'string' && VALID_KINDS.has(data.kind)
    ? data.kind
    : VALID_KINDS.has(name) ? name : ''
  if (!kind) return null
  const out: InboxStreamEvent = { kind: kind as InboxStreamEventKind }
  if (typeof data.reminder_id === 'string' && data.reminder_id) out.reminder_id = data.reminder_id
  if (typeof data.draft_id === 'string' && data.draft_id) out.draft_id = data.draft_id
  if (typeof data.tier === 'string' && data.tier) out.tier = data.tier
  return out
}

// 持续跟随收件箱 SSE 流：401 返回 'unauthorized'（不重连），断开或出错返回 'lost'（由调用方退避重连，60s 轮询兜底）。
export function followInboxStream(
  url: string,
  token: string | null,
  signal: AbortSignal,
  onEvent: (event: InboxStreamEvent) => void
): Promise<'unauthorized' | 'lost'> {
  return followSSEStream<InboxStreamEvent, 'unauthorized'>(
    url,
    token,
    signal,
    parseInboxSSE,
    (ev) => {
      onEvent(ev)
      return undefined
    },
    status => (status === 401 ? 'unauthorized' : undefined)
  )
}

// 计算重连退避时间（毫秒）：2s → 4s → 8s → 16s → 最多 30s。
export function inboxReconnectDelay(attempt: number): number {
  const capped = Math.min(Math.max(0, attempt), 4)
  return Math.min(30_000, 2000 * (2 ** capped))
}
