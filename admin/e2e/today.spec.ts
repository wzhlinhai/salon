import { expect, test, type Locator, type Page } from '@playwright/test'
import { checkoutOrder, createCustomer, getBusinessDate, openOrder, seedShop } from './fixtures/seed'
import { loginOwner, payWith, pickItem, stubPrint } from './fixtures/ui'
import { api, cash, uniquePhone } from './helpers'

// 今天的照片墙、一位客人、今天和本月实收。库里可能还有别的用例的客人和员工，所以都按本用例的名字找。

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
  // 员工、单子、预约先后读到，照片会重排一次，等排稳了再量。
  await expect(async () => {
    const tops = await tiles.evaluateAll(all => all.slice(0, 4).map(el => Math.round(el.getBoundingClientRect().top)))
    expect(tops[2]).toBe(tops[0])
    expect(tops[3]).toBeGreaterThan(tops[0]!)
  }).toPass()
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390)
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

test('今天：电脑上收款和收银页同一个付款栏，按钮写金额，紧跟在付款方式下面', async ({ page }) => {
  const shop = await seedShop('付款栏', { price: '88.00' })
  await openOrder(shop.token, { customerId: shop.customer.id, itemId: shop.item.id, staffId: shop.staff.id })
  await loginOwner(page)
  await openGuest(await tileOf(page, shop.staff.name))
  const stage = page.getByTestId('customer-stage')
  const pay = stage.getByTestId('order-pay')
  await pay.getByRole('radio', { name: '现金', exact: true }).click()
  await expect(pay.getByTestId('checkout')).toHaveText('现金收 ¥88.00')
  await expect(pay.getByTestId('cash-expected')).toHaveText('88.00')
  const [methods, button] = await Promise.all([pay.getByTestId('sale-payments').boundingBox(), pay.getByTestId('checkout').boundingBox()])
  expect(button!.y - (methods!.y + methods!.height)).toBeLessThan(40)
  // 项目只在单子上写一遍。
  await expect(stage.getByText(shop.item.name, { exact: true })).toHaveCount(1)
})

test('今天、收银：顾客资料没读到时写明安全提醒没显示，重试后出现过敏内容', async ({ page }) => {
  const shop = await seedShop('没读到', { price: '88.00' })
  const note = `染膏过敏${shop.suffix}`
  await api(shop.token, 'add_safety_label', { customer_id: shop.customer.id, kind: 'allergy', source: 'customer_said', observed_on: await getBusinessDate(shop.token), note })
  const order = await openOrder(shop.token, { customerId: shop.customer.id, itemId: shop.item.id, staffId: shop.staff.id })
  await loginOwner(page)
  for (const [path, scope] of [[`/?order=${order.id}`, 'customer-stage'], [`/cashier?order=${order.id}`, 'selected-order']] as const) {
    await page.route('**/api/ops/get_customer', route => route.abort())
    await page.goto(path)
    const box = page.getByTestId(scope)
    await expect(box.getByTestId('glance-error')).toContainText('过敏等安全提醒未显示')
    await page.unroute('**/api/ops/get_customer')
    await box.getByTestId('glance-error').getByRole('button', { name: '重试', exact: true }).click()
    await expect(box.getByTestId('safety-note')).toHaveText(`过敏：${note}`)
    await expect(box.getByTestId('glance-error')).toHaveCount(0)
  }
})

