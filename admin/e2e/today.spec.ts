import { expect, test, type Locator, type Page } from '@playwright/test'
import { checkoutOrder, createCustomer, openOrder, seedShop } from './fixtures/seed'
import { loginOwner, payWith, stubPrint } from './fixtures/ui'
import { api, cash, uniquePhone } from './helpers'

// 今天的照片墙、一位客人、本月经营。库里可能还有别的用例的客人和员工，所以都按本用例的名字找。

// 库里有别的用例的单和预约：读回来的清单一律换成空的。
async function noGuests(page: Page) {
  for (const op of ['list_orders', 'list_open_orders', 'list_appointments', 'list_walk_ins']) {
    await page.route(`**/api/ops/${op}`, async (route) => {
      const response = await route.fetch()
      const json = await response.json()
      for (const key of Object.keys(json)) if (Array.isArray(json[key])) json[key] = []
      await route.fulfill({ response, json })
    })
  }
}

// 照片墙上这位员工。库里员工多，先放两排，其余展开了才有；要管的排前面，所以多数时候不用展开。
async function tileOf(page: Page, name: string): Promise<Locator> {
  const tile = page.getByTestId('floor-row').filter({ hasText: name })
  const all = page.getByRole('button', { name: /^展开全部 \d+ 位$/ })
  await expect(tile.or(all).first()).toBeVisible()
  if (!await tile.count()) await all.click()
  await expect(tile).toHaveCount(1)
  return tile
}

const photoOf = (tile: Locator) => tile.getByRole('button').first()

// 点开照片，再点这位顾客的单据。
async function openGuest(tile: Locator) {
  await photoOf(tile).click()
  await tile.getByRole('button', { name: '查看单据', exact: true }).click()
}

test('今天：点开员工照片看单据、收款，收完回到今天，照片不再写这位', async ({ page }) => {
  const shop = await seedShop('今天', { price: '88.00' })
  const order = await openOrder(shop.token, { customerId: shop.customer.id, itemId: shop.item.id, staffId: shop.staff.id })
  await stubPrint(page)
  await loginOwner(page)

  const tile = await tileOf(page, shop.staff.name)
  await expect(tile).toContainText(/剩 \d+ 分/)
  await expect(tile).toContainText(shop.customer.name)
  await openGuest(tile)
  await expect(page).toHaveURL(new RegExp(`order=${order.id}`))
  const stage = page.getByTestId('customer-stage')
  await expect(stage.getByRole('heading', { level: 1 })).toHaveText(shop.customer.name)
  await expect(stage).toContainText(shop.item.name)
  // 名字只写单子顶上那个，收款那块不再写一遍。
  await expect(stage.getByText(shop.customer.name, { exact: true })).toHaveCount(1)
  await expect(stage).toContainText(shop.staff.name)
  await payWith(stage)

  const receipt = page.getByTestId('receipt')
  await expect(receipt).toBeVisible()
  await expect(stage).toHaveCount(0)
  await page.getByTestId('receipt-paper').getByRole('button', { name: '关闭', exact: true }).click()
  await expect(await tileOf(page, shop.staff.name)).not.toContainText(shop.customer.name)
})

test('今天：Esc 返回，焦点回到那张照片；带着网址刷新仍是这位客人，返回键也是返回今天', async ({ page }) => {
  const shop = await seedShop('放回', { price: '88.00' })
  await openOrder(shop.token, { customerId: shop.customer.id, itemId: shop.item.id, staffId: shop.staff.id })
  await loginOwner(page)

  const tile = await tileOf(page, shop.staff.name)
  const open = photoOf(tile)
  const stage = page.getByTestId('customer-stage')
  await openGuest(tile)
  await expect(page.getByTestId('stage-close')).toBeFocused()
  await page.keyboard.press('Escape')
  await expect(stage).toHaveCount(0)
  await expect(page).not.toHaveURL(/order=/)
  await expect(open).toBeFocused()

  await openGuest(tile)
  await expect(stage).toBeVisible()
  await page.reload()
  await expect(stage.getByRole('heading', { level: 1 })).toHaveText(shop.customer.name)
  await page.getByTestId('stage-close').click()
  await expect(stage).toHaveCount(0)

  // 刷新后照片墙又只放前两排，重新找到这位。
  await openGuest(await tileOf(page, shop.staff.name))
  await expect(stage).toBeVisible()
  await page.goBack()
  await expect(stage).toHaveCount(0)
  await expect(tile).toBeVisible()
})

