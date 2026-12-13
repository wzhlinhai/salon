import type { Page } from '@playwright/test'
import { expect, test } from '@playwright/test'
import { api, apiLogin, hire, login, owner, uniqueSuffix } from './helpers'

// AI 的结果卡片（工单 #616，ADR-0020）：AI 查了报表或顾客，回答里只带「查了什么」（op 和参数），
// 卡片由前端用员工自己的权限重新取数来画，所以卡片上的数和报表页上的数是同一份。
// e2e 环境不开 AI：对话用模拟的；哪些查询留卡片、卡片怎么存怎么推由后端测试管。

type Card = { tool_call_id: string, kind: string, op: string, params: object }

const at = (minutes: number) => new Date(Date.now() - minutes * 60_000).toISOString()

// 模拟一轮对话：回答带着给定的卡片。流不模拟回答，前端退回轮询。
async function mockChat(page: Page, cards: Card[]) {
  const conversationID = crypto.randomUUID()
  let asked: { content: string } | null = null
  await page.route('**/api/ops/send_ai_message', async (route) => {
    asked = route.request().postDataJSON() as { content: string }
    await route.fulfill({ json: { conversation_id: conversationID, message_id: 'm1', title: asked.content.slice(0, 30) } })
  })
  await page.route(`**/api/ai/conversations/${conversationID}/stream`, route => route.fulfill({ status: 404, json: { detail: '没有这个对话' } }))
  await page.route('**/api/ops/get_ai_conversation', route => route.fulfill({
    json: {
      id: conversationID, title: '对话', archived: false, pending: false,
      messages: asked
        ? [
            { id: 'm1', role: 'user', content: asked.content, editing: null, created_at: at(1), drafts: [], failed: false, analyses: [], actions: [], choices: [], cards: [] },
            { id: 'm2', role: 'assistant', content: '查好了，卡片上是详细的数。', editing: null, created_at: at(0), drafts: [], failed: false, analyses: [], actions: [], choices: [], cards }
          ]
        : []
    }
  }))
}

async function say(page: Page, text: string) {
  const panel = page.getByRole('dialog', { name: '问 AI' })
  if (!await panel.isVisible()) await page.getByTestId('ai-fab').click()
  await panel.getByTestId('ai-input').fill(text)
  await panel.getByTestId('ai-input').press('Enter')
  return panel
}

// 一位留了手机号的顾客（没留号的是「未识别顾客」，名单默认不列）结掉一张 60 元的单，让今天的营业额不是零。
async function seedCheckedOutOrder() {
  const token = await apiLogin(owner.account, owner.password)
  const suffix = uniqueSuffix()
  const position = await api<{ id: string }>(token, 'create_position', { name: `卡片岗位${suffix}` })
  const staff = await hire('发型师')
  const item = await api<{ id: string }>(token, 'create_item', {
    name: `卡片项目${suffix}`, price: '60.00', discountable: true, labor_fee_amount: null, labor_fee_percent: null,
    positions: [{ position_id: position.id, required: true }], level_prices: []
  })
  const { customer } = await api<{ customer: { id: string, name: string } }>(token, 'create_customer', { name: `卡片顾客${suffix}`, phone: `136${String(Math.floor(Math.random() * 100_000_000)).padStart(8, '0')}` })
  const order = await api<{ id: string }>(token, 'open_order', {
    customer_id: customer.id, gender: 'female', designated: false, items: [{ item_id: item.id, staff: [{ slot: 1, staff_id: staff.id }] }]
  })
  await api(token, 'checkout_orders', { orders: [{ order_id: order.id, payments: [{ method: 'cash', amount: '60.00' }] }] })
  return { customer }
}

async function businessDay(page: Page) {
  await page.goto('/bookings')
  await expect(page.getByLabel('营业日')).not.toHaveValue('')
  return page.getByLabel('营业日').inputValue()
}

type ReportBody = { granularity: string, from: string, to: string }

