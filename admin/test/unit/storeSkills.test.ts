import { describe, expect, it } from 'vitest'
import {
  canDisableProposal,
  canReviewProposal,
  canWithdrawProposal,
  formatSkillRuns,
  groupSkillProposals,
  replacedSkill,
  SKILL_LIMITS,
  syncPendingOpenState,
  validateReviewReason,
  validateSkillDraft,
  type SkillProposal
} from '~/utils/storeSkills'

function makeProposal(overrides: Partial<SkillProposal> = {}): SkillProposal {
  return {
    id: '00000000-0000-0000-0000-000000000001',
    slug: 'perm_aftercare',
    title: '烫发售后回访标准',
    summary: '烫发离店后三天回访与返修接待流程',
    runs: ['chat', 'store'],
    body: '离店前提醒 48 小时内不洗头。',
    source_kind: 'manual',
    source_note: '',
    status: 'pending',
    proposed_by: 'staff-1',
    proposer_name: '小美',
    proposed_at: '2026-12-28T02:00:00Z',
    review_reason: '',
    updated_at: '2026-12-28T02:00:00Z',
    ...overrides
  }
}

describe('门店 SOP 建议卡分层与权限', () => {
  it('按待审批、已生效、历史记录（已驳回、撤回、替代、停用）准确分层', () => {
    const grouped = groupSkillProposals([
      makeProposal({ id: '1', status: 'pending' }),
      makeProposal({ id: '2', status: 'approved' }),
      makeProposal({ id: '3', status: 'rejected' }),
      makeProposal({ id: '4', status: 'withdrawn' }),
      makeProposal({ id: '5', status: 'superseded' }),
      makeProposal({ id: '6', status: 'disabled' })
    ])
    expect(grouped.pending.map(p => p.id)).toEqual(['1'])
    expect(grouped.approved.map(p => p.id)).toEqual(['2'])
    expect(grouped.archived.map(p => p.id)).toEqual(['3', '4', '5', '6'])
  })

  it('红线：只有老板可审批待审批建议卡，非老板或非待审批一律不可审批', () => {
    expect(canReviewProposal(true, makeProposal({ status: 'pending' }))).toBe(true)
    expect(canReviewProposal(false, makeProposal({ status: 'pending' }))).toBe(false)
    expect(canReviewProposal(true, makeProposal({ status: 'approved' }))).toBe(false)
    expect(canReviewProposal(true, makeProposal({ status: 'rejected' }))).toBe(false)
    expect(canReviewProposal(true, makeProposal({ status: 'withdrawn' }))).toBe(false)
  })

  it('提议人本人或老板可撤回待审批建议卡，他人不可撤回，已处理不可撤回', () => {
    const p = makeProposal({ status: 'pending', proposed_by: 'staff-1' })
    expect(canWithdrawProposal(false, 'staff-1', p)).toBe(true)
    expect(canWithdrawProposal(false, 'staff-2', p)).toBe(false)
    expect(canWithdrawProposal(true, 'owner-1', p)).toBe(true)
    expect(canWithdrawProposal(true, 'owner-1', makeProposal({ status: 'approved', proposed_by: 'staff-1' }))).toBe(false)
  })

  it('红线：只有老板能停用，且只能停用已生效的 SOP', () => {
    expect(canDisableProposal(true, makeProposal({ status: 'approved' }))).toBe(true)
    expect(canDisableProposal(false, makeProposal({ status: 'approved' }))).toBe(false)
    for (const status of ['pending', 'rejected', 'withdrawn', 'superseded', 'disabled'] as const) {
      expect(canDisableProposal(true, makeProposal({ status }))).toBe(false)
    }
  })

  it('按标识找出待审建议要替代的已生效 SOP，新建的没有', () => {
    const active = makeProposal({ id: '2', status: 'approved', title: '旧版' })
    expect(replacedSkill([active], makeProposal({ id: '9' }))?.title).toBe('旧版')
    expect(replacedSkill([active], makeProposal({ slug: 'sop_other' }))).toBeUndefined()
    expect(replacedSkill([active], undefined)).toBeUndefined()
  })

  it('运行范围按固定顺序格式化并用中文逗号隔开', () => {
    expect(formatSkillRuns(['store', 'chat'])).toBe('员工对话，门店运行')
    expect(formatSkillRuns(['staff'])).toBe('员工运行')
  })
})

describe('门店 SOP 表单与审批备注校验', () => {
  const validDraft = {
    title: '烫发售后回访标准',
    summary: '烫发后三天回访与护理提醒',
    runs: ['chat'],
    body: '离店前提醒 48 小时内不洗头。',
    sourceNote: '晨会复盘'
  }

  it('合法草稿通过校验', () => {
    expect(validateSkillDraft(validDraft)).toBeNull()
  })

  it('拦截空值、换行、未选运行范围与超长字段', () => {
    expect(validateSkillDraft({ ...validDraft, title: '  ' })?.field).toBe('title')
    expect(validateSkillDraft({ ...validDraft, title: '标题\n换行' })?.field).toBe('title')
    expect(validateSkillDraft({ ...validDraft, summary: '' })?.field).toBe('summary')
    expect(validateSkillDraft({ ...validDraft, summary: '第一行\n第二行' })?.field).toBe('summary')
    expect(validateSkillDraft({ ...validDraft, runs: [] })?.field).toBe('runs')
    expect(validateSkillDraft({ ...validDraft, runs: ['digest'] })?.field).toBe('runs')
    expect(validateSkillDraft({ ...validDraft, body: '护'.repeat(SKILL_LIMITS.body + 1) })?.field).toBe('body')
    expect(validateSkillDraft({ ...validDraft, sourceNote: '注'.repeat(SKILL_LIMITS.sourceNote + 1) })?.field).toBe('sourceNote')
  })

  it('驳回理由必填且不超过 200 字；审批备注选填但同样限长', () => {
    expect(validateReviewReason('', true)).toContain('请填写驳回理由')
    expect(validateReviewReason('本季不执行', true)).toBeNull()
    expect(validateReviewReason('因'.repeat(SKILL_LIMITS.reviewReason + 1), true)).toContain('不能超过 200 字')
    expect(validateReviewReason('', false)).toBeNull()
    expect(validateReviewReason('批'.repeat(SKILL_LIMITS.reviewReason + 1), false)).toContain('不能超过 200 字')
  })

  it('待审批展开态在 3 条变 4 条刷新时不折叠既有已展开项，且新建项自动展开', () => {
    const initial = syncPendingOpenState({}, ['a', 'b', 'c'])
    expect(initial).toEqual({ a: true, b: true, c: true })

    // 用户手动折叠了 b，随后新增第 4 条 d：a/c 保持展开、b 保持折叠、新建 d 自动展开。
    const afterToggle = { ...initial, b: false }
    const afterCreate = syncPendingOpenState(afterToggle, ['d', 'a', 'b', 'c'], 'd')
    expect(afterCreate).toEqual({ d: true, a: true, b: false, c: true })

    // d 被审批移除后，状态表同步清理已不存在的键。
    expect(syncPendingOpenState(afterCreate, ['a', 'b', 'c'])).toEqual({ a: true, b: false, c: true })
  })
})