test('今天、收银：没记过敏的顾客做染烫时提醒先问，记了过敏或只剪发时不提醒；选人的地方写岗位名', async ({ page }) => {
  const shop = await seedShop('染前问', { price: '88.00' })
  const order = await openOrder(shop.token, { customerId: shop.customer.id, itemId: shop.item.id, staffId: shop.staff.id })
  let color = 'dye'
  await page.route('**/api/ops/list_item_colors', async (route) => {
    const response = await route.fetch()
    const json = await response.json() as { items: { item_id: string }[] }
    await route.fulfill({ response, json: { items: json.items.map(row => row.item_id === shop.item.id ? { ...row, color } : row) } })
  })
  await loginOwner(page)
  const places = [[`/?order=${order.id}`, 'customer-stage'], [`/cashier?order=${order.id}`, 'selected-order']] as const
  for (const [path, scope] of places) {
    await page.goto(path)
    await expect(page.getByTestId(scope).getByTestId('ask-allergy')).toHaveText('未记录过敏信息，烫染前须确认')
    await expect(page.getByTestId(scope).getByTestId('position-name').first()).not.toHaveText(/^岗位/)
  }
  color = 'cut'
  for (const [path, scope] of places) {
    await page.goto(path)
    await expect(page.getByTestId(scope)).toContainText(shop.phone)
    await expect(page.getByTestId('ask-allergy')).toHaveCount(0)
  }
  color = 'dye'
  await api(shop.token, 'add_safety_label', { customer_id: shop.customer.id, kind: 'allergy', source: 'customer_said', observed_on: await getBusinessDate(shop.token), note: '染膏' })
  for (const [path, scope] of places) {
    await page.goto(path)
    await expect(page.getByTestId(scope).getByTestId('safety-note')).toHaveText('过敏：染膏')
  }
})

test('今天：稍后到店和今天实收都在首屏；待处理多了，标题旁才补一个实收', async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 900 })
  // 有人在做，才是平常的排法；全店空着另有一条。
  const shop = await seedShop('首屏')
  await openOrder(shop.token, { customerId: shop.customer.id, itemId: shop.item.id, staffId: shop.staff.id })
  const paid = await openOrder(shop.token, { customerId: shop.customer.id, itemId: shop.item.id, staffId: shop.staff.id })
  await checkoutOrder(shop.token, paid.id, cash(paid.net))
  await page.route('**/api/ops/list_drafts', async (route) => {
    const response = await route.fetch()
    const json = await response.json()
    for (const key of Object.keys(json)) if (Array.isArray(json[key])) json[key] = []
    await route.fulfill({ response, json })
  })
  // 测试库里员工多，照片墙会排成两排：先只留这一位（手上有单），再换成 13 位。
  await noGuests(page)
  let crew = 1
  await page.route('**/api/ops/get_staff_floor', async (route) => {
    const response = await route.fetch()
    const json = await response.json() as { staff: { position_id: string | null, staff: { id: string, name: string } }[] }
    const own = json.staff.filter(row => row.staff.id === shop.staff.id)
    const staff = Array.from({ length: crew }, (_, i) => own.map(row => ({ ...row, position_id: shop.position.id })).map(row => i ? { ...row, open_orders: [], next_appointment_at: null, staff: { id: `0195b000-0000-7000-8000-0000000002${10 + i}`, name: `同事${i}` } } : row)).flat()
    await route.fulfill({ response, json: { ...json, queues: [], staff } })
  })
  let waiting = 0
  await page.route('**/api/ops/list_my_reminders', route => route.fulfill({ json: {
    unread_count: waiting,
    items: Array.from({ length: waiting }, (_, i) => ({
      id: `0195b000-0000-7000-8000-0000000001a${i}`, tier: 'daily', subject_kind: 'coupon_redemption', subject_id: '0195b000-0000-7000-8000-0000000001ff',
      body: `第 ${i + 1} 件事`, sent_at: new Date(Date.now() - 600_000).toISOString(), read_at: null, replies: [], notifications: []
    }))
  } }))
  await loginOwner(page)
  await expect(page.getByTestId('home-today')).toBeInViewport({ ratio: 1 })
  await expect(page.getByTestId('home-sum')).toHaveCount(0)
  await expect(page.getByTestId('home-next').getByRole('heading', { name: '稍后到店' })).toBeInViewport()
  const [next, money] = await Promise.all([page.getByTestId('home-next').boundingBox(), page.getByTestId('home-today').boundingBox()])
  expect(next!.y).toBeLessThan(money!.y)

  waiting = 3
  await page.reload()
  await expect(page.getByTestId('home-sum')).toContainText('实收 ¥')

  waiting = 0
  crew = 13
  await page.reload()
  await expect(page.getByTestId('home-sum')).toContainText('实收 ¥')
})

