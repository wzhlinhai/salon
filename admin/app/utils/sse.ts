// 共用 SSE 流读取与拆包：需要带 Authorization 头，EventSource 带不了，统一用 fetch + TextDecoderStream。
export function parseSSEBlocks<T>(
  buffer: string,
  parse: (name: string, raw: string) => T | null,
  defaultName = ''
): { events: T[], rest: string } {
  const blocks = buffer.replace(/\r\n?/g, '\n').split('\n\n')
  const rest = blocks.pop() ?? ''
  const events: T[] = []
  for (const block of blocks) {
    let name = defaultName
    const data: string[] = []
    for (const line of block.split('\n')) {
      if (line.startsWith(':')) continue
      const colon = line.indexOf(':')
      const field = colon < 0 ? line : line.slice(0, colon)
      const value = colon < 0 ? '' : line.slice(colon + 1).replace(/^ /, '')
      if (field === 'event') name = value
      else if (field === 'data') data.push(value)
    }
    const raw = data.join('\n')
    if (!raw && !name) continue
    const event = parse(name, raw)
    if (event) events.push(event)
  }
  return { events, rest }
}

export async function followSSEStream<T, R = 'lost'>(
  url: string,
  token: string | null,
  signal: AbortSignal,
  parse: (buffer: string) => { events: T[], rest: string },
  onEvent: (event: T) => R | undefined,
  onStatus?: (status: number) => R | undefined
): Promise<R | 'lost'> {
  let response: Response
  try {
    response = await fetch(url, { headers: token ? { Authorization: `Bearer ${token}` } : {}, signal })
  } catch {
    return 'lost'
  }
  const early = onStatus?.(response.status)
  if (early !== undefined) return early
  if (!response.ok || !response.body) return 'lost'
  const reader = response.body.pipeThrough(new TextDecoderStream()).getReader()
  let buffer = ''
  try {
    for (;;) {
      const { value, done } = await reader.read()
      if (done) return 'lost'
      const parsed = parse(buffer + value)
      buffer = parsed.rest
      for (const event of parsed.events) {
        const stop = onEvent(event)
        if (stop !== undefined) return stop
      }
    }
  } catch {
    return 'lost'
  } finally {
    // 读完或出错都把连接断掉，后端随之取消订阅。
    void reader.cancel().catch(() => {})
  }
}
