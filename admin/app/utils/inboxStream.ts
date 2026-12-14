// 员工待处理收件箱的实时推送（GET /api/ai/inbox/stream）：
// 和对话流一样需要带 Authorization 头，所以用 fetch 读标准 SSE 流，这里拆事件。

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
  const text = buffer.replace(/\r\n?/g, '\n')
  const blocks = text.split('\n\n')
  const rest = blocks.pop() ?? ''
  const events: InboxStreamEvent[] = []
  for (const block of blocks) {
    let name = ''
    const dataLines: string[] = []
    for (const line of block.split('\n')) {
      if (line.startsWith(':')) continue
      const colon = line.indexOf(':')
      const field = colon < 0 ? line : line.slice(0, colon)
      const value = colon < 0 ? '' : line.slice(colon + 1).replace(/^ /, '')
      if (field === 'event') name = value
      else if (field === 'data') dataLines.push(value)
    }
    const raw = dataLines.join('\n')
    if (!raw && !name) continue
    const ev = toInboxEvent(name, raw)
    if (ev) events.push(ev)
  }
  return { events, rest }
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
export async function followInboxStream(
  url: string,
  token: string | null,
  signal: AbortSignal,
  onEvent: (event: InboxStreamEvent) => void
): Promise<'unauthorized' | 'lost'> {
  let response: Response
  try {
    response = await fetch(url, {
      headers: token ? { Authorization: `Bearer ${token}` } : {},
      signal
    })
  } catch {
    return 'lost'
  }
  if (response.status === 401) return 'unauthorized'
  if (!response.ok || !response.body) return 'lost'

  const reader = response.body.pipeThrough(new TextDecoderStream()).getReader()
  let buffer = ''
  try {
    for (;;) {
      const { value, done } = await reader.read()
      if (done) return 'lost'
      const parsed = parseInboxSSE(buffer + value)
      buffer = parsed.rest
      for (const ev of parsed.events) {
        onEvent(ev)
      }
    }
  } catch {
    return 'lost'
  } finally {
    void reader.cancel().catch(() => {})
  }
}

// 计算重连退避时间（毫秒）：2s → 4s → 8s → 16s → 最多 30s。
export function inboxReconnectDelay(attempt: number): number {
  const capped = Math.min(Math.max(0, attempt), 4)
  return Math.min(30_000, 2000 * (2 ** capped))
}
