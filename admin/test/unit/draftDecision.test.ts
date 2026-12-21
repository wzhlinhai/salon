import { describe, expect, it, vi } from 'vitest'
import { createDraftDecision, type DraftConfirmResult, type DraftDecisionDeps, type DraftRejectResult } from '../../app/utils/draftDecision'

function deferred<T>() {
  let resolve!: (value: T) => void
  let reject!: (reason?: unknown) => void
  const promise = new Promise<T>((res, rej) => {
    resolve = res
    reject = rej
  })
  return { promise, resolve, reject }
}

function makeDeps(overrides: Partial<DraftDecisionDeps> = {}) {
  let currentStaffId: string | undefined = 'staff-1'
  const toasts: Array<{ title: string, color: 'success' | 'error' }> = []
  const changes: Array<readonly string[] | undefined> = []
  const refreshChat = vi.fn()
  const loadDrafts = vi.fn()
  const confirmDraft = vi.fn(async (): Promise<DraftConfirmResult> => ({ data: { changes: ['orders'] } }))
  const rejectDraft = vi.fn(async (): Promise<DraftRejectResult> => ({ data: { ok: true } }))

  const deps: DraftDecisionDeps = {
    staffId: () => currentStaffId,
    confirmDraft,
    rejectDraft,
    describeError: error => (error instanceof Error ? error.message : String(error ?? '操作失败')),
    toast: (title, color) => {
      toasts.push({ title, color })
    },
    notifyDataChanged: (c) => {
      changes.push(c)
    },
    refreshChat,
    loadDrafts,
    ...overrides
  }
  return {
    deps,
    toasts,
    changes,
    refreshChat,
    loadDrafts,
    confirmDraft,
    rejectDraft,
    setStaffId: (id: string | undefined) => {
      currentStaffId = id
    }
  }
}

describe('createDraftDecision', () => {
  it('确认成功：提示已确认、通知数据域、刷新对话和草稿列表', async () => {
    const ctx = makeDeps()
    const decision = createDraftDecision(ctx.deps)

    const ok = await decision.confirm({ id: 'd1', version: 2 })

    expect(ok).toBe(true)
    expect(ctx.confirmDraft).toHaveBeenCalledWith('d1', 2)
    expect(ctx.toasts).toEqual([{ title: '已确认', color: 'success' }])
    expect(ctx.changes).toEqual([['orders']])
    expect(ctx.refreshChat).toHaveBeenCalledTimes(1)
    expect(ctx.loadDrafts).toHaveBeenCalledWith(undefined)
    expect(decision.isBusy('d1')).toBe(false)
  })

  it('确认失败：提示错误、不通知数据域和对话，但仍刷新列表', async () => {
    const ctx = makeDeps({
      confirmDraft: vi.fn(async () => ({ error: new Error('草稿已过期') }))
    })
    const decision = createDraftDecision(ctx.deps)

    const ok = await decision.confirm({ id: 'd1', version: 1 }, { quietReload: true })

    expect(ok).toBe(false)
    expect(ctx.toasts).toEqual([{ title: '草稿已过期', color: 'error' }])
    expect(ctx.changes).toEqual([])
    expect(ctx.refreshChat).not.toHaveBeenCalled()
    expect(ctx.loadDrafts).toHaveBeenCalledWith({ quiet: true })
    expect(decision.isBusy('d1')).toBe(false)
  })

  it('确认抛出异常：在 finally 复位忙状态并刷新列表', async () => {
    const ctx = makeDeps({
      confirmDraft: vi.fn(async () => {
        throw new Error('断网了')
      })
    })
    const decision = createDraftDecision(ctx.deps)

    const ok = await decision.confirm({ id: 'd1', version: 1 })

    expect(ok).toBe(false)
    expect(ctx.toasts).toEqual([{ title: '断网了', color: 'error' }])
    expect(ctx.changes).toEqual([])
    expect(ctx.refreshChat).not.toHaveBeenCalled()
    expect(ctx.loadDrafts).toHaveBeenCalledTimes(1)
    expect(decision.isBusy('d1')).toBe(false)
  })

  it('拒绝流程：空原因不发请求；成功提示、刷新对话、调 onSuccess 并刷新列表；失败不调 onSuccess 但刷新列表', async () => {
    const ctx = makeDeps()
    const decision = createDraftDecision(ctx.deps)
    const onSuccess = vi.fn()

    expect(await decision.reject('d1', '   ', { onSuccess })).toBe(false)
    expect(ctx.rejectDraft).not.toHaveBeenCalled()

    expect(await decision.reject('d1', '  顾客改约了  ', { onSuccess })).toBe(true)
    expect(ctx.rejectDraft).toHaveBeenCalledWith('d1', '顾客改约了')
    expect(ctx.toasts).toEqual([{ title: '已拒绝', color: 'success' }])
    expect(ctx.refreshChat).toHaveBeenCalledTimes(1)
    expect(onSuccess).toHaveBeenCalledTimes(1)
    expect(ctx.loadDrafts).toHaveBeenCalledTimes(1)

    ctx.rejectDraft.mockResolvedValueOnce({ error: new Error('已经被处理了') })
    const onFailSuccess = vi.fn()
    expect(await decision.reject('d1', '不要了', { onSuccess: onFailSuccess })).toBe(false)
    expect(onFailSuccess).not.toHaveBeenCalled()
    expect(ctx.toasts.at(-1)).toEqual({ title: '已经被处理了', color: 'error' })
    expect(ctx.refreshChat).toHaveBeenCalledTimes(1)
    expect(ctx.loadDrafts).toHaveBeenCalledTimes(2)
  })

  it('重复点击：同一张草稿在途时第二次调用直接忽略', async () => {
    const gate = deferred<DraftConfirmResult>()
    const ctx = makeDeps({ confirmDraft: vi.fn(() => gate.promise) })
    const decision = createDraftDecision(ctx.deps)

    const first = decision.confirm({ id: 'd1', version: 1 })
    expect(decision.isBusy('d1')).toBe(true)

    const second = await decision.confirm({ id: 'd1', version: 1 })
    expect(second).toBe(false)
    expect(ctx.deps.confirmDraft).toHaveBeenCalledTimes(1)

    gate.resolve({ data: { changes: [] } })
    expect(await first).toBe(true)
    expect(decision.isBusy('d1')).toBe(false)
  })

  it('换人登录后迟到结果：不弹提示、不通知数据域、不刷新对话和列表，但复位忙状态', async () => {
    const gate = deferred<DraftConfirmResult>()
    const ctx = makeDeps({ confirmDraft: vi.fn(() => gate.promise) })
    const decision = createDraftDecision(ctx.deps)

    const pending = decision.confirm({ id: 'd1', version: 1 })
    ctx.setStaffId('staff-2')
    gate.resolve({ data: { changes: ['orders'] } })

    expect(await pending).toBe(false)
    expect(ctx.toasts).toEqual([])
    expect(ctx.changes).toEqual([])
    expect(ctx.refreshChat).not.toHaveBeenCalled()
    expect(ctx.loadDrafts).not.toHaveBeenCalled()
    expect(decision.isBusy('d1')).toBe(false)
  })
})
