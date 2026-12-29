// 门店 SOP 技能建议卡页面的纯逻辑：状态分层、权限判断、运行范围文案与表单校验（与后端 internal/storeskills 口径一致）。
import type { components } from '~/utils/api'
import { formatStamp } from '~/utils/datetime'

export type SkillProposal = components['schemas']['Proposal']
export type SkillRun = 'chat' | 'staff' | 'store'

export const SKILL_LIMITS = {
  title: 80,
  summary: 120,
  body: 1500,
  reviewReason: 200,
  maxApproved: 30
} as const

export const SKILL_STATUS_LABELS: Record<SkillProposal['status'], string> = {
  pending: '待审批',
  approved: '已生效',
  rejected: '已驳回',
  withdrawn: '已撤回',
  superseded: '已替代',
  disabled: '已停用'
}

export interface SkillDraftInput {
  title: string
  summary: string
  body: string
}

export interface SkillValidationError {
  field: 'title' | 'summary' | 'body'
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

// 员工对话之外（员工和门店的后台运行）也用这条 SOP。
export function worksInBackground(runs: readonly string[]): boolean {
  return runs.some(run => run !== 'chat')
}

// 表单只有「自动办事时也照做」一个开关。开关没动时原样保留旧的范围，不改掉 AI 起草时定的。
export function withBackground(before: readonly string[] | undefined, on: boolean): SkillRun[] {
  if (before?.length && worksInBackground(before) === on) return [...before] as SkillRun[]
  return on ? ['chat', 'staff', 'store'] : ['chat']
}

// 待批准那一行右边：谁写的、什么时候。AI 起草的要写明。
export function proposalMeta(item: SkillProposal): string {
  const who = item.source_kind === 'ai_proposal' ? 'AI 起草' : item.proposer_name
  return [who, formatStamp(item.proposed_at)].filter(Boolean).join('，')
}

export function validateSkillDraft(draft: SkillDraftInput): SkillValidationError | null {
  const title = draft.title.trim()
  if (!title || runeLength(title) > SKILL_LIMITS.title) {
    return { field: 'title', message: `请填写名称，不超过 ${SKILL_LIMITS.title} 字` }
  }
  if (hasControlOrNewline(title)) {
    return { field: 'title', message: '名称不能换行' }
  }

  const summary = draft.summary.trim()
  if (!summary || runeLength(summary) > SKILL_LIMITS.summary) {
    return { field: 'summary', message: `请填写什么时候用，不超过 ${SKILL_LIMITS.summary} 字` }
  }
  if (hasControlOrNewline(summary)) {
    return { field: 'summary', message: '这一格不能换行' }
  }

  const body = draft.body.trim()
  if (!body || runeLength(body) > SKILL_LIMITS.body) {
    return { field: 'body', message: `请填写做法，不超过 ${SKILL_LIMITS.body} 字` }
  }

  return null
}

export function validateRejectReason(reason: string): string | null {
  const length = runeLength(reason.trim())
  return length && length <= SKILL_LIMITS.reviewReason ? null : `请填写理由，不超过 ${SKILL_LIMITS.reviewReason} 字`
}
