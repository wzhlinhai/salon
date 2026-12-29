// 门店 SOP 技能建议卡页面的纯逻辑：状态分层、权限判断、运行范围文案与表单校验（与后端 internal/storeskills 口径一致）。
import type { components } from '~/utils/api'

export type SkillProposal = components['schemas']['Proposal']
export type SkillRun = 'chat' | 'staff' | 'store'

export const SKILL_LIMITS = {
  title: 80,
  summary: 120,
  body: 1500,
  sourceNote: 200,
  reviewReason: 200,
  maxApproved: 30
} as const

export const SKILL_RUN_OPTIONS: readonly { value: SkillRun, label: string }[] = [
  { value: 'chat', label: '员工对话' },
  { value: 'staff', label: '员工运行' },
  { value: 'store', label: '门店运行' }
]

const VALID_RUNS = new Set<string>(SKILL_RUN_OPTIONS.map(o => o.value))

export const SKILL_STATUS_LABELS: Record<SkillProposal['status'], string> = {
  pending: '待审批',
  approved: '已生效',
  rejected: '已驳回',
  withdrawn: '已撤回',
  superseded: '已替代',
  disabled: '已停用'
}

export const SKILL_SOURCE_LABELS: Record<SkillProposal['source_kind'], string> = {
  manual: '手动提交',
  ai_proposal: 'AI 建议'
}

export interface SkillDraftInput {
  title: string
  summary: string
  runs: string[]
  body: string
  sourceNote: string
}

export interface SkillValidationError {
  field: 'title' | 'summary' | 'runs' | 'body' | 'sourceNote'
  message: string
}

export interface GroupedSkillProposals {
  pending: SkillProposal[]
  approved: SkillProposal[]
  archived: SkillProposal[]
}

export function runeLength(text: string): number {
  return [...text].length
}

export function hasControlOrNewline(text: string): boolean {
  for (const ch of text) {
    const code = ch.codePointAt(0) ?? 0
    if (ch === '\n' || ch === '\r' || code < 0x20 || code === 0x7f) return true
  }
  return false
}

// 按状态拆成三层：待老板审批、已生效 SOP、不再生效的历史记录（已驳回、已撤回、已停用、被新版替代）。
export function groupSkillProposals(list: readonly SkillProposal[]): GroupedSkillProposals {
  const pending: SkillProposal[] = []
  const approved: SkillProposal[] = []
  const archived: SkillProposal[] = []
  for (const item of list) {
    if (item.status === 'pending') pending.push(item)
    else if (item.status === 'approved') approved.push(item)
    else archived.push(item)
  }
  return { pending, approved, archived }
}

// 只有老板能批准或驳回待审批建议卡。
export function canReviewProposal(isOwner: boolean, proposal: Pick<SkillProposal, 'status'>): boolean {
  return isOwner && proposal.status === 'pending'
}

// 提议人本人或老板可以撤回待审批建议卡。
export function canWithdrawProposal(
  isOwner: boolean,
  staffId: string | null | undefined,
  proposal: Pick<SkillProposal, 'status' | 'proposed_by'>
): boolean {
  if (proposal.status !== 'pending') return false
  return isOwner || (!!staffId && proposal.proposed_by === staffId)
}

// 只有老板能停用已生效的 SOP。
export function canDisableProposal(isOwner: boolean, proposal: Pick<SkillProposal, 'status'>): boolean {
  return isOwner && proposal.status === 'approved'
}

// 待审批的建议如果是在修改某条已生效的 SOP，返回被它替代的那条；两者靠系统标识对应，页面不显示标识。
export function replacedSkill(
  approved: readonly SkillProposal[],
  proposal: Pick<SkillProposal, 'slug'> | undefined
): SkillProposal | undefined {
  return proposal && approved.find(item => item.slug === proposal.slug)
}

export function formatSkillRuns(runs: readonly string[]): string {
  const labels = SKILL_RUN_OPTIONS
    .filter(opt => runs.includes(opt.value))
    .map(opt => opt.label)
  return labels.length ? labels.join('，') : runs.join('，')
}

export function validateSkillDraft(draft: SkillDraftInput): SkillValidationError | null {
  const title = draft.title.trim()
  if (!title || runeLength(title) > SKILL_LIMITS.title) {
    return { field: 'title', message: `技能标题不能为空且不超过 ${SKILL_LIMITS.title} 字` }
  }
  if (hasControlOrNewline(title)) {
    return { field: 'title', message: '技能标题不能包含换行或控制字符' }
  }

  const summary = draft.summary.trim()
  if (!summary || runeLength(summary) > SKILL_LIMITS.summary) {
    return { field: 'summary', message: `技能简介不能为空且不超过 ${SKILL_LIMITS.summary} 字` }
  }
  if (hasControlOrNewline(summary)) {
    return { field: 'summary', message: '技能简介不能包含换行或控制字符' }
  }

  const runs = draft.runs.filter(r => VALID_RUNS.has(r))
  if (!runs.length) {
    return { field: 'runs', message: '请至少选择一个适用运行范围' }
  }

  const body = draft.body.trim()
  if (!body || runeLength(body) > SKILL_LIMITS.body) {
    return { field: 'body', message: `技能正文不能为空且不超过 ${SKILL_LIMITS.body} 字` }
  }

  const sourceNote = draft.sourceNote.trim()
  if (runeLength(sourceNote) > SKILL_LIMITS.sourceNote) {
    return { field: 'sourceNote', message: `来源说明不能超过 ${SKILL_LIMITS.sourceNote} 字` }
  }

  return null
}

export function validateReviewReason(reason: string, required: boolean): string | null {
  const trimmed = reason.trim()
  if (required && !trimmed) return `请填写驳回理由，不超过 ${SKILL_LIMITS.reviewReason} 字`
  if (runeLength(trimmed) > SKILL_LIMITS.reviewReason) {
    return `${required ? '驳回理由' : '审批备注'}不能超过 ${SKILL_LIMITS.reviewReason} 字`
  }
  return null
}

// 维护待审批列表的展开态：已存在的条目保持用户当前展开/收起状态，防止刷新或数量跨过 3 条时整组抖动；
// 初次出现的条目在待审数 <= 3 时默认展开，刚新建提交的条目（forceOpenId）总是展开。
export function syncPendingOpenState(
  prev: Readonly<Record<string, boolean>>,
  pendingIds: readonly string[],
  forceOpenId?: string
): Record<string, boolean> {
  const defaultOpen = pendingIds.length <= 3
  const next: Record<string, boolean> = {}
  for (const id of pendingIds) {
    if (forceOpenId && id === forceOpenId) next[id] = true
    else if (id in prev) next[id] = !!prev[id]
    else next[id] = defaultOpen
  }
  return next
}
