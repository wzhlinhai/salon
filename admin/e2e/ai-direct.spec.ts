import type { Page } from '@playwright/test'
import { expect, test } from '@playwright/test'
import { aiPanel, minutesAgo, mockAiAction, mockAiConversation, mockAiMessage, openAiConversation } from './fixtures/aiMock'
import { deferred, loginOwner, switchUser } from './fixtures/ui'
import { hire, login } from './helpers'

// AI 直接执行低风险操作（工单 #644，ADR-0014）：对话里一行「已执行」和具体更改，当天可撤回一次；设置里每项一个开关。
// e2e 环境不开 AI，直接执行造不出来：对话用模拟的；真正的执行、撤回规则（权限、营业日、只撤一次）由后端测试管。

const conversationID = '00000000-0000-4000-8000-00000000c644'

function action(id: string, summary: string, extra: Partial<{ undoable: boolean, undone: boolean }> = {}) {
  return mockAiAction({ id, summary, ...extra })
}

function mockDirectConversation(page: Page, messages?: object[]) {
  return mockAiConversation(page, {
    id: conversationID,
    title: '阿峰先休息',
    messages: messages ?? [
      mockAiMessage('user', '阿峰先休息 20 分钟，再把小林的占位取消', { id: 'm1', created_at: minutesAgo(2) }),
      mockAiMessage('assistant', '已经让阿峰休息 20 分钟，小林的占位也取消了，今天营业结束前都可以撤回。', {
        id: 'm2',
        created_at: minutesAgo(1),
        actions: [
          action('a1', '已改：阿峰休息 20 分钟（剪发牌）'),
          action('a2', '已改：取消小林 15:00–16:00 的占位'),
          action('a3', '已改：小林入轮牌', { undoable: false }),
          action('a4', '已改：小林离开轮牌', { undoable: false, undone: true })
        ]
      })
    ]
  })
}

test('对话里 AI 直接改的显示「已执行」，能撤回的撤回一次；撤不了的不给按钮，后端拒绝时说原因', async ({ page }) => {
  const manager = await hire('店长')
  await mockDirectConversation(page)
  const undoBodies: unknown[] = []
  await page.route('**/api/ops/undo_ai_action', (route) => {
    const body = route.request().postDataJSON() as { id: string }
    undoBodies.push(body)
    if (body.id === 'a2') return route.fulfill({ status: 422, contentType: 'application/json', body: JSON.stringify({ detail: '撤回不了：这个占位已经有预约用到了（执行之后又有变化用到了它，请手动改）' }) })
    return route.fulfill({ json: action('a1', '已改：阿峰休息 20 分钟（剪发牌）', { undoable: false, undone: true }) })
  })
  await login(page, manager.account, manager.password)
  const panel = await openAiConversation(page, '阿峰先休息')

  const rows = panel.getByTestId('ai-action')
  await expect(rows).toHaveCount(4)
  await expect(rows.nth(0)).toContainText('已执行')
  await expect(rows.nth(0)).toContainText('阿峰休息 20 分钟（剪发牌）')
  await expect(rows.nth(0)).not.toContainText('已改：')
  await expect(rows.nth(0).getByTestId('ai-action-undo')).toHaveAccessibleName('撤回更改')
  await expect(panel.getByTestId('ai-rewind')).toHaveAccessibleName(/撤回.*消息.*更改不撤销/)
  await expect(rows.nth(2).getByTestId('ai-action-undo')).toHaveCount(0)
  await expect(rows.nth(3)).toContainText('已撤回')
  await expect(rows.nth(3).getByTestId('ai-action-undo')).toHaveCount(0)

  await rows.nth(0).getByTestId('ai-action-undo').click()
  await expect(rows.nth(0)).toHaveAttribute('data-undone', 'true')
  await expect(rows.nth(0)).toContainText('已撤回')
  await expect(rows.nth(0).getByTestId('ai-action-undo')).toHaveCount(0)

  // 关闭侧栏会卸载回执组件。重开同一段对话不能把已经撤回的更改又显示成可撤回。
  await page.keyboard.press('Escape')
  await expect(panel).toHaveCount(0)
  await page.getByTestId('ai-fab').click()
  await expect(rows.nth(0)).toContainText('已撤回')
  await expect(rows.nth(0)).not.toContainText('已执行')
  await expect(rows.nth(0).getByTestId('ai-action-undo')).toHaveCount(0)

  await rows.nth(1).getByTestId('ai-action-undo').click()
  await expect(page.getByText('撤回不了：这个占位已经有预约用到了（执行之后又有变化用到了它，请手动改）', { exact: true })).toBeVisible()
  await expect(rows.nth(1).getByTestId('ai-action-undo')).toBeVisible()
  await expect(rows.nth(1)).toContainText('已执行')
  expect(undoBodies).toEqual([{ id: 'a1' }, { id: 'a2' }])
})

test('撤回中重开原对话仍只撤一次，随后取到旧快照也不能再撤；换人后不沿用状态', async ({ page }) => {
  const manager = await hire('店长')
  await mockDirectConversation(page)
  const held = deferred()
  let calls = 0
  await page.route('**/api/ops/undo_ai_action', async (route) => {
    calls++
    await held.promise
    await route.fulfill({ json: action('a1', '已改：阿峰休息 20 分钟（剪发牌）', { undoable: false, undone: true }) })
  })
  await loginOwner(page)
  const panel = await openAiConversation(page, '阿峰先休息')
  const row = panel.getByTestId('ai-action').first()
  const undo = row.getByTestId('ai-action-undo')

  async function reopen() {
    await panel.getByTestId('ai-new').click()
    await expect(row).toHaveCount(0)
    await panel.getByTestId('ai-history-trigger').click()
    await page.getByTestId('ai-history-item').locator('button').first().click()
    await expect(row).toBeVisible()
  }

  await undo.click()
  await expect.poll(() => calls).toBe(1)
  await reopen()
  await expect(undo).toBeDisabled()
  held.resolve()
  await expect(row).toContainText('已撤回')
  await reopen()
  await expect(row).toContainText('已撤回')
  await expect(undo).toHaveCount(0)
  expect(calls).toBe(1)

  // 不刷新页面，模拟新登录者收到相同编号，不能继承上一位的本地记录。
  await panel.locator('button[data-slot="close"]').click()
  await expect(panel).toHaveCount(0)
  await switchUser(page, manager.account, manager.password)
  await openAiConversation(page, '阿峰先休息')
  await expect(undo).toBeEnabled()
})

