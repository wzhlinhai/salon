import { expect, test, type Page } from '@playwright/test'
import { checkoutOrder, createCustomer, getBusinessDate, openOrder, ownerToken, seedShop } from './fixtures/seed'
import { loginOwner, payWith, stubPrint } from './fixtures/ui'
import { api, cash, uniquePhone } from './helpers'

// 今天的色块、一位客人、这个月：三个铺满的画面。库里可能还有别的用例的客人，所以都按本用例的顾客名找。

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

test('今天：点一位客人在右边的单子里收款，收完回到今天、色块变成已结', async ({ page }) => {
  const shop = await seedShop('今天', { price: '88.00' })
  const order = await openOrder(shop.token, { customerId: shop.customer.id, itemId: shop.item.id, staffId: shop.staff.id })
  await stubPrint(page)
  await loginOwner(page)

  const block = page.getByTestId('day-block').filter({ hasText: shop.customer.name })
  await expect(block).toHaveAttribute('data-state', 'serving')
  await block.getByRole('button').click()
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
  await expect(block).toHaveAttribute('data-state', 'done')
  await expect(block).toContainText('已结 ¥88')
})

test('今天：Esc 放回去，焦点回到那块；带着网址刷新仍是这位客人，返回键也是放回去', async ({ page }) => {
  const shop = await seedShop('放回', { price: '88.00' })
  await openOrder(shop.token, { customerId: shop.customer.id, itemId: shop.item.id, staffId: shop.staff.id })
  await loginOwner(page)

  const open = page.getByTestId('day-block').filter({ hasText: shop.customer.name }).getByRole('button')
  const stage = page.getByTestId('customer-stage')
  await open.press('Enter')
  await expect(page.getByTestId('stage-close')).toBeFocused()
  await page.keyboard.press('Escape')
  await expect(stage).toHaveCount(0)
  await expect(page).not.toHaveURL(/order=/)
  await expect(open).toBeFocused()

  await open.click()
  await expect(stage).toBeVisible()
  await page.reload()
  await expect(stage.getByRole('heading', { level: 1 })).toHaveText(shop.customer.name)
  await page.getByTestId('stage-close').click()
  await expect(stage).toHaveCount(0)

  await open.click()
  await expect(stage).toBeVisible()
  await page.goBack()
  await expect(stage).toHaveCount(0)
  await expect(page.getByTestId('day-canvas')).toBeVisible()
})

test('今天：放回去时网址还没退回来台面就刷新了，单子不会又打开，焦点留在那块上', async ({ page }) => {
  const shop = await seedShop('晚退', { price: '88.00' })
  await openOrder(shop.token, { customerId: shop.customer.id, itemId: shop.item.id, staffId: shop.staff.id })
  // 扣住浏览器的后退，由用例决定什么时候放行。
  await page.addInitScript(() => {
    const go = history.go.bind(history)
    history.go = delta => void Object.assign(window, { releaseBack: () => go(delta) })
  })
  await page.clock.install()
  await loginOwner(page)

  const open = page.getByTestId('day-block').filter({ hasText: shop.customer.name }).getByRole('button')
  const stage = page.getByTestId('customer-stage')
  await open.press('Enter')
  await expect(page.getByTestId('stage-close')).toBeFocused()
  await page.keyboard.press('Escape')
  await expect(stage).toHaveCount(0)
  await expect(page).toHaveURL(/order=/)

  // 过一分钟，台面自己重读一遍。
  const reread = page.waitForResponse('**/api/ops/list_open_orders')
  await page.clock.runFor(61_000)
  await reread
  await expect(stage).toHaveCount(0)
  await expect(open).toBeFocused()

  await page.evaluate(() => (window as unknown as { releaseBack: () => void }).releaseBack())
  await expect(page).not.toHaveURL(/order=/)
  await expect(open).toBeFocused()

  // 放回去以后还能再点开同一位。
  await open.press('Enter')
  await expect(stage).toBeVisible()

  // 又放回去，网址还没退回来就点开同一位：等退回来了再打开，不会白点。
  await expect(page.getByTestId('stage-close')).toBeFocused()
  await page.keyboard.press('Escape')
  await expect(stage).toHaveCount(0)
  await expect(open).toBeFocused()
  await open.press('Enter')
  await page.evaluate(() => (window as unknown as { releaseBack: () => void }).releaseBack())
  await expect(stage.getByRole('heading', { level: 1 })).toHaveText(shop.customer.name)
  await expect(page).toHaveURL(/order=/)
})

