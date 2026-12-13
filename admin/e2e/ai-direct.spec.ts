import type { Page } from '@playwright/test'
import { expect, test } from '@playwright/test'
import { hire, login, owner } from './helpers'

// AI 直接执行低风险操作（工单 #644，ADR-0014）：对话里一行「已执行」和具体更改，当天可撤回一次；设置里每项一个开关。
// e2e 环境不开 AI，直接执行造不出来：对话用模拟的；真正的执行、撤回规则（权限、营业日、只撤一次）由后端测试管。

const conversationID = '00000000-0000-4000-8000-00000000c644'

function action(id: string, summary: string, extra: Partial<{ undoable: boolean, undone: boolean }> = {}) {
  return { id, operation: 'rest_staff', changes: ['rotation'], summary, undoable: true, undone: false, undo_deadline: new Date(Date.now() + 3_600_000).toISOString(), ...extra }
}

async function mockConversation(page: Page, messages?: object[]) {
  const at = (minutes: number) => new Date(Date.now() - minutes * 60_000).toISOString()
  await page.route('**/api/ops/list_ai_conversations', route => route.fulfill({
    json: { conversations: [{ id: conversationID, title: '阿峰先休息', archived: false, updated_at: at(1) }] }
  }))
  await page.route('**/api/ops/get_ai_conversation', route => route.fulfill({
    json: {
      id: conversationID, title: '阿峰先休息', archived: false, pending: false,
      messages: messages ?? [
        { id: 'm1', role: 'user', content: '阿峰先休息 20 分钟，再把小林的占位取消', editing: null, created_at: at(2), drafts: [], failed: false, analyses: [], actions: [] },
        {
          id: 'm2', role: 'assistant', content: '已经让阿峰休息 20 分钟，小林的占位也取消了，今天营业结束前都可以撤回。', editing: null, created_at: at(1), drafts: [], failed: false, analyses: [],
          actions: [
            action('a1', '已改：阿峰休息 20 分钟（剪发牌）'),
            action('a2', '已改：取消小林 15:00–16:00 的占位'),
            action('a3', '已改：小林入轮牌', { undoable: false }),
            action('a4', '已改：小林离开轮牌', { undoable: false, undone: true })
          ]
        }
      ]
    }
  }))
}

async function openConversation(page: Page) {
  await page.getByTestId('ai-fab').click()
  const panel = page.getByRole('dialog', { name: '问 AI' })
  await panel.getByTestId('ai-history-trigger').click()
  await page.getByTestId('ai-history-item').filter({ hasText: '阿峰先休息' }).locator('button').first().click()
  return panel
}

test('对话里 AI 直接改的显示「已执行」，能撤回的撤回一次；撤不了的不给按钮，后端拒绝时说原因', async ({ page }) => {
  const manager = await hire('店长')
  await mockConversation(page)
  const undoBodies: unknown[] = []
  await page.route('**/api/ops/undo_ai_action', (route) => {
    const body = route.request().postDataJSON() as { id: string }
    undoBodies.push(body)
    if (body.id === 'a2') return route.fulfill({ status: 422, contentType: 'application/json', body: JSON.stringify({ detail: '撤回不了：这个占位已经有预约用到了（执行之后又有变化用到了它，请手动改）' }) })
    return route.fulfill({ json: action('a1', '已改：阿峰休息 20 分钟（剪发牌）', { undoable: false, undone: true }) })
  })
  await login(page, manager.account, manager.password)
  const panel = await openConversation(page)

  const rows = panel.getByTestId('ai-action')
  await expect(rows).toHaveCount(4)
  await expect(rows.nth(0)).toContainText('已执行')
  await expect(rows.nth(0)).toContainText('阿峰休息 20 分钟（剪发牌）')
  await expect(rows.nth(0)).not.toContainText('已改：')
  await expect(rows.nth(0).getByTestId('ai-action-undo')).toHaveAccessibleName('撤回更改')
  await expect(panel.getByTestId('ai-rewind')).toHaveAccessibleName(/撤回.*消息.*不撤销更改/)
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
  await mockConversation(page)
  let release = () => {}
  const held = new Promise<void>((resolve) => {
    release = resolve
  })
  let calls = 0
  await page.route('**/api/ops/undo_ai_action', async (route) => {
    calls++
    await held
    await route.fulfill({ json: action('a1', '已改：阿峰休息 20 分钟（剪发牌）', { undoable: false, undone: true }) })
  })
  await login(page, owner.account, owner.password)
  const panel = await openConversation(page)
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
  release()
  await expect(row).toContainText('已撤回')
  await reopen()
  await expect(row).toContainText('已撤回')
  await expect(undo).toHaveCount(0)
  expect(calls).toBe(1)

  // 不刷新页面，模拟新登录者收到相同编号，不能继承上一位的本地记录。
  await panel.locator('button[data-slot="close"]').click()
  await expect(panel).toHaveCount(0)
  await page.getByTestId('personal-menu').click()
  await page.getByRole('menuitem', { name: '退出登录' }).click()
  await expect(page).toHaveURL(/\/login$/)
  await page.getByLabel('账号').fill(manager.account)
  await page.getByLabel('密码').fill(manager.password)
  await page.getByRole('button', { name: '登录' }).click()
  await page.getByTestId('home-greeting').waitFor()
  await openConversation(page)
  await expect(undo).toBeEnabled()
})