test('轮询时消息和回执编号都没变，也同步已撤回和撤回资格；旧快照不覆盖已撤回', async ({ page }) => {
  await mockDirectConversation(page)
  await page.route(`**/api/ai/conversations/${conversationID}/stream`, route => route.fulfill({ status: 404, json: {} }))
  let reads = 0
  await page.route('**/api/ops/get_ai_conversation', (route) => {
    const pending = ++reads === 1
    const actions = [
      action('a1', '已改：阿峰休息 20 分钟', { undone: !pending, undoable: pending }),
      action('a2', '已改：取消小林的占位', { undoable: pending }),
      action('a3', '已改：小林离开轮牌', { undone: pending, undoable: !pending })
    ]
    return route.fulfill({ json: {
      id: conversationID, title: '阿峰先休息', archived: false, pending,
      messages: [mockAiMessage('assistant', '已处理。', { id: 'm1', actions })]
    } })
  })
  await loginOwner(page)
  const panel = await openAiConversation(page, '阿峰先休息')
  const rows = panel.getByTestId('ai-action')
  await expect.poll(() => reads).toBe(2)
  await expect(rows.nth(0)).toContainText('已撤回')
  await expect(rows.nth(1)).toContainText('已执行')
  await expect(rows.nth(2)).toContainText('已撤回')
  await expect(panel.getByTestId('ai-action-undo')).toHaveCount(0)
})

test('没说话时只有一句问候，不写说明；没有回话时仍显示服务端挂在原消息上的执行回执', async ({ page }) => {
  const content = '阿峰先休息 20 分钟'
  const message = mockAiMessage('user', content, { id: 'm1', actions: [action('a1', '已改：阿峰休息 20 分钟（剪发牌）')] })
  await page.route('**/api/ops/send_ai_message', route => route.fulfill({ json: { conversation_id: conversationID, message_id: message.id, title: content } }))
  await page.route(`**/api/ai/conversations/${conversationID}/stream`, route => route.fulfill({ status: 404, json: {} }))
  await page.route('**/api/ops/get_ai_conversation', route => route.fulfill({
    json: { id: conversationID, title: content, archived: false, pending: false, messages: [message] }
  }))

  await loginOwner(page)
  await page.getByTestId('ai-fab').click()
  const panel = aiPanel(page)
  for (const expanded of [false, true]) {
    if (expanded) await panel.getByTestId('ai-expand').click()
    await expect(panel.getByTestId('ai-greeting')).toHaveText(/^(早|中午|下午|晚上|夜)/)
    await expect(panel.getByTestId('ai-messages')).not.toContainText('草稿须确认')
    await expect(panel.getByTestId('ai-action')).toHaveCount(0)
  }
  await panel.getByTestId('ai-input').fill(content)
  await panel.getByTestId('ai-input').press('Enter')
  await expect(panel.getByTestId('ai-action')).toContainText('已执行')
  await expect(panel.getByTestId('ai-action')).toContainText('阿峰休息 20 分钟（剪发牌）')
  await expect(panel.getByTestId('ai-action-undo')).toBeVisible()
  await expect(panel.getByTestId('draft-confirm')).toHaveCount(0)
})

test('回复中断也只按实际回执显示已执行，不凭回复文字判断', async ({ page }) => {
  await mockDirectConversation(page, [
    mockAiMessage('user', '阿峰先休息 20 分钟', { id: 'm1' }),
    mockAiMessage('assistant', '回复中断。', { id: 'm2', failed: true, actions: [action('a1', '已改：阿峰休息 20 分钟（剪发牌）')] }),
    mockAiMessage('user', '小林也休息了吗？', { id: 'm3' }),
    mockAiMessage('assistant', '不能确认是否已执行。', { id: 'm4', failed: true })
  ])
  await loginOwner(page)
  const panel = await openAiConversation(page, '阿峰先休息')
  const replies = panel.locator('[data-role="assistant"]')
  await expect(replies.first().getByTestId('ai-action')).toContainText('已执行')
  await expect(replies.last().getByTestId('ai-action')).toHaveCount(0)
  await expect(panel.getByTestId('ai-action-undo')).toHaveCount(1)
})

test('设置里每项直接执行一个开关，默认打开，关掉就只起草', async ({ page }) => {
  await loginOwner(page)
  const writes: unknown[] = []
  await page.route('**/api/ops/change_setting', async (route) => {
    writes.push(route.request().postDataJSON())
    await route.fulfill({ json: route.request().postDataJSON() })
  })
  await page.goto('/settings/ai')
  const group = page.locator('[data-ai-subgroup=direct]')
  await expect(group.locator('[data-setting^=ai_direct_]')).toHaveCount(9)
  const toggle = group.getByRole('switch', { name: '让员工休息', exact: true })
  await expect(toggle).toBeChecked()
  await toggle.click()
  await expect.poll(() => writes).toEqual([expect.objectContaining({ key: 'ai_direct_rest_staff', value: 'off' })])
})
