import { describe, expect, it } from 'vitest'
import type { components } from '~/utils/api'
import { reminderAiPrompt, reminderSubjectLink } from '~/utils/inbox'
import { inboxReconnectDelay, parseInboxSSE } from '~/utils/inboxStream'

type MyReminder = components['schemas']['MyReminder']

function makeReminder(overrides: Partial<MyReminder> = {}): MyReminder {
  return {
    id: 'r1',
    tier: 'now',
    subject_kind: 'appointment',
    subject_id: 's1',
    body: '王女士 14:00 预约待确认',
    sent_at: '2026-12-14T06:00:00Z',
    read_at: null,
    replies: [],
    notifications: [],
    request: null,
    ...overrides
  }
}

describe('parseInboxSSE', () => {
  it('解析 inbox_changed、urgent_reminder、draft_created 并保留未结束片段', () => {
    const first = parseInboxSSE(
      ': keep-alive\n\n'
      + 'event: urgent_reminder\ndata: {"kind":"urgent_reminder","reminder_id":"r1","tier":"now"}\n\n'
      + 'event: draft_created\ndata: {"kind":"draft_created","draft_id":"d1"}\n\n'
      + 'event: inbox_changed\ndata: {"kind":"inbox_'
    )
    expect(first.events).toEqual([
      { kind: 'urgent_reminder', reminder_id: 'r1', tier: 'now' },
      { kind: 'draft_created', draft_id: 'd1' }
    ])
    const second = parseInboxSSE(first.rest + 'changed"}\n\n')
    expect(second.events).toEqual([{ kind: 'inbox_changed' }])
    expect(second.rest).toBe('')
  })

  it('丢弃不认识的事件和坏 JSON', () => {
    const { events } = parseInboxSSE(
      'event: unknown\ndata: {"kind":"unknown"}\n\n'
      + 'event: inbox_changed\ndata: {bad\n\n'
      + 'event: inbox_changed\ndata: {}\n\n'
    )
    expect(events).toEqual([{ kind: 'inbox_changed' }])
  })
})

describe('inboxReconnectDelay', () => {
  it('按指数退避并封顶 30 秒', () => {
    expect(inboxReconnectDelay(0)).toBe(2000)
    expect(inboxReconnectDelay(1)).toBe(4000)
    expect(inboxReconnectDelay(2)).toBe(8000)
    expect(inboxReconnectDelay(3)).toBe(16000)
    expect(inboxReconnectDelay(4)).toBe(30000)
    expect(inboxReconnectDelay(10)).toBe(30000)
  })
})

describe('reminderSubjectLink & reminderAiPrompt', () => {
  const allowAll = () => true
  const denyAll = () => false

  it('覆盖全部业务主题深链并遵守权限', () => {
    const cases: Array<[string, string]> = [
      ['aftersale', '/aftersales'],
      ['payroll_month', '/payroll'],
      ['appointment', '/bookings'],
      ['order', '/cashier'],
      ['closing_day', '/closing'],
      ['ai_alert', '/ai-runs'],
      ['coupon_redemption', '/cashier'],
      ['trend_brief', '/reports/trends']
    ]
    for (const [kind, expectedPath] of cases) {
      expect(reminderSubjectLink(makeReminder({ subject_kind: kind }), allowAll)?.to).toBe(expectedPath)
    }
    expect(reminderSubjectLink(makeReminder({ subject_kind: 'aftersale' }), denyAll)).toBeNull()
    expect(reminderSubjectLink(makeReminder({ subject_kind: 'ai_alert' }), denyAll)?.to).toBe('/ai-runs')
  })

  it('汇总条目继承内部原通知的深链', () => {
    const digest = makeReminder({
      subject_kind: 'digest',
      notifications: [{ id: 'n1', subject_kind: 'aftersale', body: '有售后单待处理', sent_at: '2026-12-14T06:00:00Z', read_at: null }]
    })
    expect(reminderSubjectLink(digest, allowAll)?.to).toBe('/aftersales')
  })

  it('问 AI 预填带最新正文', () => {
    const item = makeReminder({
      body: '原提醒',
      replies: [{ id: 'rep1', body: '已过 15 分钟仍未到店', sent_at: '2026-12-14T06:15:00Z', read_at: null }]
    })
    expect(reminderAiPrompt(item)).toBe('帮我处理这条提醒：已过 15 分钟仍未到店')
  })
})
