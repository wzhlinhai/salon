import { expect, test } from '@playwright/test'
import { checkoutOrder, getBusinessDate, openOrder, seedShop } from './fixtures/seed'
import { expectTexts, loginAs, loginOwner, loginRole, openRow } from './fixtures/ui'
import { api, apiLogin, cash, hire, showDay, shownDay } from './helpers'
import { addDays } from '../app/utils/datetime'

// 收银页按天看已结和已撤的单（旧网址 /orders 转过来）；能不能换人、撤单直接听后端 actions。

async function seed() {
  const { token, staff, item, customer } = await seedShop('单据', { price: '66.00' })
  const today = await getBusinessDate(token)
  const yesterday = addDays(today, -1)
  const ids: string[] = []
  for (const paper_date of [undefined, yesterday]) {
    const order = await openOrder(token, { customerId: customer.id, itemId: item.id, staffId: staff.id, paper_date })
    await checkoutOrder(token, order.id, cash('66.00'))
    ids.push(order.id)
  }
  return { token, today, yesterday, todayOrder: ids[0]!, yesterdayOrder: ids[1]!, customer: customer.name }
}

test('前台：当天的单能换人、不能撤单，昨天的单只能看', async ({ page }) => {
  const seeded = await seed()
  await loginRole(page, '前台')
  await page.goto('/orders')
  const todayRow = page.locator(`[data-settled-order="${seeded.todayOrder}"]`)
  await expect(todayRow).toContainText(seeded.customer)
  await openRow(todayRow)
  await expect(todayRow.getByRole('button', { name: /^更换服务人员/ })).toHaveCount(1)
  await expect(todayRow.getByRole('button', { name: /^撤单/ })).toHaveCount(0)

  await showDay(page, seeded.yesterday)
  const yesterdayRow = page.locator(`[data-settled-order="${seeded.yesterdayOrder}"]`)
  await expect(yesterdayRow).toContainText(seeded.customer)
  await expect(todayRow).toBeHidden()
  await openRow(yesterdayRow)
  await expect(yesterdayRow.getByRole('button', { name: /^更换服务人员/ })).toHaveCount(0)
  await expect(yesterdayRow.getByRole('button', { name: /^撤单/ })).toHaveCount(0)
  await expect(yesterdayRow.getByRole('button', { name: /^收款记录/ })).toHaveCount(1)

  // 在日期框里一个字一个字地打：打到一半不跳回今天。
  const earlier = addDays(seeded.yesterday, -1)
  await page.getByTestId('day-picker').click()
  const box = page.getByRole('textbox', { name: '营业日', exact: true })
  await box.click()
  await box.press('ControlOrMeta+a')
  await box.pressSequentially(earlier)
  await box.press('Enter')
  await expect(box).toHaveCount(0)
  await expect(shownDay(page)).toHaveAttribute('data-day', earlier)
  await expect(page).toHaveURL(new RegExp(`date=${earlier}`))
  await expect(page.getByTestId('cashier-day')).toContainText(`${Number(earlier.slice(5, 7))}月${Number(earlier.slice(8))}日`)
})

test('店长：昨天的单能换人、能撤单，撤了在「已撤」里', async ({ page }) => {
  const seeded = await seed()
  const manager = await hire('店长')
  // 收银的撤单测试会临时打开整店的撤单授权窗口；先替店长开好，免得撞上时弹出密码框。
  await api(await apiLogin(manager.account, manager.password), 'open_void_window', { password: manager.password }).catch(() => {})
  await loginAs(page, manager, `/orders?date=${seeded.yesterday}`)
  const row = page.locator(`[data-settled-order="${seeded.yesterdayOrder}"]`)
  await openRow(row)
  await expect(row.getByRole('button', { name: /^更换服务人员/ })).toHaveCount(1)
  await row.getByRole('button', { name: /^撤单/ }).click()
  const dialog = page.getByRole('dialog', { name: /^确认撤销.*的订单？$/ })
  await dialog.getByLabel('撤单原因').fill('补录重复了')
  await dialog.getByRole('button', { name: '撤单', exact: true }).click()
  await expect(dialog).toHaveCount(0)
  await expectTexts(row, '已撤单', '撤单原因：补录重复了')

  await page.getByRole('button', { name: '已撤单', exact: true }).click()
  await expect(row).toContainText('已撤单')
  // 只看已撤时，列出来的每一张都是撤掉的。
  await expect(page.locator('[data-settled-order]').filter({ hasNotText: '已撤单' })).toHaveCount(0)
})

test('单据列表只按后端 actions 决定能否撤单和换人', async ({ page }) => {
  const seeded = await seed()
  // 封账会改变后端计算出的 actions，后端的封账护栏和 actions 另有单测；这里只验证界面不再自己算权限。
  await page.route('**/api/ops/list_orders', async (route) => {
    const response = await route.fetch()
    const body = await response.json()
    for (const item of body.items ?? []) {
      if (item.id === seeded.yesterdayOrder) item.actions = { ...item.actions, void: false }
    }
    await route.fulfill({ response, json: body })
  })
  await loginOwner(page, `/orders?date=${seeded.yesterday}`)
  const row = page.locator(`[data-settled-order="${seeded.yesterdayOrder}"]`)
  await expect(row).toContainText(seeded.customer)
  await openRow(row)
  await expect(row.getByRole('button', { name: /^撤单/ })).toHaveCount(0)
  // 后端说能换人，界面就显示；换人的冲回和改记都记在今天。
  await expect(row.getByRole('button', { name: /^更换服务人员/ })).toHaveCount(1)

  await showDay(page, seeded.today)
  const todayRow = page.locator(`[data-settled-order="${seeded.todayOrder}"]`)
  await openRow(todayRow)
  await expect(todayRow.getByRole('button', { name: /^更换服务人员/ })).toHaveCount(1)
  await expect(todayRow.getByRole('button', { name: /^撤单/ })).toHaveCount(1)
})

test('一天超过 50 张单一批一批往下取', async ({ page }) => {
  const seeded = await seed()
  const asked: { offset?: number, limit?: number }[] = []
  // 测试库里一天凑不出 50 张，把总数改大、借同一张单充数，看按什么去取。
  await page.route('**/api/ops/list_orders', async (route) => {
    const asking = route.request().postDataJSON()
    // 登录后先经过首页，首页也读单，不算。
    if (asking.business_date === seeded.yesterday) asked.push(asking)
    const response = await route.fetch({ postData: JSON.stringify({ ...asking, offset: 0 }) })
    const body = await response.json()
    const items = Array.from({ length: Math.min(50, 120 - asking.offset) }, (_, i) => ({ ...body.items[0], id: `${asking.offset + i}` }))
    await route.fulfill({ response, json: { ...body, items, total: 120 } })
  })
  await loginOwner(page, `/cashier?date=${seeded.yesterday}`)
  const rows = page.locator('[data-settled-order]')
  await expect(rows).toHaveCount(8)
  await page.getByRole('button', { name: '展开全部 120 单' }).click()
  await expect(rows).toHaveCount(50)
  await page.getByRole('button', { name: '再看 50 单' }).click()
  await expect(rows).toHaveCount(100)
  await page.getByRole('button', { name: '再看 20 单' }).click()
  await expect(rows).toHaveCount(120)
  await expect(page.getByTestId('settled-more')).toHaveCount(0)
  expect(asked.map(a => a.offset)).toEqual([0, 50, 100])
  await page.unrouteAll({ behavior: 'ignoreErrors' })
})
