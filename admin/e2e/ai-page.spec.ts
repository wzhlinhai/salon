import type { Page } from '@playwright/test'
import { expect, test } from '@playwright/test'
import { api, apiLogin, hire, login, owner, uniqueSuffix } from './helpers'

// AI 与页面（工单 #616，ADR-0020）：员工发话时带上所在页面和正在看的对象；AI 直接改了数据，看着这类数据的页面自己重新取数。
// e2e 环境不开 AI：对话用模拟的；上下文按权限重新查、改动的数据域登记由后端测试管。

type SentBody = { content: string, context?: { page?: string, kind?: string, id?: string, date?: string } }

const at = (minutes: number) => new Date(Date.now() - minutes * 60_000).toISOString()

// 模拟一轮对话：记下 send_ai_message 的请求体，回答里带 actions（AI 直接办的事）。流不模拟回答，前端退回轮询。
async function mockChat(page: Page, actions: () => object[]) {
  const sent: SentBody[] = []
  const conversationID = crypto.randomUUID()
  let asked: SentBody | null = null
  await page.route('**/api/ops/send_ai_message', async (route) => {
    asked = route.request().postDataJSON() as SentBody
    sent.push(asked)
    await route.fulfill({ json: { conversation_id: conversationID, message_id: 'm1', title: asked.content.slice(0, 30) } })
  })
  await page.route(`**/api/ai/conversations/${conversationID}/stream`, route => route.fulfill({ status: 404, json: { detail: '没有这个对话' } }))
  await page.route('**/api/ops/get_ai_conversation', route => route.fulfill({
    json: {
      id: conversationID, title: '对话', archived: false, pending: false,
      messages: asked
        ? [
            { id: 'm1', role: 'user', content: asked.content, editing: null, created_at: at(1), drafts: [], failed: false, analyses: [], actions: [], choices: [] },
            { id: 'm2', role: 'assistant', content: '改好了，今天营业结束前可以撤回。', editing: null, created_at: at(0), drafts: [], failed: false, analyses: [], actions: actions(), choices: [] }
          ]
        : []
    }
  }))
  return sent
}

async function say(page: Page, text: string) {
  const panel = page.getByRole('dialog', { name: '问 AI' })
  if (!await panel.isVisible()) await page.getByTestId('ai-fab').click()
  await panel.getByTestId('ai-input').fill(text)
  await panel.getByTestId('ai-input').press('Enter')
  return panel
}

function action(changes: string[]) {
  return { id: crypto.randomUUID(), operation: 'cancel_appointment_block', summary: '已改：取消阿峰 15:00–16:00 的占位', undoable: true, undone: false, undo_deadline: at(-60), changes }
}

test('预约看板上 AI 改了预约，看板自己重新取当天的预约；发话时带上页面和选中的日期', async ({ page }) => {
  const sent = await mockChat(page, () => [action(['appointments'])])
  await login(page, owner.account, owner.password)
  const loaded = page.waitForResponse(response => response.url().endsWith('/api/ops/list_appointments'))
  await page.goto('/bookings')
  await loaded
  await expect(page.getByLabel('营业日')).not.toHaveValue('')
  const day = await page.getByLabel('营业日').inputValue()

  const reload = page.waitForRequest(request => request.url().endsWith('/api/ops/list_appointments'))
  const panel = await say(page, '把阿峰下午三点的占位取消')
  await expect(panel.getByTestId('ai-action')).toContainText('已改：取消阿峰 15:00–16:00 的占位')
  await reload
  expect(sent[0]?.context).toEqual({ page: '预约看板', date: day })
})

test('收银台只在 AI 改了单时重新取单，改轮牌不取', async ({ page }) => {
  let done = [action(['rotation'])]
  await mockChat(page, () => done)
  const loaded = page.waitForResponse(response => response.url().endsWith('/api/ops/list_open_orders'))
  await login(page, owner.account, owner.password)
  await page.goto('/cashier')
  await loaded

  let reloads = 0
  page.on('request', (request) => {
    if (request.url().endsWith('/api/ops/list_open_orders')) reloads++
  })
  const panel = await say(page, '阿峰先休息二十分钟')
  await expect(panel.getByTestId('ai-action')).toContainText('已改')

  // 第二轮 AI 改了单：收银台取一次；在这之前改轮牌那轮一次也没取。
  done = [action(['orders'])]
  const reload = page.waitForRequest(request => request.url().endsWith('/api/ops/list_open_orders'))
  await say(page, '把刚才那张单的剪发换成洗剪吹')
  await reload
  expect(reloads).toBe(1)
})

// 一位顾客的一张挂单，一个 60 元的项目。
async function seedOpenOrder() {
  const token = await apiLogin(owner.account, owner.password)
  const suffix = uniqueSuffix()
  const position = await api<{ id: string }>(token, 'create_position', { name: `页面岗位${suffix}` })
  const staff = await hire('发型师')
  const item = await api<{ id: string }>(token, 'create_item', {
    name: `页面项目${suffix}`, price: '60.00', discountable: true, labor_fee_amount: null, labor_fee_percent: null,
    positions: [{ position_id: position.id, required: true }], level_prices: []
  })
  const { customer } = await api<{ customer: { id: string, name: string } }>(token, 'create_customer', { name: `页面顾客${suffix}` })
  const line = { item_id: item.id, staff: [{ slot: 1, staff_id: staff.id }] }
  const order = await api<{ id: string }>(token, 'open_order', { customer_id: customer.id, gender: 'female', designated: false, items: [line] })
  return { token, line, order, customer }
}

