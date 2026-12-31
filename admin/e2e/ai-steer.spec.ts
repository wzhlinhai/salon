import { expect, test } from '@playwright/test'
import { aiPanel, minutesAgo, mockAiChat, mockAiMessage, sayToAi, type ChatBody } from './fixtures/aiMock'
import { loginOwner } from './fixtures/ui'

const CONVERSATION = '00000000-0000-4000-8000-0000000000c1'

test('AI 回话时：可以补充一句，也可以停止', async ({ page }) => {
  const bodies: ChatBody[] = []
  const stops: unknown[] = []
  const { conversations, later } = await mockAiChat(page, (body) => {
    bodies.push(body)
    return { reply: '不该出现', conversation_id: CONVERSATION, title: '查营业额', pendingPolls: 1000 }
  })
  await page.route('**/api/ops/stop_ai_conversation', async (route) => {
    stops.push(route.request().postDataJSON())
    later.set(CONVERSATION, [mockAiMessage('assistant', '已停止。')])
    conversations.get(CONVERSATION)!.pendingPolls = 0
    await route.fulfill({ json: { stopped: true } })
  })
  await loginOwner(page)
  const panel = await sayToAi(page, '查营业额')
  const stop = panel.getByTestId('ai-stop')
  await expect(stop).toBeEnabled()

  // 打了字，按钮就换成发送；补充的话带着同一个对话编号，马上显示出来。
  await panel.getByTestId('ai-input').fill('只看本周的')
  await expect(stop).toHaveCount(0)
  await panel.getByTestId('ai-send').click()
  await expect(panel.locator('[data-role="user"]')).toHaveText([/查营业额/, /只看本周的/])
  expect(bodies[1]).toMatchObject({ conversation_id: CONVERSATION, content: '只看本周的' })
  await expect(panel.getByTestId('ai-thinking')).toBeVisible()

  await stop.click()
  await expect(panel.getByTestId('ai-reply')).toHaveText('已停止。')
  await expect(panel.getByTestId('ai-thinking')).toHaveCount(0)
  await expect(panel.getByTestId('ai-send')).toBeVisible()
  expect(stops).toEqual([{ id: CONVERSATION }])
})

test('定时任务：列出下次时间，暂停、删除前问一句，点名字看结果', async ({ page }) => {
  const base = { prompt: '报昨天的营业额', at_time: '09:00', weekdays: [], month_day: null, last_run_at: null, conversation_id: null }
  let tasks = [
    { ...base, id: 't1', title: '报营业额', repeat: 'daily', status: 'active', due_at: minutesAgo(-60), conversation_id: CONVERSATION },
    { ...base, id: 't2', title: '月初盘点', repeat: 'monthly', month_day: 1, status: 'active', due_at: minutesAgo(-120) }
  ]
  await page.route('**/api/ops/list_my_ai_tasks', route => route.fulfill({ json: { tasks } }))
  await page.route('**/api/ops/set_my_ai_task_paused', async (route) => {
    const { id, paused } = route.request().postDataJSON()
    tasks = tasks.map(t => t.id === id ? { ...t, status: paused ? 'paused' : 'active' } : t)
    await route.fulfill({ json: tasks.find(t => t.id === id) })
  })
  await page.route('**/api/ops/delete_my_ai_task', async (route) => {
    const { id } = route.request().postDataJSON()
    tasks = tasks.filter(t => t.id !== id)
    await route.fulfill({ json: { id } })
  })
  await page.route('**/api/ops/get_ai_conversation', route => route.fulfill({
    json: {
      id: CONVERSATION, title: '报营业额', archived: false, pending: false,
      messages: [mockAiMessage('user', '报昨天的营业额', { scheduled: true }), mockAiMessage('assistant', '昨天已日结。')]
    }
  }))
  await loginOwner(page)
  await page.getByTestId('ai-fab').click()
  const panel = aiPanel(page)
  await panel.getByTestId('ai-tasks-open').click()
  const rows = page.getByTestId('ai-task')
  await expect(rows).toHaveText([/报营业额每天 09:00，下次/, /月初盘点每月 1 日 09:00，下次/])

  await rows.nth(1).getByRole('button', { name: '暂停' }).click()
  await expect(rows.nth(1)).toContainText('每月 1 日 09:00，已暂停')
  await rows.nth(1).getByRole('button', { name: '删除' }).click()
  await expect(rows.nth(1)).toContainText('删除「月初盘点」？')
  await rows.nth(1).getByRole('button', { name: '取消' }).click()
  await expect(rows).toHaveCount(2)
  await rows.nth(1).getByRole('button', { name: '删除' }).click()
  await page.getByTestId('ai-task-delete-confirm').click()
  await expect(rows).toHaveCount(1)

  // 自动发的那句标出来，不能当成自己当场说的去修改。
  await rows.first().getByText('报营业额').click()
  await expect(panel.getByTestId('ai-reply')).toHaveText('昨天已日结。')
  await expect(panel.getByTestId('ai-scheduled')).toHaveText('定时任务')
  await panel.locator('[data-role="user"]').hover()
  await expect(panel.getByTestId('ai-rewind')).toBeVisible()
  await expect(panel.getByTestId('ai-revise')).toHaveCount(0)
})

