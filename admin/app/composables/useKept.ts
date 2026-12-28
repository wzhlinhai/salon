import type { Ref } from 'vue'
import { keptState, keptStore } from '~/utils/kept'

const store = keptStore()

export const forgetKept = store.clear

// 用法（见 utils/kept.ts）：在 setup 里、refs 建好后调；读到了调 save()，没读到调 drop()。
// params 写清这份数是谁的、哪个月的，不一样就不会拿错；登录的人自动算在里面。
export function useKept(name: string, refs: Record<string, Ref>, params: () => unknown[] = () => []) {
  const { me } = useMe()
  return keptState(store, () => JSON.stringify([me.value?.staff.id, name, ...params()]), refs)
}
