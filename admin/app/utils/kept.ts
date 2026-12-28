import { toRaw, type Ref } from 'vue'

// 看过的页面再打开时，先把上次读到的摆出来，同时照常重新读，读到了原地换。
// 只放在内存里，刷新、换人登录就没了；放久了（5 分钟）不用，免得先看到一眼很旧的数。
// 这个文件不用 Nuxt 的自动导入，单元测试（test/unit）能直接引；页面用 composables/useKept.ts。
type Values = Record<string, unknown>
const KEEP_MS = 5 * 60_000
const LIMIT = 80

export function keptStore(now: () => number = Date.now) {
  const entries = new Map<string, { at: number, values: Values }>()
  return {
    get(key: string): Values | undefined {
      const entry = entries.get(key)
      if (!entry) return undefined
      if (now() - entry.at <= KEEP_MS) return entry.values
      entries.delete(key)
      return undefined
    },
    set(key: string, values: Values) {
      // 重新放进去就排到最后，满了先丢最久没更新的。
      entries.delete(key)
      entries.set(key, { at: now(), values })
      if (entries.size > LIMIT) entries.delete(entries.keys().next().value!)
    },
    drop: (key: string) => void entries.delete(key),
    clear: () => entries.clear()
  }
}

export type KeptStore = ReturnType<typeof keptStore>

// 名单会被就地增删，存和取都另抄一份；里面的每一条是同一个对象。
const copy = (value: unknown) => {
  const raw = toRaw(value)
  return Array.isArray(raw) ? [...raw] : raw
}

export function keptState(store: KeptStore, key: () => string, refs: Record<string, Ref>) {
  const read = () => Object.fromEntries(Object.entries(refs).map(([name, ref]) => [name, copy(ref.value)]))
  const write = (values: Values) => {
    for (const [name, ref] of Object.entries(refs)) ref.value = copy(values[name])
  }
  const blank = read()
  const found = store.get(key())
  if (found) write(found)
  // 摆着的还是上次那份，这次还没读到。
  let old = !!found

  return {
    // 打开时有没有摆出上次的。
    restored: old,
    // 读到新的了：记下来给下次用。
    save() {
      old = false
      store.set(key(), read())
    },
    // 这次没读到：把上次那份撤掉，页面照没读到的样子写加载失败，不拿旧的当新的。这次已经读到过就不动。
    drop() {
      if (!old) return
      old = false
      store.drop(key())
      write(blank)
    }
  }
}
