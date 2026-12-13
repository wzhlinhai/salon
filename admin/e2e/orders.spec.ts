import { expect, test, type Page } from '@playwright/test'
import { api, apiLogin, hire, login, navLabels, owner, uniquePhone, uniqueSuffix } from './helpers'
import { addDays } from '../app/utils/datetime'

// 单据页（设计审查 P1-12）：按营业日查已结和已撤的单；能不能换人、撤单按角色的时间窗口，封了账的日子不能撤单。

interface Seeded {
  token: string
  today: string
  yesterday: string
  todayOrder: string
  yesterdayOrder: string
  customer: string
}

async function seed(): Promise<Seeded> {
  const token = await apiLogin(owner.account, owner.password)
  const suffix = uniqueSuffix()
  const position = await api<{ id: string }>(token, 'create_position', { name: `单据岗位${suffix}` })
  const staff = await hire('发型师')
  const item = await api<{ id: string }>(token, 'create_item', {
    name: `单据项目${suffix}`,
    price: '66.00',
    discountable: true,
    labor_fee_amount: null,
    labor_fee_percent: null,
    positions: [{ position_id: position.id, required: true }],
    level_prices: []
  })
  const customer = await api<{ customer: { id: string, name: string } }>(token, 'create_customer', { name: `单据顾客${suffix}`, phone: uniquePhone() })
  const settings = await api<{ business_date: string }>(token, 'get_settings', {})
  const opening = { customer_id: customer.customer.id, gender: 'female', designated: false, items: [{ item_id: item.id, staff: [{ slot: 1, staff_id: staff.id }] }] }
  const yesterday = addDays(settings.business_date, -1)
  const ids: string[] = []
  for (const paper of [undefined, yesterday]) {
    const order = await api<{ id: string }>(token, 'open_order', paper ? { ...opening, paper_date: paper } : opening)
    await api(token, 'checkout_orders', { orders: [{ order_id: order.id, payments: [{ method: 'cash', amount: '66.00' }] }] })
    ids.push(order.id)
  }
  return { token, today: settings.business_date, yesterday, todayOrder: ids[0]!, yesterdayOrder: ids[1]!, customer: customer.customer.name }
}

// 换营业日；今天不写进网址，看框里的日子。
async function showDay(page: Page, day: string) {
  const date = page.getByLabel('营业日')
  await date.fill(day)
  await date.press('Enter')
  await expect(date).toHaveValue(day)
}

test('前台：当天的单能换人、不能撤单，昨天的单只能看', async ({ page }) => {
  const seeded = await seed()
  const desk = await hire('前台')
  await login(page, desk.account, desk.password)
  expect(await navLabels(page)).toContain('单据')
  await page.goto('/orders')
  const todayRow = page.locator(`[data-settled-order="${seeded.todayOrder}"]`)
  await expect(todayRow).toContainText(seeded.customer)
  await expect(todayRow.getByRole('button', { name: /^更换服务人员/ })).toHaveCount(1)
  await expect(todayRow.getByRole('button', { name: /^撤单/ })).toHaveCount(0)

  await showDay(page, seeded.yesterday)
  const yesterdayRow = page.locator(`[data-settled-order="${seeded.yesterdayOrder}"]`)
  await expect(yesterdayRow).toContainText(seeded.customer)
  await expect(todayRow).toHaveCount(0)
  await expect(yesterdayRow.getByRole('button', { name: /^更换服务人员/ })).toHaveCount(0)
  await expect(yesterdayRow.getByRole('button', { name: /^撤单/ })).toHaveCount(0)
  await expect(yesterdayRow.getByRole('button', { name: /^收款记录/ })).toHaveCount(1)

  // 在日期框里一个字一个字地打：打到一半不跳回今天。
  const earlier = addDays(seeded.yesterday, -1)
  const box = page.getByLabel('营业日')
  await box.click()
  await box.press('ControlOrMeta+a')
  await box.pressSequentially(earlier)
  await box.press('Enter')
  await expect(box).toHaveValue(earlier)
  await expect(page).toHaveURL(new RegExp(`date=${earlier}`))
  await expect(page.getByTestId('orders-day')).toContainText(`${Number(earlier.slice(5, 7))}月${Number(earlier.slice(8))}日`)
})

