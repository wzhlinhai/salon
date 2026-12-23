import type { Page } from '@playwright/test'
import { expect, test } from '@playwright/test'
import { mockAiAction, mockSimpleAiChat, sayToAi } from './fixtures/aiMock'
import { checkoutOrder, createCustomer, openOrder, ownerToken, seedShop } from './fixtures/seed'
import { holdOp, loginOwner, pressComposingEnter, stubPrint } from './fixtures/ui'
import { api, cash, shownDay, uniqueSuffix } from './helpers'

// AI 与页面（工单 #616，ADR-0020）：员工发话时带上所在页面和正在看的对象；AI 直接改了数据，看着这类数据的页面自己重新取数。
// e2e 环境不开 AI：对话用模拟的；上下文按权限重新查、改动的数据域登记由后端测试管。

function action(changes: string[]) {
  return mockAiAction({ operation: 'cancel_appointment_block', summary: '已改：取消阿峰 15:00–16:00 的占位', changes })
}

function mockActions(page: Page, actions: () => object[]) {
  return mockSimpleAiChat(page, { reply: '改好了，今天营业结束前可以撤回。', actions })
}

// 等这一页自己的首次取数。登录先落在首页，首页也取预约和挂单，不能把首页那次当成这页的。
function pageLoaded(page: Page, path: string, op: string) {
  return page.waitForResponse(response => new URL(page.url()).pathname === path && response.url().endsWith(`/api/ops/${op}`))
}

// 一位顾客的一张挂单，一个 60 元的项目。
async function seedOpenOrder() {
  const { token, staff, item, customer } = await seedShop('页面', { price: '60.00', withPhone: false })
  const line = { item_id: item.id, staff: [{ slot: 1, staff_id: staff.id }] }
  const order = await openOrder(token, { customerId: customer.id, items: [line] })
  return { token, line, order, customer }
}

test('预约看板上 AI 改了预约，看板自己重新取当天的预约；发话时带上页面和选中的日期', async ({ page }) => {
  const sent = await mockActions(page, () => [action(['appointments'])])
  await loginOwner(page)
  const loaded = pageLoaded(page, '/bookings', 'list_appointments')
  await page.goto('/bookings')
  await loaded
  await expect(shownDay(page)).toBeVisible()
  const day = (await shownDay(page).getAttribute('data-day'))!

  const reload = page.waitForRequest(request => request.url().endsWith('/api/ops/list_appointments'))
  const panel = await sayToAi(page, '把阿峰下午三点的占位取消')
  await expect(panel.getByTestId('ai-action')).toContainText('取消阿峰 15:00–16:00 的占位')
  await reload
  expect(sent[0]?.context).toEqual({ page: '预约看板', date: day })
})

test('跟 AI 说话时拼音选字按回车不发送，选完再按才发', async ({ page }) => {
  const sent = await mockActions(page, () => [])
  await loginOwner(page)
  await page.getByTestId('ai-fab').click()
  const input = page.getByTestId('ai-input')
  await input.fill('ming')
  await pressComposingEnter(input)
  await sayToAi(page, '明天谁有空')
  await expect.poll(() => sent.map(body => body.content)).toEqual(['明天谁有空'])
})

test('收银台只在 AI 改了单时重新取单，改轮牌不取', async ({ page }) => {
  let done = [action(['rotation'])]
  await mockActions(page, () => done)
  const loaded = pageLoaded(page, '/cashier', 'list_open_orders')
  await loginOwner(page, '/cashier')
  await loaded

  let reloads = 0
  page.on('request', (request) => {
    if (request.url().endsWith('/api/ops/list_open_orders')) reloads++
  })
  const panel = await sayToAi(page, '阿峰先休息二十分钟')
  await expect(panel.getByTestId('ai-action')).toContainText('已执行')

  // 第二轮 AI 改了单：收银台取一次；在这之前改轮牌那轮一次也没取。
  done = [action(['orders'])]
  const reload = page.waitForRequest(request => request.url().endsWith('/api/ops/list_open_orders'))
  await sayToAi(page, '把刚才那张单的剪发换成洗剪吹')
  await reload
  expect(reloads).toBe(1)
})