test('收银台选着一张单时 AI 改了单：这张没变不动已填的收款，变了才重新试算并提示重填', async ({ page }) => {
  const { token, line, order } = await seedOpenOrder()

  await mockChat(page, () => [action(['orders'])])
  await login(page, owner.account, owner.password)
  await page.goto('/cashier')
  await page.locator(`[data-order-id="${order.id}"]`).click()
  await expect(page.getByTestId('cash-expected')).toHaveText('60.00')
  // 「问 AI」是模态侧栏，打开时页面其余部分带 aria-hidden，按角色找要算上隐藏的。
  const wechat = page.getByTestId('sale-payments').getByRole('radio', { name: '微信', exact: true, includeHidden: true })
  await wechat.click()
  await expect(wechat).toHaveAttribute('aria-checked', 'true')

  let previews = 0
  page.on('request', (request) => {
    if (request.url().endsWith('/api/ops/preview_checkout')) previews++
  })
  // AI 改的是别的单：选中的这张重新取了一次，内容没变，不重新试算，员工选好的微信还在。
  let reread = page.waitForResponse(response => response.url().endsWith('/api/ops/get_order'))
  const panel = await say(page, '给隔壁那位开个剪发')
  await expect(panel.getByTestId('ai-action')).toContainText('已改')
  await reread
  await expect(wechat).toHaveAttribute('aria-checked', 'true')
  await expect(page.getByTestId('cash-expected')).toHaveText('60.00')

  // AI 改了这张单：重新试算，收款回到默认，提示重填。
  await api(token, 'add_order_item', { order_id: order.id, item: line })
  reread = page.waitForResponse(response => response.url().endsWith('/api/ops/get_order'))
  await say(page, '这张单再加一个剪发')
  await reread
  await expect(page.getByTestId('cash-expected')).toHaveText('120.00')
  await expect(page.getByText('这张单刚有改动，已重新计价，收款请重新填', { exact: true })).toBeVisible()
  await expect(wechat).toHaveAttribute('aria-checked', 'false')
  // 两轮只试算了一次：第一轮单没变，没有试算。
  expect(previews).toBe(1)

  // AI 把这张单结掉了：挂单列表里没有它，右栏回到空白小票。
  await api(token, 'checkout_orders', { orders: [{ order_id: order.id, payments: [{ method: 'cash', amount: '120.00' }] }] })
  await say(page, '这张单现金结了')
  await expect(page.getByTestId('blank-receipt')).toBeVisible()
  await expect(page.locator(`[data-order-id="${order.id}"]`)).toHaveCount(0)
})

test('收银台正在提交结账时 AI 改了单：不重读，结账照常完成、出小票', async ({ page }) => {
  const { order } = await seedOpenOrder()
  await mockChat(page, () => [action(['orders'])])
  await page.addInitScript(() => {
    window.print = () => {}
  })
  // 结账在后端已经结掉，响应先压住：这时挂单列表里已经没有这张单。
  let release = () => {}
  const held = new Promise<void>((resolve) => {
    release = resolve
  })
  let started = () => {}
  const committed = new Promise<void>((resolve) => {
    started = resolve
  })
  await page.route('**/api/ops/checkout_orders', async (route) => {
    const response = await route.fetch()
    started()
    await held
    await route.fulfill({ response })
  })
  await login(page, owner.account, owner.password)
  await page.goto('/cashier')
  await page.locator(`[data-order-id="${order.id}"]`).click()
  await expect(page.getByTestId('cash-expected')).toHaveText('60.00')
  const checkedOut = page.waitForResponse(response => response.url().endsWith('/api/ops/checkout_orders'))
  await page.getByRole('button', { name: /^结账 ¥/ }).click()
  await committed

  const panel = await say(page, '顺便把隔壁那张单改一下')
  await expect(panel.getByTestId('ai-action')).toContainText('已改')
  release()
  expect((await checkedOut).status()).toBe(200)
  // 结账的结果没被丢掉：出了小票（结完的回调才会出），这张单也从挂单里没了。
  await expect(page.getByTestId('receipt')).toBeVisible()
  await expect(page.locator(`[data-order-id="${order.id}"]`)).toHaveCount(0)
})

test('顾客档案页发话带上正在看的顾客；编号由后端按权限重新查', async ({ page }) => {
  const token = await apiLogin(owner.account, owner.password)
  const { customer } = await api<{ customer: { id: string, name: string } }>(token, 'create_customer', { name: `上下文顾客${uniqueSuffix()}` })
  const sent = await mockChat(page, () => [])
  await login(page, owner.account, owner.password)
  await page.goto(`/customers/${customer.id}`)
  await expect(page.getByText(customer.name).first()).toBeVisible()

  const panel = await say(page, '给她开个剪发')
  await expect(panel.getByText('改好了，今天营业结束前可以撤回。')).toBeVisible()
  expect(sent[0]?.context).toEqual({ page: '顾客档案', kind: 'customer', id: customer.id })
})
