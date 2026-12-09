import type { Page } from '@playwright/test'
import { expect, test } from '@playwright/test'
import { hire, login } from './helpers'

// 员工对话每一轮的调用过程（工单 #639）：AI 面板右上角打开，展开一轮看工具调用。
// 别人的对话看不到由后端测试（storeai TestChatTurnsScope）管：e2e 环境不开 AI，造不出真实的对话。

const conversationID = '00000000-0000-4000-8000-00000000c639'

// 面板里的对话和调用过程都用模拟的：调用过程要真模型跑过才有，e2e 不调模型。
async function mockConversation(page: Page) {
  const now = Date.now()
  const at = (minutes: number) => new Date(now - minutes * 60_000).toISOString()
  await page.route('**/api/ops/list_ai_conversations', route => route.fulfill({
    json: { conversations: [{ id: conversationID, title: '今天实收多少', archived: false, updated_at: at(1) }] }
  }))
  await page.route('**/api/ops/get_ai_conversation', route => route.fulfill({
    json: {
      id: conversationID, title: '今天实收多少', archived: false, pending: false,
      messages: [
        { id: 'm1', role: 'user', content: '今天实收多少', editing: null, created_at: at(2), drafts: [], failed: false, analyses: [] },
        { id: 'm2', role: 'assistant', content: '今天实收 1288 元。', editing: null, created_at: at(1), drafts: [], failed: false, analyses: [] }
      ]
    }
  }))
  const turn = { id: 't2', started_at: at(2), ok: true, failure: null, expired: false, duration_ms: 3200, first_reply_ms: 900, model_calls: 3, tool_calls: 2, failed_tool_calls: 1 }
  const expired = { id: 't1', started_at: at(60 * 24 * 8), ok: true, failure: null, expired: true, duration_ms: 2100, first_reply_ms: 700, model_calls: 2, tool_calls: null, failed_tool_calls: null }
  const turnBodies: Record<string, unknown>[] = []
  await page.route('**/api/ops/list_ai_chat_turns', route => route.fulfill({ json: { turns: [expired, turn] } }))
  await page.route('**/api/ops/get_ai_chat_turn', (route) => {
    turnBodies.push(route.request().postDataJSON())
    return route.fulfill({
      json: {
        turn, expired: false,
        steps: [
          { kind: 'user', text: '今天实收多少', tool_call_id: '', tool_name: '', arguments: '', finished: false, failed: false, result: '', result_truncated: false },
          { kind: 'tool_call', text: '', tool_call_id: 'c1', tool_name: 'get_day_summary', arguments: '{"date":"2026-12-09"}', finished: true, failed: true, result: '日期格式不对', result_truncated: false },
          { kind: 'tool_call', text: '', tool_call_id: 'c2', tool_name: 'get_day_summary', arguments: '{}', finished: true, failed: false, result: '{"collected":"1288.00"}', result_truncated: false },
          { kind: 'reply', text: '今天实收 1288 元。', tool_call_id: '', tool_name: '', arguments: '', finished: false, failed: false, result: '', result_truncated: false }
        ]
      }
    })
  })
  return { turnBodies }
}

test('打开这一轮的调用过程：看到工具调用，失败的标出，参数默认折叠；过期的说已过期', async ({ page }) => {
  const stylist = await hire('发型师')
  const { turnBodies } = await mockConversation(page)
  await login(page, stylist.account, stylist.password)
  await page.getByTestId('ai-fab').click()
  const panel = page.getByRole('dialog', { name: '问 AI' })
  await expect(panel.getByTestId('ai-trace-open')).toHaveCount(0)
  await panel.getByTestId('ai-history-trigger').click()
  await page.getByTestId('ai-history-item').filter({ hasText: '今天实收多少' }).locator('button').first().click()
  await expect(panel.getByText('今天实收 1288 元。')).toBeVisible()

  await panel.getByTestId('ai-trace-open').click()
  const trace = page.getByRole('dialog', { name: '调用过程' })
  const turns = trace.getByTestId('ai-trace-turn')
  await expect(turns).toHaveCount(2)
  await expect(turns.nth(1)).toContainText('3.2 秒 · 2 次工具')
  await expect(turns.nth(1).getByTestId('ai-trace-turn-failed')).toHaveText('1 次工具失败')

  await turns.nth(1).locator('summary').first().click()
  const calls = turns.nth(1).getByTestId('ai-trace-call')
  await expect(calls).toHaveCount(2)
  expect(turnBodies).toEqual([{ conversation_id: conversationID, id: 't2' }])
  await expect(calls.nth(0).getByTestId('ai-trace-call-failed')).toBeVisible()
  await expect(calls.nth(1).getByTestId('ai-trace-call-failed')).toHaveCount(0)
  // 参数和结果默认折叠，点开才看到。
  await expect(calls.nth(0).getByText('日期格式不对')).toBeHidden()
  await calls.nth(0).locator('summary').click()
  await expect(calls.nth(0).getByText('日期格式不对')).toBeVisible()
  await expect(calls.nth(0).getByText('"date": "2026-12-09"')).toBeVisible()

  await turns.nth(0).locator('summary').first().click()
  await expect(turns.nth(0).getByTestId('ai-trace-expired')).toHaveText('调用过程已过期（只保留 7 天）。')
  expect(turnBodies).toHaveLength(1)
})