test('今天：单子开着时台面照样能点，直接换到另一位；返回键一次就放回去', async ({ page }) => {
  const shop = await seedShop('换人', { price: '88.00' })
  const other = await createCustomer(shop.token, `换到${shop.customer.name}`, { phone: uniquePhone() })
  const [first, second] = [
    await openOrder(shop.token, { customerId: shop.customer.id, itemId: shop.item.id, staffId: shop.staff.id }),
    await openOrder(shop.token, { customerId: other.id, itemId: shop.item.id, staffId: shop.staff.id })
  ]
  await page.setViewportSize({ width: 1440, height: 900 })
  await loginOwner(page)
  const blocks = page.getByTestId('day-block')
  const stage = page.getByTestId('customer-stage')
  const heading = stage.getByRole('heading', { level: 1 })
  // 没点人时右边是接下来的安排。
  await expect(page.getByTestId('home-side').getByTestId('home-next')).toBeVisible()

  await blocks.filter({ has: page.getByRole('button', { name: new RegExp(`^${shop.customer.name}，`) }) }).getByRole('button').click()
  await expect(heading).toHaveText(shop.customer.name)
  await expect(page.getByTestId('home-side')).toBeHidden()
  await expect(stage.getByTestId('checkout')).toBeInViewport({ ratio: 1 })
  const next = blocks.filter({ hasText: other.name }).getByRole('button')
  await next.click()
  await expect(heading).toHaveText(other.name)
  await expect(page).toHaveURL(new RegExp(`order=${second.id}`))
  await expect(next).toHaveAttribute('aria-current', 'true')
  await page.goBack()
  await expect(stage).toHaveCount(0)
  await expect(page).not.toHaveURL(new RegExp(`${first.id}|${second.id}`))

  // 窄屏放不下两边：单子铺满，顶条不再接键盘。
  await page.setViewportSize({ width: 820, height: 900 })
  await next.click()
  await expect(stage).toHaveRole('dialog')
  expect((await stage.boundingBox())!.width).toBe(820)
  await page.keyboard.press('Escape')
  await expect(stage).toHaveCount(0)
})

test('今天：电脑上默认色块、手机上默认清单，都能换', async ({ page }) => {
  await loginOwner(page)
  await expect(page.getByTestId('day-canvas')).toBeVisible()
  await page.getByRole('link', { name: '清单', exact: true }).click()
  await expect(page.getByTestId('home-next')).toBeVisible()
  await expect(page.getByTestId('day-canvas')).toHaveCount(0)

  await page.setViewportSize({ width: 390, height: 844 })
  await page.goto('/')
  await expect(page.getByTestId('home-next')).toBeVisible()
  await page.getByRole('link', { name: '色块', exact: true }).click()
  await expect(page.getByTestId('day-canvas')).toBeVisible()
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
  await expect(page.getByTestId('month-day')).toContainText(/位客/)
  if (count > 1) {
    await bars.last().press('ArrowLeft')
    await expect(bars.nth(count - 2)).toHaveAttribute('aria-pressed', 'true')
    await expect(bars.nth(count - 2)).toBeFocused()
  }
})