test('轮询时消息和回执编号都没变，也同步已撤回和撤回资格；旧快照不覆盖已撤回', async ({ page }) => {
  await mockConversation(page)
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
      messages: [{ id: 'm1', role: 'assistant', content: '已处理。', created_at: new Date().toISOString(), drafts: [], failed: false, actions }]
    } })
  })
  await login(page, owner.account, owner.password)
  const panel = await openConversation(page)
  const rows = panel.getByTestId('ai-action')
  await expect.poll(() => reads).toBe(2)
  await expect(rows.nth(0)).toContainText('已撤回')
  await expect(rows.nth(1)).toContainText('已执行')
  await expect(rows.nth(2)).toContainText('已撤回')
  await expect(panel.getByTestId('ai-action-undo')).toHaveCount(0)
})

test('侧栏和全屏都说明哪些需要确认；没有回话时仍显示服务端挂在原消息上的执行回执', async ({ page }) => {
  const content = '阿峰先休息 20 分钟'
  const message = { id: 'm1', role: 'user', content, created_at: new Date().toISOString(), drafts: [], failed: false }
  await page.route('**/api/ops/send_ai_message', route => route.fulfill({ json: { conversation_id: conversationID, message_id: message.id, title: content } }))
  await page.route(`**/api/ai/conversations/${conversationID}/stream`, route => route.fulfill({ status: 404, json: {} }))
  await page.route('**/api/ops/get_ai_conversation', route => route.fulfill({
    json: {
      id: conversationID, title: content, archived: false, pending: false,
      messages: [{ ...message, actions: [action('a1', '已改：阿峰休息 20 分钟（剪发牌）')] }]
    }
  }))

  await login(page, owner.account, owner.password)
  await page.getByTestId('ai-fab').click()
  const panel = page.getByRole('dialog', { name: '问 AI' })
  for (const expanded of [false, true]) {
    if (expanded) await panel.getByTestId('ai-expand').click()
    await expect(panel.getByTestId('ai-messages')).toContainText('查询和分析不用确认。部分更改直接执行，草稿需确认。')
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
  const message = { created_at: new Date().toISOString(), drafts: [], actions: [], failed: false }
  await mockConversation(page, [
    { ...message, id: 'm1', role: 'user', content: '阿峰先休息 20 分钟' },
    { ...message, id: 'm2', role: 'assistant', content: '回复中断。', failed: true, actions: [action('a1', '已改：阿峰休息 20 分钟（剪发牌）')] },
    { ...message, id: 'm3', role: 'user', content: '小林也休息了吗？' },
    { ...message, id: 'm4', role: 'assistant', content: '不能确认是否已执行。', failed: true }
  ])
  await login(page, owner.account, owner.password)
  const panel = await openConversation(page)
  const replies = panel.locator('[data-role="assistant"]')
  await expect(replies.first().getByTestId('ai-action')).toContainText('已执行')
  await expect(replies.last().getByTestId('ai-action')).toHaveCount(0)
  await expect(panel.getByTestId('ai-action-undo')).toHaveCount(1)
})

test('设置里每项直接执行一个开关，默认 AI 直接执行，可改成仅起草', async ({ page }) => {
  await login(page, owner.account, owner.password)
  await page.goto('/settings/ai')
  const toggle = page.locator('[data-setting=ai_direct_rest_staff]')
  await expect(toggle).toContainText('AI 直接执行：让员工休息')
  await expect(toggle).toContainText('AI 直接执行')
  await expect(page.locator('[data-setting^=ai_direct_]')).toHaveCount(9)

  await toggle.getByRole('button', { name: '修改', exact: true }).click()
  await page.getByRole('combobox', { name: '选项', exact: true }).click()
  await page.getByRole('option', { name: '仅起草待确认', exact: true }).click()
  const tomorrow = await page.getByLabel('生效日期').getAttribute('min')
    .then(d => new Date(Date.parse(d! + 'T00:00:00Z') + 86400000).toISOString().slice(0, 10))
  await page.getByLabel('生效日期', { exact: true }).fill(tomorrow)
  await page.getByRole('button', { name: '保存', exact: true }).click()
  await expect(toggle).toContainText(`${tomorrow} 起改为 仅起草待确认`)
})
