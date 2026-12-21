import { reactive } from 'vue'

// 草稿决定（确认、拒绝）及全部后续动作（toast、notifyDataChanged、refreshChat、loadDrafts）只写一处；
// 这个文件不用 Nuxt 的自动导入，单元测试（test/unit）能直接引；页面和组件用 composables/useDraftDecision.ts。
export type DraftConfirmResult = { data?: { changes?: readonly string[] }, error?: unknown }
export type DraftRejectResult = { data?: unknown, error?: unknown }

export interface DraftDecisionDeps {
  staffId: () => string | undefined
  confirmDraft: (id: string, version: number) => Promise<DraftConfirmResult>
  rejectDraft: (id: string, reason: string) => Promise<DraftRejectResult>
  describeError: (error: unknown) => string
  toast: (title: string, color: 'success' | 'error') => void
  notifyDataChanged: (changes: readonly string[] | undefined) => void
  refreshChat: () => void | Promise<void>
  loadDrafts: (options?: { quiet?: boolean }) => void | Promise<void>
}

export interface DraftDecisionOptions {
  quietReload?: boolean
}

export interface DraftRejectOptions extends DraftDecisionOptions {
  onSuccess?: () => void
}

// 统一防护：按草稿编号记进行中（防重复点击），并在写入/通知/刷新前校验发起时的员工 ID（防换人登录后的迟到结果）。
// 任何异常都在 finally 里复位进行中状态并触发列表刷新（草稿可能已被别人处理或改过版本）。
export function createDraftDecision(deps: DraftDecisionDeps) {
  const busy = reactive<Record<string, boolean>>({})
  const owners = new Map<string, symbol>()

  function isBusy(id: string): boolean {
    return !!busy[id]
  }

  async function confirm(draft: { id: string, version: number }, opts?: DraftDecisionOptions): Promise<boolean> {
    const staffId = deps.staffId()
    if (!staffId || busy[draft.id]) return false
    const token = Symbol()
    owners.set(draft.id, token)
    busy[draft.id] = true
    try {
      const { data, error } = await deps.confirmDraft(draft.id, draft.version)
      if (deps.staffId() !== staffId) return false
      if (!data) {
        deps.toast(deps.describeError(error), 'error')
        return false
      }
      deps.toast('已确认', 'success')
      deps.notifyDataChanged(data.changes)
      void deps.refreshChat()
      return true
    } catch (e) {
      if (deps.staffId() === staffId) deps.toast(deps.describeError(e), 'error')
      return false
    } finally {
      if (owners.get(draft.id) === token) {
        owners.delete(draft.id)
        busy[draft.id] = false
      }
      if (deps.staffId() === staffId) void deps.loadDrafts(opts?.quietReload ? { quiet: true } : undefined)
    }
  }

  async function reject(id: string, reason: string, opts?: DraftRejectOptions): Promise<boolean> {
    const trimmed = reason.trim()
    const staffId = deps.staffId()
    if (!trimmed || !staffId || busy[id]) return false
    const token = Symbol()
    owners.set(id, token)
    busy[id] = true
    try {
      const { data, error } = await deps.rejectDraft(id, trimmed)
      if (deps.staffId() !== staffId) return false
      if (!data) {
        deps.toast(deps.describeError(error), 'error')
        return false
      }
      deps.toast('已拒绝', 'success')
      void deps.refreshChat()
      opts?.onSuccess?.()
      return true
    } catch (e) {
      if (deps.staffId() === staffId) deps.toast(deps.describeError(e), 'error')
      return false
    } finally {
      if (owners.get(id) === token) {
        owners.delete(id)
        busy[id] = false
      }
      if (deps.staffId() === staffId) void deps.loadDrafts(opts?.quietReload ? { quiet: true } : undefined)
    }
  }

  return { busy, isBusy, confirm, reject }
}
