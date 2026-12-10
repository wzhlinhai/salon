import type { Page } from '@playwright/test'
import { expect, test } from '@playwright/test'
import { hire, login, owner } from './helpers'

// AI 直接执行低风险操作（工单 #644，ADR-0014）：对话里一行「已改：…」，当天可撤回一次；设置里每项一个开关。
// e2e 环境不开 AI，直接执行造不出来：对话用模拟的；真正的执行、撤回规则（权限、营业日、只撤一次）由后端测试管。

const conversationID = '00000000-0000-4000-8000-00000000c644'

function action(id: string, summary: string, extra: Partial<{ undoable: boolean, undone: boolean }> = {}) {
  return { id, operation: 'rest_staff', summary, undoable: true, undone: false, undo_deadline: new Date(Date.now() + 3_600_000).toISOString(), ...extra }
}

async function mockConversation(page: Page) {
  const at = (minutes: number) => new Date(Date.now() - minutes * 60_000).toISOString()
  await page.route('**/api/ops/list_ai_conversations', route => route.fulfill({
    json: { conversations: [{ id: conversationID, title: '阿峰先休息', archived: false, updated_at: at(1) }] }
  }))
  await page.route('**/api/ops/get_ai_conversation', route => route.fulfill({
    json: {
      id: conversationID, title: '阿峰先休息', archived: false, pending: false,
      messages: [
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

test('对话里 AI 直接改的显示「已改」，能撤回的撤回一次；撤不了的不给按钮，后端拒绝时说原因', async ({ page }) => {
  const stylist = await hire('发型师')
  await mockConversation(page)
  const undoBodies: unknown[] = []
  await page.route('**/api/ops/undo_ai_action', (route) => {
    const body = route.request().postDataJSON() as { id: string }
    undoBodies.push(body)
    if (body.id === 'a2') return route.fulfill({ status: 422, contentType: 'application/json', body: JSON.stringify({ detail: '撤回不了：这个占位已经有预约用到了（执行之后又有变化用到了它，请手动改）' }) })
    return route.fulfill({ json: action('a1', '已改：阿峰休息 20 分钟（剪发牌）', { undoable: false, undone: true }) })
  })
  await login(page, stylist.account, stylist.password)
  const panel = await openConversation(page)

  const rows = panel.getByTestId('ai-action')
  await expect(rows).toHaveCount(4)
  await expect(rows.nth(0)).toContainText('已改：阿峰休息 20 分钟（剪发牌）')
  await expect(rows.nth(2).getByTestId('ai-action-undo')).toHaveCount(0)
  await expect(rows.nth(3)).toContainText('已撤回')
  await expect(rows.nth(3).getByTestId('ai-action-undo')).toHaveCount(0)

  await rows.nth(0).getByTestId('ai-action-undo').click()
  await expect(rows.nth(0)).toHaveAttribute('data-undone', 'true')
  await expect(rows.nth(0)).toContainText('已撤回')
  await expect(rows.nth(0).getByTestId('ai-action-undo')).toHaveCount(0)

  await rows.nth(1).getByTestId('ai-action-undo').click()
  await expect(page.getByText('撤回不了：这个占位已经有预约用到了（执行之后又有变化用到了它，请手动改）', { exact: true })).toBeVisible()
  await expect(rows.nth(1).getByTestId('ai-action-undo')).toBeVisible()
  expect(undoBodies).toEqual([{ id: 'a1' }, { id: 'a2' }])
})

test('设置里每项直接执行一个开关，默认 AI 直接办，可改成只起草', async ({ page }) => {
  await login(page, owner.account, owner.password)
  await page.goto('/settings/ai')
  const toggle = page.locator('[data-setting=ai_direct_rest_staff]')
  await expect(toggle).toContainText('AI 直接执行：让员工休息')
  await expect(toggle).toContainText('AI 直接办')
  await expect(page.locator('[data-setting^=ai_direct_]')).toHaveCount(9)

  await toggle.getByRole('button', { name: '修改', exact: true }).click()
  await page.getByRole('combobox', { name: '选项', exact: true }).click()
  await page.getByRole('option', { name: '只起草，等人确认', exact: true }).click()
  const tomorrow = await page.getByLabel('生效日期').getAttribute('min')
    .then(d => new Date(Date.parse(d! + 'T00:00:00Z') + 86400000).toISOString().slice(0, 10))
  await page.getByLabel('生效日期', { exact: true }).fill(tomorrow)
  await page.getByRole('button', { name: '保存', exact: true }).click()
  await expect(toggle).toContainText(`${tomorrow} 起改为 只起草，等人确认`)
})