test('今天：返回时网址还没退回来页面就刷新了，单子不会又打开，焦点留在那张照片上', async ({ page }) => {
  const shop = await seedShop('晚退', { price: '88.00' })
  await openOrder(shop.token, { customerId: shop.customer.id, itemId: shop.item.id, staffId: shop.staff.id })
  // 扣住浏览器的后退，由用例决定什么时候放行。
  await page.addInitScript(() => {
    const go = history.go.bind(history)
    history.go = delta => void Object.assign(window, { releaseBack: () => go(delta) })
  })
  await page.clock.install()
  await loginOwner(page)

  const tile = await tileOf(page, shop.staff.name)
  const open = photoOf(tile)
  const stage = page.getByTestId('customer-stage')
  await openGuest(tile)
  await expect(page.getByTestId('stage-close')).toBeFocused()
  await page.keyboard.press('Escape')
  await expect(stage).toHaveCount(0)
  await expect(page).toHaveURL(/order=/)

  // 过一分钟，页面自己重读一遍。
  const reread = page.waitForResponse('**/api/ops/list_open_orders')
  await page.clock.runFor(61_000)
  await reread
  await expect(stage).toHaveCount(0)
  await expect(open).toBeFocused()

  await page.evaluate(() => (window as unknown as { releaseBack: () => void }).releaseBack())
  await expect(page).not.toHaveURL(/order=/)
  await expect(open).toBeFocused()

  // 返回以后还能再点开同一位。
  await openGuest(tile)
  await expect(stage).toBeVisible()

  // 再返回一次，网址还没退回来就点开同一位：等退回来了再打开，不会白点。
  await expect(page.getByTestId('stage-close')).toBeFocused()
  await page.keyboard.press('Escape')
  await expect(stage).toHaveCount(0)
  await expect(open).toBeFocused()
  await openGuest(tile)
  await page.evaluate(() => (window as unknown as { releaseBack: () => void }).releaseBack())
  await expect(stage.getByRole('heading', { level: 1 })).toHaveText(shop.customer.name)
  await expect(page).toHaveURL(/order=/)
})

test('今天：一位员工同时带两位客人，照片上写另有几位，两张单都点得开', async ({ page }) => {
  const shop = await seedShop('两位', { price: '88.00' })
  const other = await createCustomer(shop.token, `另一位${shop.customer.name}`, { phone: uniquePhone() })
  const orders = [
    await openOrder(shop.token, { customerId: shop.customer.id, itemId: shop.item.id, staffId: shop.staff.id }),
    await openOrder(shop.token, { customerId: other.id, itemId: shop.item.id, staffId: shop.staff.id })
  ]
  await loginOwner(page)
  const tile = await tileOf(page, shop.staff.name)
  await expect(tile).toContainText('，另 1 位')
  const stage = page.getByTestId('customer-stage')
  const seen: (string | null)[] = []
  for (const name of ['查看单据', /^服务中 /]) {
    await photoOf(tile).click()
    await tile.getByRole('button', { name }).click()
    await expect(stage.getByTestId('checkout')).toBeInViewport({ ratio: 1 })
    seen.push(new URL(page.url()).searchParams.get('order'))
    await page.goBack()
    await expect(stage).toHaveCount(0)
  }
  expect(seen.sort()).toEqual(orders.map(order => order.id).sort())
})