test('收银台选着一张单时 AI 改了单：这张没变不动已填的收款，变了才重新试算并提示重填', async ({ page }) => {
  const { token, line, order } = await seedOpenOrder()
  await mockActions(page, () => [action(['orders'])])
  await loginOwner(page, '/cashier')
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
  const panel = await sayToAi(page, '给隔壁那位开个剪发')
  await expect(panel.getByTestId('ai-action')).toContainText('已执行')
  await reread
  await expect(wechat).toHaveAttribute('aria-checked', 'true')
  await expect(page.getByTestId('cash-expected')).toHaveText('60.00')

  // AI 改了这张单：重新试算，收款回到默认，提示重填。
  await api(token, 'add_order_item', { order_id: order.id, item: line })
  reread = page.waitForResponse(response => response.url().endsWith('/api/ops/get_order'))
  await sayToAi(page, '这张单再加一个剪发')
  await reread
  await expect(page.getByTestId('cash-expected')).toHaveText('120.00')
  await expect(page.getByText('这张单刚有改动，已重新计价，收款请重新填', { exact: true })).toBeVisible()
  await expect(wechat).toHaveAttribute('aria-checked', 'false')
  // 两轮只试算了一次：第一轮单没变，没有试算。
  expect(previews).toBe(1)

  // AI 把这张单结掉了：挂单列表里没有它，右栏回到空白小票。
  await checkoutOrder(token, order.id, cash('120.00'))
  await sayToAi(page, '这张单现金结了')
  await expect(page.getByTestId('blank-receipt')).toBeVisible()
  await expect(page.locator(`[data-order-id="${order.id}"]`)).toHaveCount(0)
})

test('收银台正在提交结账时 AI 改了单：不重读，结账照常完成、出小票', async ({ page }) => {
  const { order } = await seedOpenOrder()
  await mockActions(page, () => [action(['orders'])])
  await stubPrint(page)
  // 结账在后端已经结掉，响应先压住：这时挂单列表里已经没有这张单。
  const gate = await holdOp(page, 'checkout_orders')
  await loginOwner(page, '/cashier')
  await page.locator(`[data-order-id="${order.id}"]`).click()
  await expect(page.getByTestId('cash-expected')).toHaveText('60.00')
  const checkedOut = page.waitForResponse(response => response.url().endsWith('/api/ops/checkout_orders'))
  await page.getByRole('button', { name: /^结账 ¥/ }).click()
  await gate.ready

  const panel = await sayToAi(page, '顺便把隔壁那张单改一下')
  await expect(panel.getByTestId('ai-action')).toContainText('已执行')
  gate.release()
  expect((await checkedOut).status()).toBe(200)
  // 结账的结果没被丢掉：出了小票（结完的回调才会出），这张单也从挂单里没了。
  await expect(page.getByTestId('receipt')).toBeVisible()
  await expect(page.locator(`[data-order-id="${order.id}"]`)).toHaveCount(0)
})

test('顾客档案页发话带上正在看的顾客；编号由后端按权限重新查', async ({ page }) => {
  const token = await ownerToken()
  const customer = await createCustomer(token, `上下文顾客${uniqueSuffix()}`)
  const sent = await mockActions(page, () => [])
  await loginOwner(page, `/customers/${customer.id}`)
  await expect(page.getByText(customer.name).first()).toBeVisible()

  const panel = await sayToAi(page, '给她开个剪发')
  await expect(panel.getByText('改好了，今天营业结束前可以撤回。')).toBeVisible()
  expect(sent[0]?.context).toEqual({ page: '顾客档案', kind: 'customer', id: customer.id })
})
