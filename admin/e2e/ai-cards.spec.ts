import type { Page } from '@playwright/test'
import { expect, test } from '@playwright/test'
import { mockSimpleAiChat, sayToAi } from './fixtures/aiMock'
import { seedCheckedOutOrder } from './fixtures/seed'
import { loginOwner } from './fixtures/ui'
import { yuanFixed } from '../app/utils/money'
import { shownDay } from './helpers'

// AI 的结果卡片（工单 #616，ADR-0020）：AI 查了报表或顾客，回答里只带「查了什么」（op 和参数），
// 卡片由前端用员工自己的权限重新取数来画，所以卡片上的数和报表页上的数是同一份。
// e2e 环境不开 AI：对话用模拟的；哪些查询留卡片、卡片怎么存怎么推由后端测试管。

type Card = { tool_call_id: string, kind: string, op: string, params: object }
type ReportBody = { granularity: string, from: string, to: string }

function mockCards(page: Page, cards: Card[]) {
  return mockSimpleAiChat(page, { reply: '查好了，卡片上是详细的数。', cards: () => cards })
}

async function businessDay(page: Page) {
  await page.goto('/bookings')
  await expect(shownDay(page)).toBeVisible()
  return (await shownDay(page).getAttribute('data-day'))!
}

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
  await seedCheckedOutOrder('卡片', { price: '60.00' })
  await loginOwner(page)
  const day = await businessDay(page)
  const body = { granularity: 'day', from: day, to: day }
  await mockCards(page, [{ tool_call_id: 'c1', kind: 'report', op: 'get_business_report', params: body }])

  const cardData = reportResponse(page, body)
  const panel = await sayToAi(page, '今天营业额多少')
  const cardRevenue = ((await (await cardData).json()) as { totals: { service_revenue: string } }).totals.service_revenue
  expect(Number(cardRevenue)).toBeGreaterThan(0)
  const card = panel.locator('[data-testid="ai-result-card"][data-kind="report"]')
  await expect(card).toContainText(`营业报表 · ${day}`)
  await expect(card.getByTestId('ai-card-service-revenue')).toHaveText(yuanText(cardRevenue))

  const pageData = reportResponse(page, body)
  await card.getByRole('link', { name: '打开营业报表' }).click()
  await expect(page).toHaveURL(new RegExp(`/reports/business\\?g=day&from=${day}&to=${day}$`))
  const pageRevenue = ((await (await pageData).json()) as { totals: { service_revenue: string } }).totals.service_revenue
  await expect(page.getByTestId('business-totals').locator('[data-col="service_revenue"]')).toHaveText(yuanFixed(pageRevenue))
})

test('问顾客：顾客卡片显示真名并能打开档案；前端不认识的卡片不画', async ({ page }) => {
  const { customer } = await seedCheckedOutOrder('卡片', { price: '60.00' })
  await loginOwner(page, '/bookings')
  await mockCards(page, [
    { tool_call_id: 'c1', kind: 'customer', op: 'get_customer', params: { id: customer.id } },
    { tool_call_id: 'c2', kind: 'report', op: 'list_staff', params: {} }
  ])

  const panel = await sayToAi(page, '这位顾客上次什么时候来的')
  await expect(panel.getByText('查好了，卡片上是详细的数。')).toBeVisible()
  const card = panel.locator('[data-testid="ai-result-card"][data-kind="customer"]')
  await expect(card).toContainText(customer.name)
  await expect(panel.getByTestId('ai-result-card')).toHaveCount(1)

  await card.getByRole('link', { name: '查看档案' }).click()
  await expect(page).toHaveURL(new RegExp(`/customers/${customer.id}$`))
})

test('找顾客：名单卡片列出找到的顾客，点一位打开档案', async ({ page }) => {
  const { customer } = await seedCheckedOutOrder('卡片', { price: '60.00' })
  await loginOwner(page, '/bookings')
  await mockCards(page, [{ tool_call_id: 'c1', kind: 'customer_list', op: 'search_customers', params: { query: customer.name } }])

  const panel = await sayToAi(page, `找一下${customer.name}`)
  const card = panel.locator('[data-testid="ai-result-card"][data-kind="customer_list"]')
  await expect(card).toContainText('找到 1 位顾客')
  await expect(panel.getByTestId('draft-confirm')).toHaveCount(0)
  await expect(panel.getByTestId('ai-action')).toHaveCount(0)
  await card.getByRole('link', { name: new RegExp(customer.name) }).click()
  await expect(page).toHaveURL(new RegExp(`/customers/${customer.id}$`))
})