test('今天：手机上照片一排三张，整页不横着滚', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 })
  await loginOwner(page)
  const tiles = page.getByTestId('floor-row')
  await expect(tiles.nth(3)).toBeVisible()
  const tops = await tiles.evaluateAll(all => all.slice(0, 4).map(el => Math.round(el.getBoundingClientRect().top)))
  expect(tops[2]).toBe(tops[0])
  expect(tops[3]).toBeGreaterThan(tops[0]!)
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390)
})

test('这个月：每天一根色柱，默认看最近一天，左右键换天', async ({ page }) => {
  const shop = await seedShop('月度', { price: '88.00' })
  const order = await openOrder(shop.token, { customerId: shop.customer.id, itemId: shop.item.id, staffId: shop.staff.id })
  await checkoutOrder(shop.token, order.id, cash(order.net))
  await loginOwner(page, '/reports')

  await expect(page.getByTestId('month-total')).toHaveText(/^¥[1-9]/)
  const bars = page.getByTestId('month-columns').getByRole('button')
  const count = await bars.count()
  await expect(bars.last()).toHaveAttribute('aria-pressed', 'true')
  await expect(bars.last()).toHaveAttribute('aria-label', /，¥[1-9]/)
  await expect(page.getByTestId('month-day')).toContainText(/位顾客/)
  if (count > 1) {
    await bars.last().press('ArrowLeft')
    await expect(bars.nth(count - 2)).toHaveAttribute('aria-pressed', 'true')
    await expect(bars.nth(count - 2)).toBeFocused()
  }
})

test('今天：没人约也没人来时，照片墙照样列出员工；都没设岗位时说清缺什么', async ({ page }) => {
  const { token, staff, position } = await seedShop('空档')
  // 首页只列选了岗位的员工。
  await api(token, 'update_staff', { staff_id: staff.id, name: staff.name, number: staff.name.slice('发型师'.length), position_id: position.id })
  await noGuests(page)
  await loginOwner(page)
  await tileOf(page, staff.name)
  await expect(page.getByTestId('home-next').getByTestId('empty-state')).toBeVisible()

  // 有员工但都没选岗位：说清楚缺什么；名单读不到时不下这个结论。
  await page.route('**/api/ops/get_staff_floor', async (route) => {
    const response = await route.fetch()
    await route.fulfill({ response, json: { ...await response.json(), staff: [] } })
  })
  await page.reload()
  const empty = page.getByTestId('home-floor').getByTestId('empty-state')
  await expect(empty).toContainText('未设置员工岗位')
  await expect(empty.getByRole('link', { name: '设置岗位', exact: true })).toBeVisible()
  await page.unroute('**/api/ops/get_staff_floor')
  await page.route('**/api/ops/get_staff_floor', route => route.abort())
  await page.reload()
  await expect(page.getByTestId('home-next')).toBeVisible()
  await expect(page.getByText('未设置员工岗位')).toHaveCount(0)
})

test.describe('触屏', () => {
  test.use({ hasTouch: true, viewport: { width: 390, height: 844 } })

  test('这个月：一天一根的柱子不被撑宽，互相不盖住，点哪天就是哪天', async ({ page }) => {
    await loginOwner(page, '/reports')
    expect(await page.evaluate(() => matchMedia('(pointer: coarse)').matches)).toBe(true)
    const bars = page.getByTestId('month-columns').getByRole('button')
    await expect(bars.first()).toBeVisible()
    const boxes = await bars.evaluateAll(all => all.map(el => el.getBoundingClientRect().toJSON() as DOMRect))
    for (const [i, box] of boxes.entries()) {
      if (i) expect(box.left).toBeGreaterThanOrEqual(boxes[i - 1]!.right - 0.5)
    }
    await bars.first().tap()
    await expect(page.getByTestId('month-day')).toContainText(/\d+\/1(?!\d)/)
  })
})
