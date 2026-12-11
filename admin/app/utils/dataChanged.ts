import type { components } from '~/utils/api'

// 数据变更通知（工单 #616，ADR-0020）：AI 直接办了一项写操作、员工确认了草稿或撤回了 AI 办的事之后，
// 后端在记录上带着它改动的数据域（changes），这里把它们转给订阅了这些数据域的页面，页面自己重新取数。
// 只在本浏览器里转：别的设备、别的标签页改的数据不通知。
// 这个文件不用 Nuxt 的自动导入，单元测试能直接引；页面用 composables/useDataChanged.ts。

export type DataDomain = components['schemas']['ActionView']['changes'][number]

type Listener = { domains: ReadonlySet<string>, reload: () => void }

export function dataChangedBus() {
  const listeners = new Set<Listener>()

  // 有页面订阅的数据域被改了，就叫一次它的 reload；一次通知里命中多个数据域也只叫一次。
  function notify(domains: readonly string[]) {
    if (!domains.length) return
    for (const listener of [...listeners]) {
      if (domains.some(d => listener.domains.has(d))) listener.reload()
    }
  }

  // 订阅，返回退订。
  function subscribe(domains: readonly DataDomain[], reload: () => void) {
    const listener: Listener = { domains: new Set(domains), reload }
    listeners.add(listener)
    return () => {
      listeners.delete(listener)
    }
  }

  return { notify, subscribe }
}

// newActionChanges 是一次取回的对话里新出现的直接执行记录（编号不在 known 里）改动的数据域，去重。
export function newActionChanges(known: ReadonlySet<string>, actions: readonly { id: string, changes: readonly string[] }[]): string[] {
  const out = new Set<string>()
  for (const action of actions) {
    if (known.has(action.id)) continue
    for (const d of action.changes) out.add(d)
  }
  return [...out]
}
