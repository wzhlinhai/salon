import { describe, expect, it } from 'vitest'
import { alertText, draftRows, fillRows, operationName, percentText, resultFigures, secondsText, unused, type AiResults } from '~/utils/aiResults'

const none = {
  execution: { chat_turns: 0, drafts_total: 0, drafts_confirmed: 0, drafts_confirmed_modified: 0, drafts_rejected: 0, drafts_expired: 0, direct_actions: 0, direct_undone: 0, by_operation: [] },
  slotfill: { total: 0, direct: 0, draft: 0, choice: 0, missing: 0, conflict: 0, error: 0, one_shot_rate: 0 },
  proactive: { reminders_sent: 0, reminders_acted: 0 }
} as unknown as AiResults
const used = {
  ...none,
  execution: { ...none.execution, drafts_total: 12, drafts_confirmed: 6, drafts_confirmed_modified: 2, drafts_rejected: 1, drafts_expired: 1, direct_actions: 20 },
  slotfill: { ...none.slotfill, total: 8, direct: 1, draft: 5, choice: 2 }
}

describe('AI 成效', () => {
  it('采纳率只除以已有结果的草稿，等待确认的不算', () => {
    expect(resultFigures(used)[0]).toMatchObject({ text: '80%', note: '10 份里确认了 8 份' })
    expect(draftRows(used).at(-1)).toEqual({ label: '等待确认', value: 2 })
  })

  it('一次都没发生写还没有，发生了但为零写 0%', () => {
    expect(resultFigures(none).map(f => f.text)).toEqual(['', '', '', ''])
    expect(resultFigures(used)[2]).toMatchObject({ text: '0%', note: '直接做了 20 次，撤回 0 次' })
    expect(percentText(0, 0)).toBe('')
    expect(unused(none)).toBe(true)
    expect(unused(used)).toBe(false)
  })

  it('直接做成和一次起好草稿都算一句话办成', () => {
    expect(fillRows(used)[0]).toEqual({ label: '一句话办成', value: 6 })
  })

  it('用时没有数时不写 0 秒', () => {
    expect([0, 1234, 9949, 9960].map(secondsText)).toEqual(['', '1.2 秒', '9.9 秒', '10 秒'])
  })

  it('不把内部名字露给店主', () => {
    expect(operationName('open_order')).toBe('开单')
    expect(operationName('future_thing')).toBe('其他操作')
    expect(alertText({ kind: 'tool_errors:fill_order', detail: '工具 fill_order 近 24 小时报错率过高（第 2 次触发）' })).not.toContain('fill_order')
    expect(alertText({ kind: 'spend_80', detail: '今日 AI 花费达到预算 80%（第 3 次触发）' })).toBe('今日 AI 花费达到预算 80%')
  })
})