// 全店都空着：没有预约、没有在做的单，也没开轮牌。
async function allIdle(page: Page, staffIds: string[]) {
  await noGuests(page)
  await page.route('**/api/ops/get_staff_floor', async (route) => {
    const response = await route.fetch()
    const json = await response.json() as { staff: { staff: { id: string } }[] }
    const staff = json.staff.filter(row => staffIds.includes(row.staff.id)).map(row => ({ ...row, open_orders: [], next_appointment_at: null }))
    await route.fulfill({ response, json: { ...json, queues: [], staff } })
  })
}

test('今天：全店空着时照片墙收成一行，实收和走势提到前面；点空着的员工能开单、新建预约，人已选好', async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 800 })
  const shop = await seedShop('空闲甲')
  const other = await seedShop('空闲乙')
  for (const { token, staff, position } of [shop, other]) {
    await api(token, 'update_staff', { staff_id: staff.id, name: staff.name, number: staff.name.slice('发型师'.length), position_id: position.id })
  }
  await allIdle(page, [shop.staff.id, other.staff.id])
  await loginOwner(page)
  const floor = page.getByTestId('home-floor')
  await expect(floor.getByRole('heading', { name: '2 人空闲' })).toBeVisible()
  await expect(floor.getByTestId('floor-row')).toHaveCount(2)
  expect((await floor.boundingBox())!.height).toBeLessThan(180)
  const [money, inbox, next] = await Promise.all(['home-today', 'home-inbox', 'home-next'].map(id => page.getByTestId(id).boundingBox()))
  expect(money!.x).toBeLessThan(inbox!.x)
  expect(next!.y).toBeGreaterThan(inbox!.y)
  await expect(page.getByTestId('home-next').getByTestId('empty-state')).toBeVisible()
  // 大字已经写了今天实收，标题旁不再写一遍。
  await expect(page.getByTestId('home-sum')).toHaveCount(0)

  const tile = page.locator(`[data-testid="floor-row"][data-staff="${shop.staff.id}"]`)
  await photoOf(tile).click()
  await tile.getByTestId('tile-open-order').click()
  const order = page.getByRole('dialog', { name: '开单', exact: true })
  await pickItem(order, shop.item.name)
  await expect(order.getByRole('combobox', { name: '项目1岗位1员工' })).toContainText(shop.staff.name)

  await page.goto('/')
  await photoOf(tile).click()
  await tile.getByTestId('tile-book').click()
  await expect(page).toHaveURL(/\/bookings$/)
  await expect(page.getByRole('dialog', { name: '新建预约', exact: true }).getByRole('combobox', { name: '发型师', exact: true })).toContainText(shop.staff.name)
})

test('今天：营业日没读到时只写加载失败，不再画占位', async ({ page }) => {
  await loginOwner(page)
  await page.route('**/api/ops/get_settings', route => route.fulfill(broken))
  await page.reload()
  await expect(page.getByTestId('load-error').first()).toContainText('今日安排加载失败')
  await expect(page.getByTestId('home-floor').getByRole('status', { name: '加载中' })).toHaveCount(0)
  // 待处理不靠营业日，照样读得到。
  await expect(page.getByTestId('home-inbox')).toBeVisible()
})

const broken = { status: 500, contentType: 'application/problem+json', body: JSON.stringify({ status: 500, detail: 'internal error' }) }

