import { describe, expect, it } from 'vitest'
import { departedDraftIds, mergeDraftState, SETTLED_KEPT, type Draft, type DraftState } from '../../app/utils/draftList'

function makeDraft(id: string, status: Draft['status'] = 'pending'): Draft {
  return {
    id,
    status,
    version: 1,
    operation: 'open_order',
    summary: `草稿 ${id}`,
    created_at: '2026-01-01T00:00:00Z'
  } as Draft
}

describe('draftList', () => {
  it('草稿消失后补取失败：把消失的草稿留进 unresolved，下次刷新继续补取', () => {
    const before: DraftState = {
      staffId: 's1',
      pending: [makeDraft('d1'), makeDraft('d2')],
      settled: [makeDraft('d0', 'confirmed')],
      unresolved: []
    }
    const nextPending = [makeDraft('d2')]
    const gone = departedDraftIds(before, nextPending)
    expect([...gone]).toEqual(['d1'])

    // 补取失败（decided = null）：保留已有 settled，把 d1 放进 unresolved
    const afterFail = mergeDraftState('s1', before, nextPending, gone, null)
    expect(afterFail.pending.map(d => d.id)).toEqual(['d2'])
    expect(afterFail.settled.map(d => d.id)).toEqual(['d0'])
    expect(afterFail.unresolved).toEqual(['d1'])

    // 下次刷新：d1 仍在 unresolved 里，d2 也消失了，一起加入 gone 重试
    const gone2 = departedDraftIds(afterFail, [])
    expect([...gone2].sort()).toEqual(['d1', 'd2'])

    const afterRetry = mergeDraftState('s1', afterFail, [], gone2, [
      makeDraft('d1', 'confirmed'),
      makeDraft('d2', 'rejected'),
      makeDraft('other', 'confirmed')
    ])
    expect(afterRetry.unresolved).toEqual([])
    expect(afterRetry.settled.map(d => d.id)).toEqual(['d1', 'd2', 'd0'])
  })

  it('补取成功但第一页里找不到更早的草稿：不再追，unresolved 清空', () => {
    const before: DraftState = {
      staffId: 's1',
      pending: [makeDraft('old')],
      settled: [],
      unresolved: ['very-old']
    }
    const gone = departedDraftIds(before, [])
    const merged = mergeDraftState('s1', before, [], gone, [makeDraft('unrelated', 'confirmed')])
    expect(merged.unresolved).toEqual([])
    expect(merged.settled).toEqual([])
  })

  it('草稿重新回到 pending：不再算 gone，并从 settled 中移除', () => {
    const before: DraftState = {
      staffId: 's1',
      pending: [],
      settled: [makeDraft('d1', 'confirmed')],
      unresolved: ['d1']
    }
    const nextPending = [makeDraft('d1', 'pending')]
    const gone = departedDraftIds(before, nextPending)
    expect(gone.size).toBe(0)

    const merged = mergeDraftState('s1', before, nextPending, gone, null)
    expect(merged.pending.map(d => d.id)).toEqual(['d1'])
    expect(merged.settled).toEqual([])
    expect(merged.unresolved).toEqual([])
  })

  it('settled 最多保留 SETTLED_KEPT 张', () => {
    const existing = Array.from({ length: SETTLED_KEPT }, (_, i) => makeDraft(`s-${i}`, 'confirmed'))
    const before: DraftState = {
      staffId: 's1',
      pending: [makeDraft('fresh-1'), makeDraft('fresh-2')],
      settled: existing,
      unresolved: []
    }
    const gone = departedDraftIds(before, [])
    const merged = mergeDraftState('s1', before, [], gone, [
      makeDraft('fresh-1', 'confirmed'),
      makeDraft('fresh-2', 'rejected')
    ])
    expect(merged.settled).toHaveLength(SETTLED_KEPT)
    expect(merged.settled[0]?.id).toBe('fresh-1')
    expect(merged.settled[1]?.id).toBe('fresh-2')
  })
})