// 等一次用这组粒度和起止查营业报表的返回（报表页还会另查一段对比期，用参数分开）。
function reportResponse(page: Page, body: ReportBody) {
  return page.waitForResponse((response) => {
    if (!response.url().endsWith('/api/ops/get_business_report')) return false
    const sent = response.request().postDataJSON() as ReportBody
    return sent.granularity === body.granularity && sent.from === body.from && sent.to === body.to
  })
}

// 和前端 yuan() 同一个写法：整数不带小数。
function yuanText(value: string) {
  const n = Number(value)
  return `¥${n.toLocaleString('zh-CN', { minimumFractionDigits: Number.isInteger(n) ? 0 : 2, maximumFractionDigits: 2 })}`
}

// 卡片和报表页各取各的（别的用例可能同时结账），所以比的是：两边用同一组参数查同一个接口，各自显示的就是查到的合计。
test('问营业额：回答下面出现报表卡片，和营业报表页用同一组参数取数，实收显示得一样', async ({ page }) => {
  await seedCheckedOutOrder()
  await login(page, owner.account, owner.password)
  const day = await businessDay(page)
  const body = { granularity: 'day', from: day, to: day }
  await mockChat(page, [{ tool_call_id: 'c1', kind: 'report', op: 'get_business_report', params: body }])

  const cardData = reportResponse(page, body)
  const panel = await say(page, '今天营业额多少')
  const cardRevenue = ((await (await cardData).json()) as { totals: { service_revenue: string } }).totals.service_revenue
  expect(Number(cardRevenue)).toBeGreaterThan(0)
  const card = panel.locator('[data-testid="ai-result-card"][data-kind="report"]')
  await expect(card).toContainText(`营业报表 · ${day}`)
  await expect(card.getByTestId('ai-card-service-revenue')).toHaveText(yuanText(cardRevenue))

  const pageData = reportResponse(page, body)
  await card.getByRole('link', { name: '打开营业报表' }).click()
  await expect(page).toHaveURL(new RegExp(`/reports/business\\?g=day&from=${day}&to=${day}$`))
  const pageRevenue = ((await (await pageData).json()) as { totals: { service_revenue: string } }).totals.service_revenue
  await expect(page.getByTestId('business-totals').locator('[data-col="service_revenue"]')).toHaveText(yuanText(pageRevenue))
})

test('问顾客：顾客卡片显示真名并能打开档案；前端不认识的卡片不画', async ({ page }) => {
  const { customer } = await seedCheckedOutOrder()
  await login(page, owner.account, owner.password)
  await page.goto('/bookings')
  await mockChat(page, [
    { tool_call_id: 'c1', kind: 'customer', op: 'get_customer', params: { id: customer.id } },
    { tool_call_id: 'c2', kind: 'report', op: 'list_staff', params: {} }
  ])

  const panel = await say(page, '这位顾客上次什么时候来的')
  await expect(panel.getByText('查好了，卡片上是详细的数。')).toBeVisible()
  const card = panel.locator('[data-testid="ai-result-card"][data-kind="customer"]')
  await expect(card).toContainText(customer.name)
  await expect(panel.getByTestId('ai-result-card')).toHaveCount(1)

  await card.getByRole('link', { name: '查看档案' }).click()
  await expect(page).toHaveURL(new RegExp(`/customers/${customer.id}$`))
})

test('找顾客：名单卡片列出找到的顾客，点一位打开档案', async ({ page }) => {
  const { customer } = await seedCheckedOutOrder()
  await login(page, owner.account, owner.password)
  await page.goto('/bookings')
  await mockChat(page, [{ tool_call_id: 'c1', kind: 'customer_list', op: 'search_customers', params: { query: customer.name } }])

  const panel = await say(page, `找一下${customer.name}`)
  const card = panel.locator('[data-testid="ai-result-card"][data-kind="customer_list"]')
  await expect(card).toContainText('找到 1 位顾客')
  await expect(panel.getByTestId('draft-confirm')).toHaveCount(0)
  await expect(panel.getByTestId('ai-action')).toHaveCount(0)
  await card.getByRole('link', { name: new RegExp(customer.name) }).click()
  await expect(page).toHaveURL(new RegExp(`/customers/${customer.id}$`))
})