test('今天：好几块都没读到时合成一条，重试后一起回来，读到的照常显示', async ({ page }) => {
  const down = ['list_appointments', 'get_business_report', 'get_staff_floor']
  for (const op of down) await page.route(`**/api/ops/${op}`, route => route.fulfill(broken))
  await loginOwner(page)
  const errors = page.getByTestId('load-error').filter({ visible: true })
  await expect(errors).toHaveCount(1)
  await expect(errors).toContainText('多项内容加载失败')
  await expect(page.getByTestId('home-next')).toBeHidden()
  await expect(page.getByTestId('home-inbox')).toBeVisible()
  for (const op of down) await page.unroute(`**/api/ops/${op}`)
  await errors.getByRole('button', { name: '重试', exact: true }).click()
  await expect(errors).toHaveCount(0)
  await expect(page.getByTestId('home-next')).toBeVisible()
  await expect(page.getByTestId('home-today')).toHaveText(/^¥/)
})

test('今天：营业报表没读到时写加载失败，不写成 ¥0.00，重试后出现金额', async ({ page }) => {
  await page.route('**/api/ops/get_business_report', route => route.fulfill(broken))
  await loginOwner(page)
  const failed = page.getByTestId('home-money-error')
  await expect(failed).toContainText('今天实收加载失败')
  // 今天的和本月的一起没读到，只写一条。
  await expect(page.getByTestId('home-month-unread')).toHaveCount(0)
  await expect(page.getByTestId('home-today')).toHaveCount(0)
  await expect(page.getByTestId('home-sum')).toHaveCount(0)
  await expect(page.getByText('¥0.00', { exact: true })).toHaveCount(0)

  await page.unroute('**/api/ops/get_business_report')
  await failed.getByRole('button', { name: '重试', exact: true }).click()
  await expect(page.getByTestId('home-today')).toHaveText(/^¥/)
  await expect(page.getByTestId('home-month')).toContainText(/本月实收\s*¥/)
  await expect(failed).toHaveCount(0)

  // 读过一次以后再失败，留着旧的数。
  await page.route('**/api/ops/get_business_report', route => route.fulfill(broken))
  const again = page.waitForResponse(r => r.url().endsWith('/api/ops/get_business_report') && r.status() === 500)
  await page.evaluate(() => document.dispatchEvent(new Event('visibilitychange')))
  await again
  await expect(page.getByTestId('home-today')).toHaveText(/^¥/)
  await expect(failed).toHaveCount(0)
})

test('今天：卡和到店记录没读到时写明，不写成新客', async ({ page }) => {
  const shop = await seedShop('没读全', { price: '88.00' })
  const order = await openOrder(shop.token, { customerId: shop.customer.id, itemId: shop.item.id, staffId: shop.staff.id })
  await page.route('**/api/ops/list_service_history', route => route.fulfill(broken))
  await page.route('**/api/ops/list_customer_cards', route => route.fulfill(broken))
  await loginOwner(page)
  await page.goto(`/?order=${order.id}`)
  const stage = page.getByTestId('customer-stage')
  const partial = stage.getByTestId('glance-partial')
  await expect(partial).toContainText('卡余额、到店记录加载失败')
  await expect(stage.getByText('新客', { exact: true })).toHaveCount(0)
  await page.unroute('**/api/ops/list_service_history')
  await page.unroute('**/api/ops/list_customer_cards')
  await partial.getByRole('button', { name: '重试', exact: true }).click()
  await expect(partial).toHaveCount(0)
  await expect(stage.getByText('新客', { exact: true })).toBeVisible()
})

test('键盘走到主按钮时是一圈实心墨线', async ({ page }) => {
  await loginOwner(page)
  const open = page.getByTestId('walk-in')
  await expect(open).toBeVisible()
  await open.focus()
  await page.keyboard.press('Shift+Tab')
  await page.keyboard.press('Tab')
  await expect(open).toBeFocused()
  await expect(open).toHaveCSS('outline', 'rgb(35, 38, 47) solid 2px')
})
