// AI 回答的流式事件（工单 #464）：后端 GET /api/ai/conversations/{id}/stream 发标准 SSE。
// 要带 Authorization 头，EventSource 带不了，所以用 fetch 读流，这里自己拆事件。

export interface PlanStep {
  step: string
  status: 'pending' | 'in_progress' | 'done'
}

export type StreamEvent
  = | { kind: 'delta', text: string }
    | { kind: 'tool', label: string }
    | { kind: 'plan', items: PlanStep[] }
    | { kind: 'reset' }
    | { kind: 'done' }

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

function toEvent(name: string, raw: string): StreamEvent | null {
  let data: Record<string, unknown>
  try {
    data = raw ? JSON.parse(raw) : {}
  } catch {
    return null
  }
  if (name === 'delta' && typeof data.text === 'string') return { kind: 'delta', text: data.text }
  if (name === 'tool' && typeof data.label === 'string') return { kind: 'tool', label: data.label }
  if (name === 'plan' && Array.isArray(data.items)) return { kind: 'plan', items: (data.items as PlanStep[]).filter(i => typeof i?.step === 'string' && ['pending', 'in_progress', 'done'].includes(i.status)) }
  if (name === 'reset') return { kind: 'reset' }
  if (name === 'done') return { kind: 'done' }
  return null
}

// 跟着一个会话的流读到 done 为止：返回 'done'；连不上、中途断了或被取消返回 'lost'，调用方退回轮询。
export async function followStream(url: string, token: string | null, signal: AbortSignal, onEvent: (event: StreamEvent) => void): Promise<'done' | 'lost'> {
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
        if (event.kind === 'done') return 'done'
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
