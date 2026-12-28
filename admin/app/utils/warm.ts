// 提前读：鼠标停在一行上时先把详情要的请求发出去，点进去时同一个请求直接接着用这一份。
// 一份只用一次，几秒没用就作废；写过东西、换了人都清空，不会接到改之前的数。
// 这个文件不用 Nuxt 的自动导入，单元测试（test/unit）能直接引。
const FRESH_MS = 5000
const READ = /\/api\/ops\/(list|get|preview)_/

export const isRead = (path: string) => READ.test(path)

export function warmStore<T>(now: () => number = Date.now) {
  const entries = new Map<string, { at: number, result: T }>()
  const keyOf = (path: string, body: unknown) => {
    const fields = Object.entries(body ?? {}).filter(([, value]) => value !== undefined).sort(([a], [b]) => a < b ? -1 : 1)
    return path + JSON.stringify(fields)
  }
  const fresh = (key: string) => {
    const entry = entries.get(key)
    if (entry && now() - entry.at <= FRESH_MS) return entry
    entries.delete(key)
    return undefined
  }
  return {
    put(path: string, body: unknown, start: () => T) {
      const key = keyOf(path, body)
      if (!fresh(key)) entries.set(key, { at: now(), result: start() })
    },
    take(path: string, body: unknown): T | undefined {
      const key = keyOf(path, body)
      const entry = fresh(key)
      entries.delete(key)
      return entry?.result
    },
    clear: () => entries.clear()
  }
}
