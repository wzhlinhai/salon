import { describe, expect, it } from 'vitest'
import { taskMeta, taskRepeatText, type StaffTask } from '../../app/utils/aiTasks'
import { reminderSubjectLink } from '../../app/utils/inbox'

const task = (extra: Partial<StaffTask>) => ({
  id: 't1', title: '报营业额', prompt: 'p', repeat: 'daily', at_time: '09:00', weekdays: [], month_day: null,
  status: 'active', due_at: '2026-12-31T09:00:00+08:00', last_run_at: null, conversation_id: null, ...extra
}) as StaffTask
const now = new Date('2026-12-30T12:00:00+08:00')

describe('定时任务的说明', () => {
  it('写清重复方式', () => {
    expect(taskRepeatText(task({ repeat: 'weekly', weekdays: [1, 5, 7] }))).toBe('每周一、五、日 09:00')
    expect(taskRepeatText(task({ repeat: 'monthly', month_day: 5 }))).toBe('每月 5 日 09:00')
  })

  it('接着写下次时间或状态', () => {
    expect(taskMeta(task({}), now)).toBe('每天 09:00，下次 12月31日 09:00')
    expect(taskMeta(task({ status: 'paused' }), now)).toBe('每天 09:00，已暂停')
    expect(taskMeta(task({ repeat: 'once' }), now)).toBe('下次 12月31日 09:00')
    expect(taskMeta(task({ repeat: 'once', status: 'done', last_run_at: '2026-12-30T09:00:00+08:00' }), now)).toBe('已于 09:00 执行')
  })

  it('结果提醒打开对话，不换页', () => {
    const reminder = { subject_kind: 'ai_conversation', subject_id: 'c1', notifications: [] } as unknown as Parameters<typeof reminderSubjectLink>[0]
    expect(reminderSubjectLink(reminder, () => false)).toEqual({ conversation: 'c1', label: '打开对话' })
  })
})