test('今天：没人约也没人来时，画布上写明白并给去预约的按钮，人名和钟点还在', async ({ page }) => {
  const { token, staff, position } = await seedShop('空档')
  // 首页只给选了岗位的员工画列。
  await api(token, 'update_staff', { staff_id: staff.id, name: staff.name, number: staff.name.slice('发型师'.length), position_id: position.id })
  await noGuests(page)
  await loginOwner(page, '/?view=blocks')
  const empty = page.getByTestId('day-canvas').locator('..').getByTestId('empty-state')
  await expect(empty).toContainText('今天还没有预约，也没有客人在店')
  await expect(page.getByTestId('day-block')).toHaveCount(0)
  await expect(page.getByTestId('day-canvas')).toContainText(staff.name)
  await empty.getByRole('link', { name: '去预约', exact: true }).click()
  await expect(page).toHaveURL('/bookings')

  // 有员工但都没选岗位：说清楚缺什么；名单读不到时不下这个结论。
  await page.route('**/api/ops/get_staff_floor', async (route) => {
    const response = await route.fetch()
    await route.fulfill({ response, json: { ...await response.json(), staff: [] } })
  })
  await page.goto('/?view=blocks')
  await expect(empty).toContainText('还没有员工设岗位')
  await expect(empty.getByRole('link', { name: '去设岗位', exact: true })).toBeVisible()
  await page.unroute('**/api/ops/get_staff_floor')
  await page.route('**/api/ops/get_staff_floor', route => route.abort())
  await page.reload()
  await expect(empty).toContainText('今天还没有预约，也没有客人在店')
})

test('今天：发型师多到一屏放不下时写「还有几位」，点了滚过去，看到最后一位就不写了', async ({ page }) => {
  const { token, staff, position } = await seedShop('人多')
  await api(token, 'update_staff', { staff_id: staff.id, name: staff.name, number: staff.name.slice('发型师'.length), position_id: position.id })
  await page.route('**/api/ops/get_staff_floor', async (route) => {
    const response = await route.fetch()
    const json = await response.json()
    const one = json.staff.find((s: { staff: { id: string } }) => s.staff.id === staff.id)
    await route.fulfill({ response, json: { ...json, staff: Array.from({ length: 24 }, (_, i) => ({ ...one, staff: { id: `many-${i}`, name: `第${i + 1}位` } })) } })
  })
  await noGuests(page)
  await page.setViewportSize({ width: 1024, height: 768 })
  await loginOwner(page, '/?view=blocks')
  const more = page.getByTestId('day-more')
  const last = page.getByTestId('day-heads').getByRole('heading', { name: '第24位', exact: true })
  await expect(more).toHaveText(/^还有 \d+ 位$/)
  await expect(last).not.toBeInViewport()
  for (let i = 0; i < 5 && await more.count(); i++) {
    const before = await more.textContent()
    await more.click()
    await expect(more.filter({ hasText: before! })).toHaveCount(0)
  }
  await expect(more).toHaveCount(0)
  await expect(last).toBeInViewport()
})

test('今天：刚过整点、台面又从这个整点画起时，现在几点整个露在人名右边，也不和钟点叠在一起', async ({ page }) => {
  await loginOwner(page)
  const day = await getBusinessDate(await ownerToken())
  // 开门前一小时画布从现在这个整点画起。
  await noGuests(page)
  for (const time of ['07:00', '07:07', '07:16', '07:18', '07:40']) {
    await page.clock.setFixedTime(new Date(`${day}T${time}:00+08:00`))
    await page.goto('/?view=blocks')
    const clock = page.getByTestId('day-clock')
    await expect(clock).toContainText(time)
    const box = (await clock.boundingBox())!
    const heads = (await page.getByTestId('day-heads').boundingBox())!
    expect(box.x, time).toBeGreaterThanOrEqual(heads.x + heads.width - 1)
    for (const label of await page.getByTestId('day-hour').filter({ visible: true }).all()) {
      const hour = (await label.boundingBox())!
      expect(hour.x + hour.width <= box.x || hour.x >= box.x + box.width, `${time} 和 ${await label.textContent()}`).toBe(true)
    }
  }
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
