import type { components } from './api'

// 这个文件不用 Nuxt 的自动导入，单元测试（test/unit）能直接引；页面用 composables/useDrafts.ts。
export type Draft = components['schemas']['Draft']
export type DraftView = components['schemas']['DraftView']

// settled 只留最近这么多张，开一整天也不会越积越多；更早的卡片退回传进来的那一份。
export const SETTLED_KEPT = 50

export interface DraftState {
  staffId: string
  pending: Draft[]
  settled: Draft[]
  // 已离开待确认、但还没补到最新状态的草稿；补取失败时留到下次刷新。
  unresolved: string[]
}

// 找出上次还在待确认或未解决、这次已不在待确认列表里的草稿编号。
export function departedDraftIds(
  before: Pick<DraftState, 'pending' | 'unresolved'> | null,
  pending: readonly Draft[]
): Set<string> {
  const now = new Set(pending.map(draft => draft.id))
  return new Set([
    ...(before?.unresolved ?? []),
    ...(before?.pending ?? []).map(draft => draft.id)
  ].filter(id => !now.has(id)))
}

// 合并新拉到的待确认列表与补取的已处理结果。
// decided 为 null 表示需要补取但请求失败：把 gone 留进 unresolved，下次刷新继续补。
// decided 为数组时（含空数组）：只留第一页里找得到的，找不到的更早不再追；settled 最多保留 SETTLED_KEPT 张。
export function mergeDraftState(
  staffId: string,
  before: DraftState | null,
  pending: Draft[],
  gone: ReadonlySet<string>,
  decided: readonly Draft[] | null
): DraftState {
  const now = new Set(pending.map(draft => draft.id))
  const kept = (before?.settled ?? []).filter(draft => !now.has(draft.id))
  if (!gone.size) {
    return { staffId, pending, settled: kept, unresolved: [] }
  }
  if (!decided) {
    return { staffId, pending, settled: kept, unresolved: [...gone] }
  }
  const fresh = decided.filter(draft => gone.has(draft.id))
  const freshIds = new Set(fresh.map(draft => draft.id))
  const settled = [...fresh, ...kept.filter(draft => !freshIds.has(draft.id))].slice(0, SETTLED_KEPT)
  return { staffId, pending, settled, unresolved: [] }
}