test('定时任务办好的提醒：不算紧急，点「打开对话」直接看结果', async ({ page }) => {
  const reads: unknown[] = []
  // 只先列 5 条：别的测试留下的草稿不能把这条挤到「展开全部」后面。
  await page.route('**/api/ops/list_drafts', route => route.fulfill({ json: { drafts: [] } }))
  await page.route('**/api/ops/list_my_reminders', route => route.fulfill({
    json: {
      unread_count: 1,
      items: [{
        id: 'r1', tier: 'now', subject_kind: 'ai_conversation', subject_id: CONVERSATION, body: '定时任务「报营业额」办好了，点开对话看结果。',
        sent_at: minutesAgo(1), read_at: null, replies: [], notifications: [], request: null, drafts: []
      }]
    }
  }))
  await page.route('**/api/ops/mark_my_reminder_read', async (route) => {
    reads.push(route.request().postDataJSON())
    await route.fulfill({ json: { id: 'r1' } })
  })
  await page.route('**/api/ops/get_ai_conversation', route => route.fulfill({
    json: { id: CONVERSATION, title: '报营业额', archived: false, pending: false, messages: [mockAiMessage('assistant', '昨天已日结。')] }
  }))
  await loginOwner(page)
  const row = page.locator('[data-inbox="r1"]')
  await expect(row).toContainText('定时任务，门店 AI')
  await expect(row).not.toContainText('紧急')
  await row.getByTestId('home-inbox-conversation').click()
  await expect(aiPanel(page).getByTestId('ai-reply')).toHaveText('昨天已日结。')
  expect(reads).toEqual([{ id: 'r1' }])
})

test('AI 用表格回答：画成表格，数字列靠右，列多时表格自己横着滚', async ({ page }) => {
  const head = ['营业日', '服务实收', '售卡收款', '现场收款', '顾客数', '结账单数', '备注']
  const reply = `两天如下：\n| ${head.join(' | ')} |\n|${head.map(() => '---').join('|')}|\n| 12-30 昨天 | ¥1,280.00 | ¥3,000.00 | ¥4,280.00 | 12 | 14 | **周三** 下午有两位顾客改约 |\n| 12-31 今天 | ¥860.50 | — | ¥860.50 | 7 | 7 | |\n\n昨天更忙。`
  await mockAiChat(page, () => ({ reply, conversation_id: CONVERSATION, title: '营业额' }))
  await loginOwner(page)
  const panel = await sayToAi(page, '这两天营业额')
  const table = panel.getByTestId('ai-table')
  await expect(table.getByRole('columnheader')).toHaveText(head)
  await expect(table.getByRole('row')).toHaveCount(3)
  await expect(table.getByRole('cell', { name: '¥1,280.00', exact: true })).toHaveCSS('text-align', 'right')
  await expect(panel.getByTestId('ai-reply')).not.toContainText('|')
  const messages = panel.getByTestId('ai-messages')
  expect(await messages.evaluate(el => el.scrollWidth <= el.clientWidth)).toBe(true)
  expect(await table.evaluate(el => el.scrollWidth > el.clientWidth)).toBe(true)
})
