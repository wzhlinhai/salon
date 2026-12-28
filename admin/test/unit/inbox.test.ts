import { describe, expect, it } from 'vitest'
import type { components } from '~/utils/api'
import { applyOptimisticReminderRead, groupInbox, OPTIMISTIC_READ_MARK, reminderUnread, restoreOptimisticReminderRead } from '~/utils/inbox'

type Draft = components['schemas']['Draft']
type MyReminder = components['schemas']['MyReminder']

const ME = 'me'

function draft(id: string, over: Partial<Draft> = {}): Draft {
  return {
    id, initiator: 'boss', operation: 'open_order', utterance: '', params: {}, original_params: {}, summary: id,
    status: 'pending', version: 1, business_date: '2026-11-30', expires_at: '2026-12-01T00:00:00Z',
    created_at: '2026-11-30T01:00:00Z', decided_at: null, decided_by: null, reject_reason: null,
    can_confirm: true, reminder_id: null, ...over
  } as Draft
}

function reminder(id: string, over: Partial<MyReminder> = {}): MyReminder {
  return {
    id, tier: 'now', subject_kind: 'coupon_redemption', subject_id: id, body: id, sent_at: '2026-11-30T01:00:00Z',
    read_at: null, replies: [], notifications: [], drafts: [], ...over
  } as MyReminder
}

describe('groupInbox', () => {
  it('计数 = 能确认的草稿 + 没看过的提醒；看过的不计但留在「已看过」', () => {
    const g = groupInbox(
      [draft('d1'), draft('d2')],
      [reminder('r1'), reminder('r2', { read_at: '2026-11-30T02:00:00Z' })],
      ME
    )
    expect(g.count).toBe(3)
    expect(g.confirm.map(e => e.kind === 'draft' && e.draft.id)).toEqual(['d1', 'd2'])
    expect(g.reminders).toHaveLength(1)
    expect(g.seen.map(e => e.kind === 'reminder' && e.reminder.id)).toEqual(['r2'])
  })

  it('带能确认草稿的提醒合成一条放进「要你确认」，草稿不再单独出现，件数按草稿算', () => {
    const g = groupInbox([draft('d1', { reminder_id: 'r1' })], [reminder('r1')], ME)
    expect(g.confirm).toHaveLength(1)
    const entry = g.confirm[0]!
    expect(entry.kind).toBe('reminder')
    expect(entry.kind === 'reminder' && entry.drafts.map(d => d.id)).toEqual(['d1'])
    expect(g.reminders).toHaveLength(0)
    expect(g.count).toBe(1)
  })

  it('带着本人没处理的交办，看过了也留在「提醒」并计数', () => {
    const read = '2026-11-30T02:00:00Z'
    const g = groupInbox([], [
      reminder('asked', { read_at: read, request: { id: 'q1', kind: 'ask', options: ['yes', 'no'] } }),
      reminder('plain', { read_at: read })
    ], ME)
    expect(g.reminders.map(e => e.kind === 'reminder' && e.reminder.id)).toEqual(['asked'])
    expect(g.seen.map(e => e.kind === 'reminder' && e.reminder.id)).toEqual(['plain'])
    expect(g.count).toBe(1)
  })

  it('指向不在列表里的提醒（折进汇总、还没发）的草稿当独立草稿', () => {
    const g = groupInbox([draft('d1', { reminder_id: 'gone' })], [], ME)
    expect(g.confirm.map(e => e.kind)).toEqual(['draft'])
  })

  it('我起草、我不能确认的放「我起草的」，不计数；挂在提醒下的跟着提醒走', () => {
    const g = groupInbox(
      [draft('mine', { initiator: ME, can_confirm: false }), draft('attached', { initiator: ME, can_confirm: false, reminder_id: 'r1' }), draft('other', { can_confirm: false })],
      [reminder('r1', { read_at: '2026-11-30T02:00:00Z' })],
      ME
    )
    expect(g.mine.map(d => d.id)).toEqual(['mine'])
    expect(g.count).toBe(0)
    const seen = g.seen[0]!
    expect(seen.kind === 'reminder' && seen.drafts.map(d => d.id)).toEqual(['attached'])
  })

  it('已处理的草稿不进任何一组', () => {
    const g = groupInbox([draft('d1', { status: 'confirmed', can_confirm: false })], [], ME)
    expect(g.confirm).toHaveLength(0)
    expect(g.count).toBe(0)
  })

  it('提醒按「要马上处理」→ 当日 → 每周排，同档新的在前；后续没读也算没看过', () => {
    const g = groupInbox([], [
      reminder('weekly', { tier: 'weekly', sent_at: '2026-11-30T09:00:00Z' }),
      reminder('daily', { tier: 'daily', sent_at: '2026-11-30T08:00:00Z' }),
      reminder('now-old', { tier: 'now', sent_at: '2026-11-30T01:00:00Z' }),
      reminder('now-new', { tier: 'now', sent_at: '2026-11-30T01:00:00Z', read_at: '2026-11-30T01:30:00Z', replies: [{ id: 'x', body: '又来', sent_at: '2026-11-30T05:00:00Z', read_at: null } as MyReminder['replies'][number]] })
    ], ME)
    expect(g.reminders.map(e => e.kind === 'reminder' && e.reminder.id)).toEqual(['now-new', 'now-old', 'daily', 'weekly'])
    expect(g.count).toBe(4)
  })

  it('乐观标已读使用非时钟占位标记并可完整回滚，不覆盖原本已有的后端时间', () => {
    const serverRead = '2026-11-30T01:30:00Z'
    const item = reminder('r1', {
      read_at: null,
      replies: [
        { id: 'rep1', body: '已读', sent_at: '2026-11-30T01:20:00Z', read_at: serverRead } as MyReminder['replies'][number],
        { id: 'rep2', body: '未读', sent_at: '2026-11-30T02:00:00Z', read_at: null } as MyReminder['replies'][number]
      ],
      notifications: [
        { id: 'n1', subject_kind: 'order', body: '汇总项', sent_at: '2026-11-30T02:10:00Z', read_at: null } as MyReminder['notifications'][number]
      ]
    })
    expect(reminderUnread(item)).toBe(true)

    const snapshot = applyOptimisticReminderRead(item)
    expect(item.read_at).toBe(OPTIMISTIC_READ_MARK)
    expect(item.replies[0]!.read_at).toBe(serverRead)
    expect(item.replies[1]!.read_at).toBe(OPTIMISTIC_READ_MARK)
    expect(item.notifications[0]!.read_at).toBe(OPTIMISTIC_READ_MARK)
    expect(reminderUnread(item)).toBe(false)
    expect(groupInbox([], [item], ME).seen).toHaveLength(1)
    expect(groupInbox([], [item], ME).count).toBe(0)

    restoreOptimisticReminderRead(item, snapshot)
    expect(item.read_at).toBeNull()
    expect(item.replies[0]!.read_at).toBe(serverRead)
    expect(item.replies[1]!.read_at).toBeNull()
    expect(item.notifications[0]!.read_at).toBeNull()
    expect(reminderUnread(item)).toBe(true)
  })
})