test('店长：昨天的单能换人、能撤单，撤了在「已撤」里', async ({ page }) => {
  const seeded = await seed()
  const manager = await hire('店长')
  // 收银的撤单测试会临时打开整店的撤单授权窗口；先替店长开好，免得撞上时弹出密码框。
  await api(await apiLogin(manager.account, manager.password), 'open_void_window', { password: manager.password }).catch(() => {})
  await login(page, manager.account, manager.password)
  await page.goto(`/orders?date=${seeded.yesterday}`)
  const row = page.locator(`[data-settled-order="${seeded.yesterdayOrder}"]`)
  await expect(row.getByRole('button', { name: /^更换服务人员/ })).toHaveCount(1)
  await row.hover()
  await row.getByRole('button', { name: /^撤单/ }).click()
  const dialog = page.getByRole('dialog', { name: /^确认撤销.*的订单？$/ })
  await dialog.getByLabel('撤单原因').fill('补录重复了')
  await dialog.getByRole('button', { name: '撤单', exact: true }).click()
  await expect(dialog).toHaveCount(0)
  await expect(row).toContainText('已撤单')
  await expect(row).toContainText('撤单原因：补录重复了')

  await page.getByRole('button', { name: '已撤', exact: true }).click()
  await expect(page).toHaveURL(/status=voided/)
  await expect(row).toContainText('已撤单')
  // 只看已撤时，列出来的每一张都是撤掉的。
  await expect(page.locator('[data-settled-order]').filter({ hasNotText: '已撤单' })).toHaveCount(0)
  await page.getByRole('button', { name: '已结', exact: true }).click()
  await expect(row).toHaveCount(0)
})

test('封了账的营业日不能撤单，换服务人员照样能换', async ({ page }) => {
  const seeded = await seed()
  // 真封账会挡住别的测试往前补录，这里只让页面读到「封账到昨天」；后端的封账护栏另有测试。
  await page.route('**/api/ops/list_day_closes', async (route) => {
    const response = await route.fetch()
    const body = await response.json()
    await route.fulfill({ response, json: { ...body, sealed_through: seeded.yesterday } })
  })
  await login(page, owner.account, owner.password)
  await page.goto(`/orders?date=${seeded.yesterday}`)
  const row = page.locator(`[data-settled-order="${seeded.yesterdayOrder}"]`)
  await expect(row).toContainText(seeded.customer)
  await expect(page.getByTestId('orders-sealed')).toContainText('这天已封账')
  await expect(row.getByRole('button', { name: /^撤单/ })).toHaveCount(0)
  // 换人的冲回和改记都记在今天，不动封了账的那天，后端照样允许。
  await expect(row.getByRole('button', { name: /^更换服务人员/ })).toHaveCount(1)

  await showDay(page, seeded.today)
  const todayRow = page.locator(`[data-settled-order="${seeded.todayOrder}"]`)
  await expect(page.getByTestId('orders-sealed')).toHaveCount(0)
  await expect(todayRow.getByRole('button', { name: /^更换服务人员/ })).toHaveCount(1)
  await expect(todayRow.getByRole('button', { name: /^撤单/ })).toHaveCount(1)
})

test('一天超过 50 张单可以翻页；收银页的「今日已结」能点进单据页', async ({ page }) => {
  await seed()
  const asked: { offset?: number, limit?: number }[] = []
  // 测试库里一天凑不出 50 张，把总数改大，看翻页按什么去取。
  await page.route('**/api/ops/list_orders', async (route) => {
    const asking = route.request().postDataJSON()
    asked.push(asking)
    // 后面几页真去取是空的，借第一页的单充数。
    const response = await route.fetch({ postData: JSON.stringify({ ...asking, offset: 0 }) })
    const body = await response.json()
    await route.fulfill({ response, json: { ...body, total: 120 } })
  })
  await login(page, owner.account, owner.password)
  await page.goto('/orders')
  const pager = page.getByTestId('orders-pager')
  await expect(pager).toContainText('第 1 – 50 张，共 120 张')
  await expect(pager.getByRole('button', { name: '上一页' })).toBeDisabled()
  await pager.getByRole('button', { name: '下一页' }).click()
  await expect(pager).toContainText('第 51 – 100 张，共 120 张')
  await expect.poll(() => asked.at(-1)).toMatchObject({ offset: 50, limit: 50 })
  await pager.getByRole('button', { name: '下一页' }).click()
  await expect(pager).toContainText('第 101 – 120 张，共 120 张')
  await expect(pager.getByRole('button', { name: '下一页' })).toBeDisabled()

  await page.goto('/cashier')
  const toggle = page.getByTestId('settled-toggle')
  await toggle.click()
  await page.getByTestId('settled-orders').getByRole('link', { name: '看全部单据' }).click()
  await expect(page).toHaveURL(/\/orders/)
  // 单据页一打开又会读单，用例到这里就结束了：拦截还在借第一页的回包时浏览器已经关了，读回包就报错（曾让这条时好时坏）。先撤掉拦截再收尾。
  await page.unrouteAll({ behavior: 'ignoreErrors' })
})
