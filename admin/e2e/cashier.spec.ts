import { expect, test, type Page } from '@playwright/test'
import { checkoutOrder, createCardType, createCustomer, createItem, createRoleUser, getBusinessDate, openOrder, seedCountCard, seedServiceItem, seedShop, seedValueCard } from './fixtures/seed'
import { abortOnce, choose, deferred, expectTexts, holdOp, loginAs, loginOwner, loginRole, openRow, payWith, pickItem, stubPrint, trackRequests } from './fixtures/ui'
import { api, cash, customerAction, hire, login, owner, uniquePhone, uniqueSuffix } from './helpers'
import { addDays } from '../app/utils/datetime'

type Shop = Awaited<ReturnType<typeof seedShop>>

// 单子多时进行中、已结账都只先列几张，要找的可能在后面：先全部展开。
async function showSettled(page: Page) {
  await expect(page.getByTestId('settled-orders')).toHaveAttribute('aria-busy', 'false')
  const toggle = page.getByTestId('settled-toggle')
  if (await toggle.count() && await toggle.getAttribute('aria-expanded') !== 'true') await toggle.click()
}

// 选中一张单时右边只有收款；已结账和未关联团购券要回到总览才看得到。
async function backToOverview(page: Page) {
  const back = page.getByTestId('cashier-back')
  if (await back.count()) await back.click()
}

function seed() {
  return seedShop('收银')
}

function openSeedOrder<T = { id: string, net: string }>(s: Pick<Shop, 'token' | 'customer' | 'item' | 'staff'>, extra: { customerId?: string, itemId?: string, staffId?: string, paper_date?: string } = {}) {
  return openOrder<T>(s.token, {
    customerId: extra.customerId ?? s.customer.id,
    itemId: extra.itemId ?? s.item.id,
    staffId: extra.staffId ?? s.staff.id,
    paper_date: extra.paper_date
  })
}

async function openAndCheckout(s: Pick<Shop, 'token' | 'customer' | 'item' | 'staff'>, payments: object[] = cash('88.00')) {
  const order = await openSeedOrder(s)
  await checkoutOrder(s.token, order.id, payments)
  return order
}

async function loginCashier(page: Page, orderId?: string) {
  await loginOwner(page, '/cashier')
  if (orderId) await page.locator(`[data-order-id="${orderId}"]`).click()
}

async function scanEnter(page: Page, value: string) {
  const scan = page.getByLabel('扫码或输入手机号、券码')
  await scan.fill(value)
  await scan.press('Enter')
  return scan
}

// 开单弹窗的派人下拉：名字后面跟着此刻的状态（轮到、服务中·至几点、几点有约…），按名字开头找。
function staffOption(page: Page, staffName: string) {
  return page.getByRole('option', { name: new RegExp(`^${staffName}(，|$)`) })
}

// 核销后选团购商品：平台上有两个及以上启用的商品时不替前台选（设计审查 P0-3）；别的用例也建了美团商品，按名字挑。
async function pickDeal(page: Page, dealName: string, label = '团购商品') {
  await choose(page, page, label, new RegExp(`^${dealName}（`))
}

async function chooseItem(page: Page, itemName: string, staffName: string) {
  const dialog = page.getByRole('dialog', { name: '开单' })
  await pickItem(dialog, itemName)
  await dialog.getByRole('combobox', { name: '项目1岗位1员工' }).click()
  await staffOption(page, staffName).click()
  return dialog
}

async function rechargeOnCashier(page: Page, cardTypeName: string, staffName: string, amount = '100.00') {
  await page.getByTestId('cashier-sell-card').click()
  const recharge = page.getByRole('dialog', { name: `充值，${cardTypeName}` })
  await recharge.getByLabel('本金', { exact: true }).fill(amount)
  await choose(page, recharge, '业绩归属人', staffName)
  await page.keyboard.press('Escape')
  await recharge.getByRole('button', { name: /^收 ¥/ }).click()
  await expect(recharge).not.toBeVisible()
}

async function twoItemOrder() {
  const seedData = await seed()
  const other = await seedServiceItem(seedData.token, '收银', { suffix: `${seedData.suffix}b` })
  const order = await openOrder<{ id: string, items: { id: string, item_id: string }[] }>(seedData.token, {
    customerId: seedData.customer.id,
    items: [
      { item_id: seedData.item.id, staff: [{ slot: 1, staff_id: seedData.staff.id }] },
      { item_id: other.item.id, staff: [{ slot: 1, staff_id: other.staff.id }] }
    ]
  })
  return { ...seedData, other, order }
}

test('扫码开单、现金结账并按设置打印小票', async ({ page }) => {
  const { token, suffix, staff, item, customer, phone: phoneNumber } = await seed()
  await page.addInitScript(() => {
    const state = window as unknown as { __receiptPrinted?: number }
    window.print = () => {
      state.__receiptPrinted = (state.__receiptPrinted ?? 0) + 1
    }
  })
  const today = await getBusinessDate(token)
  const header = `小票抬头${suffix}`
  const footer = `小票页尾${suffix}`
  await api(token, 'change_setting', { key: 'receipt_header', value: header, effective_from: today })
  await api(token, 'change_setting', { key: 'receipt_footer', value: footer, effective_from: today })
  await api(token, 'change_setting', { key: 'receipt_show_staff', value: 'hide', effective_from: today })
  await loginCashier(page)
  const scan = await scanEnter(page, phoneNumber)
  // 只找到一位就直接选上（设计审查 P0-1）：扫码框清空，「识别为手机号」也跟着去掉。
  await expect(page.getByTestId('picked-customer')).toContainText(customer.name)
  await expect(scan).toHaveValue('')
  await expect(page.getByTestId('scan-kind')).toHaveCount(0)
  await page.getByRole('button', { name: '为该顾客开单' }).click()
  const dialog = await chooseItem(page, item.name, staff.name)
  await dialog.getByRole('button', { name: '开单', exact: true }).click()
  await expect(dialog).not.toBeVisible()
  await expect(page.getByTestId('selected-order')).toContainText(item.name)
  await expect(page.getByTestId('cash-expected')).toHaveText('88.00')
  await expect(page.getByTestId('payment-status')).toHaveText('请选择收款方式')
  await payWith(page)
  const receipt = page.getByTestId('receipt')
  await expect(receipt).toBeVisible()
  await expect(page.getByTestId('receipt-header')).toHaveText(header)
  await expect(page.getByTestId('receipt-footer')).toHaveText(footer)
  await expect(page.getByTestId('receipt-payments')).toContainText('现金')
  await expect(page.getByTestId('receipt-staff')).toHaveCount(0)
  await expect(page.getByTestId('receipt-customer')).toContainText('*')
  await expect.poll(() => page.evaluate(() => (window as unknown as { __receiptPrinted?: number }).__receiptPrinted ?? 0)).toBe(1)
  await page.getByTestId('receipt-paper').getByRole('button', { name: '关闭', exact: true }).click()
  await showSettled(page)
  await expect(page.getByTestId('settled-orders').locator('[data-settled-order]', { hasText: customer.name })).toContainText('¥88')
  await expect(page.getByTestId('last-receipt')).toBeVisible()
  await page.getByRole('button', { name: '补打小票' }).click()
  await expect(page.getByTestId('receipt-header')).toHaveText(header)
  expect(await page.evaluate(() => (window as unknown as { __receiptPrinted?: number }).__receiptPrinted ?? 0)).toBe(1)
})

test('补录单有标记且超出补录天数被拒绝', async ({ page }) => {
  const s = await seed()
  await stubPrint(page)
  const today = await getBusinessDate(s.token)
  const yesterday = addDays(today, -1)
  const tooOld = addDays(today, -4)
  const normal = await openSeedOrder(s)
  await loginCashier(page)
  await expect(page.locator(`[data-order-id="${normal.id}"]`)).toBeVisible()
  await expect(page.locator(`[data-order-id="${normal.id}"]`).getByTestId('backfill-badge')).toHaveCount(0)
  // 「开单」始终在标题行，选没选单都只有这一个。
  await expect(page.getByRole('button', { name: '开单', exact: true })).toHaveCount(1)

  const submitBackfill = async (date: string) => {
    await page.getByRole('button', { name: '开单', exact: true }).click()
    const dialog = page.getByRole('dialog', { name: '开单' })
    await dialog.getByRole('checkbox', { name: '补录手工单' }).click()
    await dialog.getByLabel('原单营业日').fill(date)
    await chooseItem(page, s.item.name, s.staff.name)
    await dialog.getByRole('button', { name: '开单', exact: true }).click()
    return dialog
  }

  const dialog = await submitBackfill(yesterday)
  await expect(dialog).not.toBeVisible()
  await expect(page.getByTestId('backfill-badge')).toBeVisible()
  await expect(page.getByTestId('selected-backfill')).toBeVisible()
  await expect(page.getByRole('button', { name: '开单', exact: true })).toHaveCount(1)
  await expect(page.getByTestId('cash-expected')).toHaveText('88.00')
  await payWith(page)
  await expect(page.getByTestId('receipt-backfill')).toHaveText('补录')

  await page.getByTestId('receipt-paper').getByRole('button', { name: '关闭', exact: true }).click()
  await submitBackfill(tooOld)
  await expect(page.getByText(/只能补录最近 \d+ 个营业日的单/).first()).toBeVisible()
})

test('团购验券、核销、立即开单、暂不开单后关联与撤销', async ({ page }) => {
  const s = await seed()
  const { token, suffix, staff, item, customer } = s
  await stubPrint(page)
  const deal = await api<{ id: string, name: string }>(token, 'create_groupbuy_deal', {
    platform: 'meituan', name: `团购商品${suffix}`, purchase_price: '59.00', item_id: item.id
  })
  // 同平台再有一个启用的商品：两个以上时不替前台选（设计审查 P0-3）。
  await api(token, 'create_groupbuy_deal', {
    platform: 'meituan', name: `另一团购${suffix}`, purchase_price: '39.00', item_id: item.id
  })
  await openSeedOrder(s)
  const [code1, code2, code3] = [1, 2, 3].map(i => `meituan-${suffix}-${i}`) as [string, string, string]
  await loginCashier(page)

  const scan = await scanEnter(page, code1)
  await expect(page.getByTestId('scan-kind')).toHaveText('识别为券码')
  await expect(page.getByLabel('券码平台')).toBeDisabled()
  await page.getByRole('button', { name: '核销', exact: true }).click()
  await expect(page.getByRole('button', { name: '立即开单', exact: true })).toBeVisible()
  await expect(scan).toBeFocused()
  await expect(page.getByTestId('coupon-deal-hint')).toBeVisible()
  await expect(page.getByRole('button', { name: '立即开单', exact: true })).toBeDisabled()
  await pickDeal(page, `团购商品${suffix}`)
  await expect(page.getByTestId('coupon-deal-hint')).toHaveCount(0)
  await page.getByRole('button', { name: '立即开单', exact: true }).click()
  const groupbuyDialog = page.getByRole('dialog', { name: '团购立即开单' })
  // 团购开单走 open_groupbuy_order 一步完成，不能补录。
  await expect(groupbuyDialog.getByRole('checkbox', { name: '补录手工单' })).toHaveCount(0)
  await groupbuyDialog.getByRole('combobox', { name: '项目1岗位1员工' }).click()
  await staffOption(page, staff.name).click()
  const openedGroupbuy = page.waitForResponse(r => r.url().endsWith('/api/ops/open_groupbuy_order'))
  await groupbuyDialog.getByRole('button', { name: '开单', exact: true }).click()
  expect((await openedGroupbuy).status()).toBe(200)
  await expect(groupbuyDialog).not.toBeVisible()
  await expect(page.getByTestId('coupon-panel')).toHaveCount(0)
  await expect(page.getByTestId('order-groupbuy')).toContainText(deal.name)
  await expect(page.getByTestId('cash-expected')).toHaveText('0.00')
  await page.getByRole('button', { name: /^结账 ¥/ }).click()
  await expect(page.getByTestId('receipt-payments')).toContainText('团购')
  await expect(page.getByTestId('receipt-payments')).toContainText('门店标价 88.00')
  await expect(page.getByTestId('receipt-total')).toHaveText('88.00')
  await page.getByTestId('receipt-paper').getByRole('button', { name: '关闭', exact: true }).click()

  const redeemDeferred = async (code: string) => {
    await scanEnter(page, code)
    await page.getByRole('button', { name: '核销', exact: true }).click()
    await page.getByRole('button', { name: '暂不开单', exact: true }).click()
    await backToOverview(page)
    return page.getByTestId('unlinked-coupons').locator('div').filter({ hasText: code }).last()
  }

  const row2 = await redeemDeferred(code2)
  await expect(page.getByTestId('unlinked-coupons')).toContainText(code2)
  await row2.getByRole('button', { name: '关联挂单' }).click()
  const linkDialog = page.getByRole('dialog', { name: '关联团购券到挂单' })
  await choose(page, linkDialog, '关联到挂单', new RegExp(customer.name))
  // 挂单选了、商品还没选：不能关联。
  await expect(linkDialog.getByRole('button', { name: '关联', exact: true })).toBeDisabled()
  await pickDeal(page, `团购商品${suffix}`, '关联团购商品')
  await linkDialog.getByRole('button', { name: '关联', exact: true }).click()
  await expect(page.getByText('已关联挂单').first()).toBeVisible()
  await page.locator('[data-order-id]').filter({ hasText: customer.name }).first().click()
  await expect(page.getByTestId('order-groupbuy')).toContainText(deal.name)

  const row3 = await redeemDeferred(code3)
  await row3.getByRole('button', { name: '撤销核销' }).click()
  await expect(page.getByText('已撤销核销').first()).toBeVisible()
  // 撤掉最后一张时整块不出现，所以断言「没有含这张券的块」，不要求这块还在。
  await expect(page.getByTestId('unlinked-coupons').filter({ hasText: code3 })).toHaveCount(0)
})

test('切换挂单丢弃旧单的迟到响应', async ({ page }) => {
  const s = await seed()
  const other = await seedServiceItem(s.token, '收银', { suffix: `${s.suffix}b` })
  const first = await createCustomer(s.token, `先开${s.suffix}`, { phone: uniquePhone() })
  const second = await createCustomer(s.token, `后开${s.suffix}`, { phone: uniquePhone() })
  const orderA = await openSeedOrder(s, { customerId: first.id })
  const orderB = await openOrder(s.token, { customerId: second.id, itemId: other.item.id, staffId: other.staff.id })
  await loginCashier(page)
  const requests = trackRequests(page)
  const gate = await holdOp(page, 'get_order', { match: body => body.id === orderA.id })
  const responseA = page.waitForResponse(r => r.url().endsWith('/api/ops/get_order') && (r.request().postDataJSON() as { id?: string }).id === orderA.id)
  await page.locator(`[data-order-id="${orderA.id}"]`).click()
  await gate.ready
  await page.locator(`[data-order-id="${orderB.id}"]`).click()
  await expect(page.getByTestId('selected-order')).toContainText(second.name)
  gate.release()
  await (await responseA).finished()
  await requests.idle()
  await expect(page.getByTestId('selected-order')).toContainText(second.name)
  await expect(page.getByTestId('selected-order').locator(`[data-order-item="${s.item.name}"]`)).toHaveCount(0)
  // 点标题里的顾客名弹小窗。
  await page.getByTestId('selected-order').getByRole('button', { name: second.name, exact: true }).click()
  await expect(page.getByTestId('customer-peek')).toContainText(second.name)
})

test('团购核销结果未知时查询状态沿用同一个幂等键', async ({ page }) => {
  const { suffix } = await seed()
  const code = `unknown-${suffix}`
  await loginCashier(page)
  let redeemKey = ''
  let queryKey = ''
  let redeemCalls = 0
  await page.route('**/api/ops/redeem_coupon', async (route) => {
    redeemCalls++
    redeemKey = (route.request().postDataJSON() as { key: string }).key
    await route.fulfill({ status: 409, contentType: 'application/problem+json', body: JSON.stringify({ detail: '结果未知，请稍后查询' }) })
  })
  await page.route('**/api/ops/get_redemption', async (route) => {
    queryKey = (route.request().postDataJSON() as { key: string }).key
    await route.fulfill({
      status: 200,
      contentType: 'application/json',
      body: JSON.stringify({
        id: '00000000-0000-0000-0000-000000000001',
        platform: 'meituan',
        coupon_code: code,
        key: queryKey,
        status: 'unknown',
        redeemed_at: null,
        revoked_at: null,
        redeemed_by: '00000000-0000-0000-0000-000000000002',
        order_id: null,
        order_payment_id: null,
        deal_id: null,
        purchase_price: null,
        store_price: null,
        linked_at: null,
        created_at: new Date().toISOString()
      })
    })
  })
  const scan = await scanEnter(page, code)
  await page.getByRole('button', { name: '核销', exact: true }).click()
  await expect(page.getByText('核销结果未知，请查询状态，勿重复核销。')).toBeVisible()
  // 扫码框改了字也不清掉结果未知的券：那张券还要查。
  await scan.fill(`next-${suffix}`)
  await expect(page.getByText('核销结果未知，请查询状态，勿重复核销。')).toBeVisible()
  await page.getByRole('button', { name: '查询状态', exact: true }).click()
  await expect.poll(() => queryKey).toBe(redeemKey)
  expect(queryKey).toBe(redeemKey)
  expect(redeemCalls).toBe(1)
  await expect(page.getByTestId('coupon-status')).toHaveText('结果未知')
})

test('用次卡结账并在小票显示剩余次数', async ({ page }) => {
  const s = await seed()
  await seedCountCard(s.token, { name: `次卡${s.suffix}`, customerId: s.customer.id, staffId: s.staff.id, itemId: s.item.id })
  const order = await openSeedOrder(s)
  await stubPrint(page)
  await loginCashier(page, order.id)
  await expect(page.getByTestId('cash-expected')).toHaveText('88.00')
  await page.getByRole('button', { name: '次卡扣次', exact: true }).click()
  const dialog = page.getByRole('dialog', { name: '次卡扣次', exact: true })
  await expect(dialog.getByRole('combobox', { name: '次卡' })).toContainText('剩 2 次')
  await dialog.getByRole('button', { name: '使用此卡', exact: true }).click()
  await expect(page.getByTestId('cash-expected')).toHaveText('0.00')
  await expect(page.getByTestId('payment-status')).toHaveText('无需补款，待结账')
  await expect(page.getByTestId('count-payments')).toContainText(s.item.name)
  await page.getByRole('button', { name: /^结账 ¥/ }).click()
  await expect(page.getByTestId('receipt-cards')).toContainText(s.item.name)
  await expect(page.getByTestId('receipt-cards')).toContainText('1 次')
})

// 设计审查视觉统一：进行中那一行写「谁做到几点」，和首页时间线同一句；看不到在岗状态的人只写名字。
test('进行中列表写谁做到几点，没有看轮牌权限时只写名字', async ({ page }) => {
  const s = await seed()
  const order = await openSeedOrder(s)
  await loginCashier(page)
  const row = page.locator(`[data-order-id="${order.id}"]`)
  await expect(row).toContainText(s.item.name)
  // 时间照在岗状态里这张单、这个人最晚的一段，按门店时间写。
  const floor = await api<{ staff: { staff: { id: string }, open_orders: { order_id: string, ends_at: string }[] }[] }>(s.token, 'get_staff_floor', {})
  const endsAt = floor.staff.find(entry => entry.staff.id === s.staff.id)!.open_orders.filter(o => o.order_id === order.id).map(o => o.ends_at).sort().at(-1)!
  const until = new Intl.DateTimeFormat('en-GB', { timeZone: 'Asia/Shanghai', hour: '2-digit', minute: '2-digit', hour12: false }).format(new Date(endsAt))
  await expect(row.getByTestId('open-order-serving')).toHaveText(`${s.staff.name} 预计 ${until} 完成`)

  // 过了点还没做完：超时写在最前，窄屏截断也看得到。
  const overtime = { ...floor, staff: floor.staff.map(entry => ({ ...entry, open_orders: entry.open_orders.map(o => ({ ...o, ends_at: new Date(Date.now() - 12.5 * 60_000).toISOString() })) })) }
  await page.route('**/api/ops/get_staff_floor', route => route.fulfill({ json: overtime }))
  await page.reload()
  await expect(row.getByTestId('open-order-serving')).toHaveText(new RegExp(`^超时 1[23] 分钟，${s.staff.name}$`))
  await page.unroute('**/api/ops/get_staff_floor')

  const cashier = await createRoleUser(s.token, `不看轮牌${s.suffix}`, 'floorless', s.suffix, [
    { permission: 'order.create' }, { permission: 'payment.collect' }, { permission: 'customer.view', scope: 'store' }
  ])
  await login(page, cashier.account, cashier.password)
  const floorCalls: string[] = []
  page.on('request', (r) => {
    if (r.url().includes('/api/ops/get_staff_floor')) floorCalls.push(r.url())
  })
  const requests = trackRequests(page)
  await page.goto('/cashier')
  await expect(row.getByTestId('open-order-serving')).toHaveText(s.staff.name)
  // 列表读完、请求都停了还只写名字：前台没去读在岗状态，不是没赶上。
  await requests.idle()
  await expect(row.getByTestId('open-order-serving')).toHaveText(s.staff.name)
  expect(floorCalls).toEqual([])
})

// 设计审查 P2-20：手机宽度也能开单、收银——顾客那条不挤成一个字，项目行不出框，点了单占满整屏。
test('手机宽度开单不出框，点进行中的单占满整屏，返回回到列表', async ({ page }) => {
  const s = await seed()
  const order = await openSeedOrder(s)
  // 店里同时挂着 8 张单：列表比一屏长，返回时要回到原来的位置。
  for (let i = 0; i < 7; i++) await api(s.token, 'open_order', { gender: 'female', designated: false, items: [{ item_id: s.item.id, staff: [] }] })
  await page.setViewportSize({ width: 320, height: 640 })
  await loginOwner(page)
  // 开完单后页面还要读一遍没关联的团购券，读完才把光标放回扫码框；CI 慢的时候这一步落在开单框关掉之后，不能把占满整屏的单又拉走。
  let slowUnlinked = false
  await page.route('**/api/ops/list_redemptions', async (route) => {
    if (slowUnlinked) await new Promise(resolve => setTimeout(resolve, 1500))
    await route.continue()
  })
  await page.goto('/cashier?open=walkin')
  const dialog = page.getByRole('dialog', { name: '开单', exact: true })
  await expect(dialog.getByTestId('open-order-customer')).toContainText('未识别顾客')
  await pickItem(dialog, s.item.name)
  const row = dialog.getByTestId('order-item-row')
  await expect(row.getByRole('combobox', { name: '项目1岗位1员工' })).toBeVisible()
  const box = await dialog.boundingBox()
  for (const part of [dialog.getByTestId('open-order-customer'), row, row.getByRole('combobox', { name: '项目1岗位1员工' }), dialog.getByRole('button', { name: '开单', exact: true })]) {
    const b = (await part.boundingBox())!
    expect(b.x + b.width).toBeLessThanOrEqual(box!.x + box!.width)
  }
  // 按钮上的字一行写完：高度和桌面一样，不竖着排。
  expect((await dialog.getByRole('button', { name: '取消', exact: true }).boundingBox())!.height).toBeLessThan(48)
  // 占满整屏：列表和底栏收起，单子从顶上开始，「待收」和「结账」钉在底部。
  const panelOnScreen = async () => {
    await expect(page.getByTestId('phone-back')).toBeVisible()
    await expect(page.getByTestId('phone-nav')).toBeHidden()
    await expect(page.locator(`[data-order-id="${order.id}"]`)).toBeHidden()
    await expect(async () => {
      const top = (await page.getByTestId('selected-order').boundingBox())!.y
      expect(top).toBeGreaterThanOrEqual(0)
      expect(top).toBeLessThan(200)
    }).toPass()
    const pay = page.getByTestId('phone-action').getByTestId('checkout')
    await expect(pay).toBeInViewport({ ratio: 1 })
    const b = (await pay.boundingBox())!
    expect(b.x + b.width).toBeLessThanOrEqual(320)
    expect(b.height).toBeGreaterThanOrEqual(44)
  }
  slowUnlinked = true
  const unlinkedRead = page.waitForResponse('**/api/ops/list_redemptions')
  await dialog.getByRole('button', { name: '开单', exact: true }).click()
  await expect(dialog).toBeHidden()
  await panelOnScreen()
  await unlinkedRead
  await panelOnScreen()

  // 顶条返回键回列表，再点开另一张；浏览器的后退也是回列表，列表停在刚才的位置。
  await page.getByTestId('phone-back').click()
  await expect(page.getByTestId('phone-nav')).toBeVisible()
  const row1 = page.locator(`[data-order-id="${order.id}"]`)
  await row1.scrollIntoViewIfNeeded()
  const scroller = page.getByTestId('page-scroll')
  const before = await scroller.evaluate(el => el.scrollTop)
  await row1.click()
  await expect(page).toHaveURL(/view=order/)
  await panelOnScreen()
  await page.goBack()
  await expect(row1).toBeVisible()
  await expect(row1).toHaveAttribute('aria-current', 'true')
  await expect.poll(() => scroller.evaluate(el => el.scrollTop)).toBe(before)
  await row1.click()
  await panelOnScreen()
  // 页面不横着滚：量顶条和底栏之间会滚的那层（顶条自己可以横着滑，见 shell.spec.ts）。
  const sideways = await page.getByTestId('page-scroll').evaluate(panel => [panel, ...panel.querySelectorAll('*')].filter((el) => {
    const overflow = getComputedStyle(el).overflowX
    return (el === panel || overflow === 'auto' || overflow === 'scroll') && el.scrollWidth > el.clientWidth
  }).length)
  expect(sideways).toBe(0)
  await page.unrouteAll({ behavior: 'ignoreErrors' })
})

// 桌面长挂单列表：点最后一张时右边小票在屏幕上方，先把它带回眼前再收款。
test('桌面滚到 52 张挂单末尾，点单仍能看到当前小票', async ({ page }) => {
  const s = await seed()
  const order = await openSeedOrder(s)
  // 只补足列表行；被点击的最后一单仍由真实接口读取。不要把 51 张挂单留给其他用例。
  await page.route('**/api/ops/list_open_orders', async (route) => {
    const response = await route.fetch()
    const body = await response.json()
    const target = body.items.find((row: { id: string }) => row.id === order.id)
    if (!target) throw new Error('测试挂单不在列表里')
    const items = Array.from({ length: 51 }, (_, i) => ({ ...target, id: `fixture-${i}` }))
    await route.fulfill({ response, json: { ...body, items: [...items, target] } })
  })
  await loginOwner(page)
  for (const width of [1024, 1366]) {
    await page.setViewportSize({ width, height: 768 })
    await page.goto('/cashier')
    const openOrders = page.getByTestId('open-order')
    await expect(openOrders).toHaveCount(52)
    const last = openOrders.last()
    await last.scrollIntoViewIfNeeded()
    await expect(page.getByTestId('order-receipt')).toHaveCount(0)
    await last.click()
    await expect(last).toHaveAttribute('aria-current', 'true')
    const heading = page.getByTestId('order-receipt').getByRole('heading', { name: s.customer.name })
    await expect(heading).toBeInViewport({ ratio: 1 })
  }
})

// 设计审查 P1-14：结账时卡里钱不够，原地给这张卡充值，充完回到这张单按卡余额收。
test('结账时卡余额不够原地充值，充完按卡余额收', async ({ page }) => {
  const s = await seed()
  const { cardType } = await seedValueCard(s.token, { name: `少余额${s.suffix}`, customerId: s.customer.id, staffId: s.staff.id, principal: '50.00' })
  const order = await openSeedOrder(s)
  await loginCashier(page, order.id)
  await expect(page.getByTestId('cash-expected')).toHaveText('88.00')
  await expect(page.getByLabel('计价卡')).toContainText(cardType.name)
  await expect(page.getByTestId('card-short')).toHaveText('余额不足')
  const cardBalance = page.getByTestId('sale-payments').getByRole('radio', { name: '卡余额', exact: true })
  await expect(cardBalance).toHaveAttribute('aria-checked', 'false')

  await rechargeOnCashier(page, cardType.name, s.staff.name)
  // 回到这张单：余额 150 够付，收款默认卡余额。
  await expect(page.getByTestId('card-short')).toHaveCount(0)
  await expect(page.getByLabel('计价卡')).toContainText('本金 ¥150')
  await expect(cardBalance).toHaveAttribute('aria-checked', 'true')
  await expect(page.getByTestId('payment-status')).toHaveText('待结账')
})

test('结账时没卡的顾客原地办卡，办好的储值卡选上计价', async ({ page }) => {
  const s = await seed()
  const cardType = await createCardType(s.token, { name: `原地办卡${s.suffix}` })
  const items = [{ item_id: s.item.id, staff: [{ slot: 1, staff_id: s.staff.id }] }]
  const bare = await openSeedOrder(s)
  const walkin = await api<{ id: string }>(s.token, 'open_order', { gender: 'male', designated: false, items })
  await loginCashier(page, walkin.id)
  // 散客单挂的是没留电话的占位顾客：不给它办卡。
  await expect(page.getByTestId('cash-expected')).toHaveText('88.00')
  await expect(page.getByTestId('cashier-sell-card')).toHaveCount(0)
  await page.locator(`[data-order-id="${bare.id}"]`).click()
  await expect(page.getByTestId('cash-expected')).toHaveText('88.00')
  await expect(page.getByTestId('cashier-sell-card')).toHaveText('办卡')
  await page.getByTestId('cashier-sell-card').click()
  const opening = page.getByRole('dialog', { name: '开卡', exact: true })
  await choose(page, opening, '卡类型', cardType.name)
  await opening.getByLabel('本金', { exact: true }).fill('200.00')
  await choose(page, opening, '业绩归属人', s.staff.name)
  await page.keyboard.press('Escape')
  await opening.getByRole('button', { name: '开卡', exact: true }).click()
  await expect(opening).not.toBeVisible()
  await expect(page.getByLabel('计价卡')).toContainText(cardType.name)
  await expect(page.getByTestId('cashier-sell-card')).toHaveText('充值')
  await expect(page.getByTestId('sale-payments').getByRole('radio', { name: '卡余额', exact: true })).toHaveAttribute('aria-checked', 'true')
})

test('结账时充值回来，已经点好的次卡抵扣还在', async ({ page }) => {
  const s = await seed()
  const second = await createItem(s.token, { name: `充值加项${s.suffix}`, price: '30.00' })
  await seedCountCard(s.token, { name: `次卡${s.suffix}`, customerId: s.customer.id, staffId: s.staff.id, itemId: s.item.id })
  const { cardType } = await seedValueCard(s.token, { name: `少一点${s.suffix}`, customerId: s.customer.id, staffId: s.staff.id, principal: '10.00' })
  const order = await openOrder(s.token, {
    customerId: s.customer.id,
    items: [{ item_id: s.item.id, staff: [{ slot: 1, staff_id: s.staff.id }] }, { item_id: second.id, staff: [] }]
  })
  await loginCashier(page, order.id)
  await expect(page.getByLabel('计价卡')).toContainText(cardType.name)
  await page.getByRole('button', { name: '次卡扣次', exact: true }).first().click()
  await page.getByRole('dialog', { name: '次卡扣次', exact: true }).getByRole('button', { name: '使用此卡', exact: true }).click()
  await expect(page.getByTestId('count-payments')).toContainText(s.item.name)
  await expect(page.getByTestId('cash-expected')).toHaveText('30.00')
  await expect(page.getByTestId('card-short')).toHaveText('余额不足')

  await rechargeOnCashier(page, cardType.name, s.staff.name)
  await expect(page.getByLabel('计价卡')).toContainText('本金 ¥110')
  await expect(page.getByTestId('count-payments')).toContainText(s.item.name)
  await expect(page.getByTestId('cash-expected')).toHaveText('30.00')
  await expect(page.getByTestId('sale-payments').getByRole('radio', { name: '卡余额', exact: true })).toHaveAttribute('aria-checked', 'true')
})

test('没有开卡权限的收银员，结账时不显示办卡、充值', async ({ page }) => {
  const s = await seed()
  const { cardType } = await seedValueCard(s.token, { name: `只收银${s.suffix}`, customerId: s.customer.id, staffId: s.staff.id, principal: '10.00' })
  const order = await openSeedOrder(s)
  const cashier = await createRoleUser(s.token, `只收银${s.suffix}`, 'collect', s.suffix, [
    { permission: 'order.create' }, { permission: 'payment.collect' }, { permission: 'customer.view', scope: 'store' }
  ])
  await loginAs(page, cashier, '/cashier')
  await page.locator(`[data-order-id="${order.id}"]`).click()
  // 计价卡照常能选、余额不够照常写，只是没有办卡、充值。
  await expect(page.getByLabel('计价卡')).toContainText(cardType.name)
  await expect(page.getByTestId('card-short')).toHaveText('余额不足')
  await expect(page.getByTestId('cashier-sell-card')).toHaveCount(0)
})

// 设计审查 P1-15：认出的老顾客，开单弹窗照她最近一张结了的单先填好项目，做的人照常选；散客开着认出人也照填。
test('老顾客开单照上次的项目预填，可以改；散客开着认出人也照上次填', async ({ page }) => {
  const s = await seed()
  const second = await createItem(s.token, { name: `上次护理${s.suffix}`, price: '30.00' })
  const paid = async (items: { item_id: string, staff: { slot: number, staff_id: string }[] }[]) => {
    const order = await openOrder<{ id: string, receivable: string }>(s.token, { customerId: s.customer.id, items })
    await checkoutOrder(s.token, order.id, cash(order.receivable))
  }
  // 更早一张只做了护理，最近一张做了剪和护理：照最近那张填。
  await paid([{ item_id: second.id, staff: [] }])
  await paid([{ item_id: s.item.id, staff: [{ slot: 1, staff_id: s.staff.id }] }, { item_id: second.id, staff: [] }])
  const today = await getBusinessDate(s.token)
  const [, month, day] = today.split('-').map(Number)
  await loginOwner(page)
  const dialog = page.getByRole('dialog', { name: '开单', exact: true })
  const rows = dialog.getByTestId('order-item-row')

  await page.goto(`/cashier?open=customer&customer=${s.customer.id}`)
  await expect(dialog.getByTestId('open-order-last')).toHaveText(`已按上次（${month}月${day}日）的项目预填`)
  await expect(rows).toHaveCount(2)
  await expect(rows.nth(0)).toHaveAttribute('data-item', s.item.name)
  await expect(rows.nth(1)).toHaveAttribute('data-item', second.name)
  await page.keyboard.press('Escape')
  await expect(dialog).toBeHidden()

  // 散客开着，认出是她：还没选项目，照上次填。
  await page.goto('/cashier?open=walkin')
  await expect(dialog).toBeVisible()
  await expect(rows).toHaveCount(0)
  // 名字带随机后缀，只认出她一位，直接选上。
  await dialog.getByRole('textbox', { name: '识别顾客' }).fill(s.customer.name)
  await dialog.getByRole('textbox', { name: '识别顾客' }).press('Enter')
  await expect(dialog.getByTestId('open-order-customer')).toContainText(s.customer.name)
  await expect(rows).toHaveCount(2)
  await expect(dialog.getByTestId('open-order-last')).toBeVisible()
})

test('只有一张储值卡时默认按卡计价、卡余额收款；改回不使用卡后卡余额支付要选卡', async ({ page }) => {
  const s = await seed()
  const { cardType } = await seedValueCard(s.token, { name: `储值${s.suffix}`, customerId: s.customer.id, staffId: s.staff.id })
  const order = await openSeedOrder(s)
  await loginCashier(page, order.id)
  await expect(page.getByTestId('cash-expected')).toHaveText('88.00')
  // 一张卡、余额 100 够付 88：计价卡默认选它，收款默认卡余额（工单 #539）。
  await expect(page.getByLabel('计价卡')).toContainText(cardType.name)
  await expect(page.getByTestId('pick-card-hint')).toHaveCount(0)
  // 金额自动填满不等于已经付款。
  const status = page.getByTestId('payment-status')
  await expect(page.getByTestId('sale-payments').getByLabel('金额')).toHaveCount(0)
  await expect(status).toHaveText('待结账')
  const cardBalance = page.getByTestId('sale-payments').getByRole('radio', { name: '卡余额', exact: true })
  await expect(cardBalance).toHaveAttribute('aria-checked', 'true')

  // 改回不使用卡：保留点好的方式，在付款区直接提示，不能用空卡结账。
  let checkoutCalls = 0
  page.on('request', (request) => {
    if (request.url().endsWith('/api/ops/checkout_orders')) checkoutCalls++
  })
  const preview = page.waitForResponse(r => r.url().endsWith('/api/ops/preview_checkout'))
  await page.getByLabel('计价卡').click()
  await page.getByRole('option', { name: '不使用卡', exact: true }).click()
  await preview
  await expect(status).toHaveText('卡余额支付请先选择计价卡')
  await expect(cardBalance).toHaveAttribute('aria-checked', 'true')
  const checkout = page.getByTestId('checkout')
  await expect(checkout).toBeDisabled()
  expect(checkoutCalls).toBe(0)

  // 纠正付款方式后一次点击即可收款，真实回执才代表结账成功。
  await page.evaluate(() => {
    window.print = () => {}
  })
  await page.getByTestId('sale-payments').getByRole('radio', { name: '现金', exact: true }).click()
  await expect(status).toHaveText('待结账')
  await checkout.click()
  await expect(page.getByTestId('receipt-payments')).toContainText('现金')
  expect(checkoutCalls).toBe(1)
})

test('储值卡没读到时先不能结账、也不给办卡；重试后按卡计价，确认不使用卡才按原价收', async ({ page }) => {
  const s = await seed()
  const { cardType } = await seedValueCard(s.token, { name: `没读到${s.suffix}`, customerId: s.customer.id, staffId: s.staff.id })
  const order = await openSeedOrder(s)
  const failCards = () => page.route('**/api/ops/list_customer_cards', route => route.fulfill({ status: 500, contentType: 'application/problem+json', body: JSON.stringify({ status: 500, detail: 'internal error' }) }))
  await failCards()
  await loginCashier(page, order.id)
  const failed = page.getByTestId('cards-error')
  await expect(failed).toContainText('储值卡加载失败')
  await expect(failed.getByTestId('cards-skip')).toBeEnabled()
  await expect(page.getByTestId('checkout')).toHaveCount(0)
  await expect(page.getByTestId('cashier-sell-card')).toHaveCount(0)
  await expect(page.getByLabel('计价卡')).toHaveCount(0)

  await page.unroute('**/api/ops/list_customer_cards')
  await failed.getByRole('button', { name: '重试', exact: true }).click()
  await expect(page.getByLabel('计价卡')).toContainText(cardType.name)
  await expect(page.getByTestId('sale-payments').getByRole('radio', { name: '卡余额', exact: true })).toHaveAttribute('aria-checked', 'true')
  await expect(failed).toHaveCount(0)
  await expect(page.getByTestId('selected-order')).not.toContainText('加载失败')

  // 一直读不到也收得了钱，但要前台自己点一下。
  await failCards()
  await page.goto(`/cashier?order=${order.id}`)
  await failed.getByTestId('cards-skip').click()
  await expect(page.getByTestId('cash-expected')).toHaveText('88.00')
  await expect(page.getByTestId('cashier-sell-card')).toHaveCount(0)
  await payWith(page)
  await expect(page.getByTestId('receipt')).toBeVisible()
})

test('几张储值卡时不替人选卡，提示选一张，收款方式也等前台点', async ({ page }) => {
  const s = await seed()
  await seedValueCard(s.token, { name: `储值${s.suffix}`, customerId: s.customer.id, staffId: s.staff.id })
  await seedValueCard(s.token, { name: `储值${s.suffix}b`, customerId: s.customer.id, staffId: s.staff.id })
  const order = await openSeedOrder(s)
  await loginCashier(page, order.id)
  await expect(page.getByTestId('cash-expected')).toHaveText('88.00')
  await expect(page.getByLabel('计价卡')).toContainText('不使用卡')
  await expect(page.getByTestId('pick-card-hint')).toHaveText('有 2 张卡，选一张计价')
  // 不默认现金：没点方式不能结账，点了哪种按钮上就写哪种（设计审查 2026-12-23）。
  await expect(page.getByTestId('sale-payments').getByRole('radio', { checked: true })).toHaveCount(0)
  const checkout = page.getByTestId('checkout')
  await expect(checkout).toHaveText('请选择收款方式')
  await expect(checkout).toBeDisabled()
  await page.getByTestId('sale-payments').getByRole('radio', { name: '微信', exact: true }).click()
  await expect(checkout).toHaveText('微信收 ¥88.00')
  await expect(checkout).toBeEnabled()
})

test('打折卡余额不够付：没点收款方式时按原价报，点了微信不涨价，点卡余额才打折', async ({ page }) => {
  const s = await seed()
  await seedValueCard(s.token, { name: `八五折${s.suffix}`, customerId: s.customer.id, staffId: s.staff.id, principal: '50.00', cardTypeExtra: { discount_percent: '85' } })
  const order = await openSeedOrder(s)
  await loginCashier(page, order.id)
  const due = page.getByTestId('cash-expected')
  const pay = page.getByTestId('sale-payments')
  await expect(page.getByTestId('checkout')).toHaveText('请选择收款方式')
  await expect(due).toHaveText('88.00')
  await pay.getByRole('radio', { name: '微信', exact: true }).click()
  await expect(page.getByTestId('checkout')).toHaveText('微信收 ¥88.00')
  await pay.getByRole('radio', { name: '卡余额', exact: true }).click()
  await expect(due).toHaveText('74.80')
})

test('计价卡打折时按付款方式计价：不用卡余额付就按原价收，用了卡余额才打折', async ({ page }) => {
  const s = await seed()
  // 八五折储值卡，余额 100 够付 88 打折后的 74.80：计价卡默认选它，收款默认卡余额。
  await seedValueCard(s.token, { name: `八五折${s.suffix}`, customerId: s.customer.id, staffId: s.staff.id, cardTypeExtra: { discount_percent: '85' } })
  const order = await openSeedOrder(s)
  await stubPrint(page)
  await loginCashier(page, order.id)
  const due = page.getByTestId('cash-expected')
  const status = page.getByTestId('payment-status')
  const pay = page.getByTestId('sale-payments')
  await expect(due).toHaveText('74.80')
  await expect(pay.getByRole('radio', { name: '卡余额', exact: true })).toHaveAttribute('aria-checked', 'true')
  await expect(page.getByTestId('card-price-hint')).toHaveCount(0)

  // 改用微信：后端只在用卡余额付时打折，待收要回到原价，不能还按 74.80 结账（外部审查报的问题）。
  // 这次重新试算先失败一回：价钱还是卡价，按钮写「重新计价」，点了不提交，只再算一次。
  let failNoCardPreview = true
  let checkoutCalls = 0
  await page.route('**/api/ops/preview_checkout', async (route) => {
    const noCard = !(route.request().postDataJSON() as { card_id?: string }).card_id
    if (failNoCardPreview && noCard) {
      failNoCardPreview = false
      await route.fulfill({ status: 500, contentType: 'application/problem+json', body: JSON.stringify({ detail: '试算失败' }) })
      return
    }
    await route.continue()
  })
  page.on('request', (request) => {
    if (request.url().endsWith('/api/ops/checkout_orders')) checkoutCalls++
  })
  const failed = page.waitForResponse(r => r.url().endsWith('/api/ops/preview_checkout') && r.status() === 500)
  await pay.getByRole('radio', { name: '微信', exact: true }).click()
  await failed
  await expect(due).toHaveText('74.80')
  await expect(status).toHaveText('计价未更新，请重新计价')
  await page.getByRole('button', { name: '重新计价', exact: true }).click()
  await expect(due).toHaveText('88.00')
  expect(checkoutCalls).toBe(0)
  await expect(status).toHaveText('待结账')
  await expect(page.getByTestId('card-price-hint')).toBeVisible()
  // 换回卡余额：又按八五折。
  await pay.getByRole('radio', { name: '卡余额', exact: true }).click()
  await expect(due).toHaveText('74.80')
  await expect(page.getByTestId('card-price-hint')).toHaveCount(0)

  // 卡余额付一部分、其余微信：仍按卡价；删掉卡余额那行，剩下的微信按原价收全额。
  await pay.getByRole('button', { name: '拆分支付', exact: true }).click()
  const rows = pay.getByTestId('payment-row')
  await rows.nth(0).getByLabel('金额').fill('20.00')
  await choose(page, pay, '第 2 笔收款方式', '微信')
  await rows.nth(1).getByLabel('金额').fill('54.80')
  await expect(status).toHaveText('金额已配齐，待结账')
  await expect(due).toHaveText('74.80')
  await rows.nth(0).getByRole('button', { name: '删除', exact: true }).click()
  await expect(due).toHaveText('88.00')
  await expect(pay.getByRole('radio', { name: '微信', exact: true })).toHaveAttribute('aria-checked', 'true')
  await expect(status).toHaveText('待结账')

  // 纯微信按原价结账，后端收下。
  await page.unroute('**/api/ops/preview_checkout')
  const checkout = page.waitForResponse(r => r.url().endsWith('/api/ops/checkout_orders'))
  await page.getByRole('button', { name: '微信收 ¥88.00', exact: true }).click()
  const res = await checkout
  expect(res.status()).toBe(200)
  const body = res.request().postDataJSON() as { orders: { payments: { method: string, amount: string }[] }[] }
  expect(body.orders[0]!.payments).toEqual([{ method: 'wechat', amount: '88.00' }])
})

test('有打折计价卡时次卡抵满整单：没有卡余额付款，按原价扣次，结账后端收下', async ({ page }) => {
  const s = await seed()
  await seedValueCard(s.token, { name: `八五折${s.suffix}`, customerId: s.customer.id, staffId: s.staff.id, cardTypeExtra: { discount_percent: '85' } })
  await seedCountCard(s.token, { name: `次卡${s.suffix}`, customerId: s.customer.id, staffId: s.staff.id, itemId: s.item.id })
  const order = await openSeedOrder(s)
  await stubPrint(page)
  await loginCashier(page, order.id)
  await expect(page.getByTestId('cash-expected')).toHaveText('74.80')
  await page.getByRole('button', { name: '次卡扣次', exact: true }).click()
  await page.getByRole('dialog', { name: '次卡扣次', exact: true }).getByRole('button', { name: '使用此卡', exact: true }).click()
  // 次卡抵满后没有卡余额付款，后端按原价扣次：抵扣写原价 88，待收 0，卡余额不再是收款方式。
  await expect(page.getByTestId('count-payments')).toContainText('88.00')
  await expect(page.getByTestId('cash-expected')).toHaveText('0.00')
  await expect(page.getByTestId('card-price-hint')).toHaveText('卡价已全额抵扣，按原价收取')
  const checkout = page.waitForResponse(r => r.url().endsWith('/api/ops/checkout_orders'))
  await page.getByRole('button', { name: /^结账 ¥/ }).click()
  const res = await checkout
  expect(res.status()).toBe(200)
  const body = res.request().postDataJSON() as { orders: { payments: { method: string, amount: string }[] }[] }
  expect(body.orders[0]!.payments).toEqual([expect.objectContaining({ method: 'count', amount: '88.00' })])
})

test('结账没成时原因写在结账按钮上面，换收款方式就收走；Alt 加数字选收款方式', async ({ page }) => {
  const s = await seed()
  const order = await openSeedOrder(s)
  await loginCashier(page, order.id)
  const pay = page.getByTestId('order-pay')
  await expect(page.getByTestId('cash-expected')).toHaveText('88.00')
  const methods = pay.getByRole('radio')
  // 按住 Alt 时按钮上写数字，松开收起。
  await page.keyboard.down('Alt')
  await expect(page.getByTestId('method-key').first()).toHaveText('1')
  await page.keyboard.up('Alt')
  await expect(page.getByTestId('method-key')).toHaveCount(0)
  await page.keyboard.press('Alt+Digit3')
  await expect(methods.nth(2)).toHaveAttribute('aria-checked', 'true')
  await page.keyboard.press('Alt+Digit1')
  await expect(methods.nth(0)).toHaveAttribute('aria-checked', 'true')

  await page.route('**/api/ops/checkout_orders', route => route.fulfill({ status: 409, contentType: 'application/problem+json', body: JSON.stringify({ status: 409, detail: '这张单刚被改过' }) }))
  await pay.getByTestId('checkout').click()
  const failed = pay.getByTestId('checkout-error')
  await expect(failed).toHaveText('结账失败，这张单刚被改过')
  await expect(page.getByText('这张单刚被改过')).toHaveCount(1)
  await page.keyboard.press('Alt+Digit3')
  await expect(failed).toHaveCount(0)
})

test('必填岗位没选员工：能开单，结账按钮不能点并写明原因，选上就能结', async ({ page }) => {
  const s = await seed()
  const order = await openOrder(s.token, { customerId: s.customer.id, items: [{ item_id: s.item.id, staff: [] }] })
  await loginCashier(page, order.id)
  const pay = page.getByTestId('order-pay')
  await pay.getByRole('radio', { name: '现金', exact: true }).click()
  await expect(pay.getByTestId('checkout-unstaffed')).toHaveText(`${s.item.name}未选员工，暂不能结账`)
  await expect(pay.getByTestId('checkout')).toBeDisabled()
  await page.getByTestId('selected-order').getByRole('combobox', { name: `${s.item.name} 岗位1员工` }).click()
  await staffOption(page, s.staff.name).click()
  await expect(pay.getByTestId('checkout-unstaffed')).toHaveCount(0)
  await pay.getByRole('radio', { name: '现金', exact: true }).click()
  await expect(pay.getByTestId('checkout')).toBeEnabled()
})

test('结账进行中不能重复结账或切换挂单', async ({ page }) => {
  const s = await seed()
  const other = await seedServiceItem(s.token, '收银', { suffix: `${Date.now().toString(36)}c` })
  const first = await openSeedOrder(s)
  const second = await openOrder(s.token, { customerId: s.customer.id, itemId: other.item.id, staffId: other.staff.id })
  await stubPrint(page)
  await loginCashier(page, first.id)
  await expect(page.getByTestId('cash-expected')).toHaveText('88.00')
  let checkoutCalls = 0
  const gate = await holdOp(page, 'checkout_orders', {
    match: () => {
      checkoutCalls++
      return true
    }
  })
  await payWith(page)
  await gate.ready
  await expect(page.getByTestId('payment-status')).toHaveText('结账中…')
  await expect(page.getByTestId('checkout')).toBeDisabled()
  await expect(page.locator(`[data-order-id="${first.id}"]`)).toBeDisabled()
  await expect(page.locator(`[data-order-id="${second.id}"]`)).toBeDisabled()
  expect(checkoutCalls).toBe(1)
  gate.release()
  await expect(page.getByTestId('receipt')).toBeVisible()
})

test('项目删除进行中不能结账', async ({ page }) => {
  const { item, order } = await twoItemOrder()
  await loginCashier(page, order.id)
  await expect(page.getByTestId('cash-expected')).toHaveText('176.00')
  const gate = await holdOp(page, 'remove_order_item', { afterFetch: false })
  await page.locator(`[data-order-item="${item.name}"]`).getByRole('button', { name: '移除' }).click()
  await gate.ready
  await expect(page.getByTestId('checkout')).toBeDisabled()
  gate.release()
  await expect(page.getByTestId('cash-expected')).toHaveText('88.00')
  await expect(page.getByLabel('扫码或输入手机号、券码')).toBeFocused()
})

test('去掉点错了可以撤销，按原来的员工和改过的价加回去', async ({ page }) => {
  const { token, item, staff, order } = await twoItemOrder()
  const line = order.items.find(i => i.item_id === item.id)!
  await api(token, 'reprice_order_item', { order_id: order.id, order_item_id: line.id, price: '70.00', reason: '老顾客' })
  await loginCashier(page, order.id)
  await expect(page.getByTestId('cash-expected')).toHaveText('158.00')
  await page.locator(`[data-order-item="${item.name}"]`).getByRole('button', { name: '移除' }).click()
  await expect(page.getByTestId('cash-expected')).toHaveText('88.00')
  await expect(page.locator(`[data-order-item="${item.name}"]`)).toHaveCount(0)

  await page.getByRole('button', { name: '撤销', exact: true }).click()
  const row = page.locator(`[data-order-item="${item.name}"]`)
  await expect(row).toHaveCount(1)
  await expect(page.getByTestId('cash-expected')).toHaveText('158.00')
  await expect(row).toContainText('改价')
  await expect(row.getByRole('combobox', { name: `${item.name} 岗位1员工` })).toContainText(staff.name)
})

test('加项目可以打字搜', async ({ page }) => {
  const { item, other, order } = await twoItemOrder()
  await loginCashier(page, order.id)
  await page.getByRole('button', { name: '加项目' }).click()
  const dialog = page.getByRole('dialog', { name: '加项目' })
  await dialog.getByRole('button', { name: '加项目' }).click()
  // 两个项目名一个是另一个加个 b：搜长的只剩它一个。
  await page.getByPlaceholder('项目名').fill(other.item.name)
  await expect(page.getByRole('option')).toHaveCount(1)
  await expect(page.getByRole('option')).toContainText(other.item.name)
  await page.getByPlaceholder('项目名').fill(item.name)
  await expect(page.getByRole('option')).toHaveCount(2)
})

test('去掉还没回来就切到别的单，回来后不动新单的试算和收款方式', async ({ page }) => {
  const { item, order } = await twoItemOrder()
  const other = await seed()
  const next = await openSeedOrder(other)
  await loginCashier(page, order.id)
  await expect(page.getByTestId('cash-expected')).toHaveText('176.00')
  const gate = await holdOp(page, 'remove_order_item', { afterFetch: false })
  const removing = page.waitForResponse(r => r.url().endsWith('/api/ops/remove_order_item'))
  await page.locator(`[data-order-item="${item.name}"]`).getByRole('button', { name: '移除' }).click()

  await page.locator(`[data-order-id="${next.id}"]`).click()
  await expect(page.getByTestId('cash-expected')).toHaveText('88.00')
  const pay = page.getByTestId('sale-payments')
  await pay.getByRole('radio', { name: '微信', exact: true }).click()
  let previews = 0
  page.on('request', (r) => {
    if (r.url().endsWith('/api/ops/preview_checkout')) previews++
  })
  const listed = page.waitForResponse(r => r.url().endsWith('/api/ops/list_open_orders'))
  gate.release()
  await removing
  await listed
  await expect(page.locator(`[data-order-id="${order.id}"]`)).toContainText('¥88')
  await expect(pay.getByRole('radio', { name: '微信', exact: true })).toHaveAttribute('aria-checked', 'true')
  await expect(page.getByTestId('cash-expected')).toHaveText('88.00')
  expect(previews).toBe(0)
})

test('项目写成功后先清空旧试算', async ({ page }) => {
  const { item, order } = await twoItemOrder()
  await loginCashier(page, order.id)
  await expect(page.getByTestId('cash-expected')).toHaveText('176.00')
  await page.route('**/api/ops/get_order', async (route) => {
    await route.fulfill({ status: 503, contentType: 'application/problem+json', body: JSON.stringify({ detail: '刷新失败' }) })
  })
  await page.locator(`[data-order-item="${item.name}"]`).getByRole('button', { name: '移除' }).click()
  await expect(page.getByText('刷新失败').first()).toBeVisible()
  await expect(page.getByTestId('cash-expected')).toHaveCount(0)
})

test('同名同项目的团购券：当场关联和事后补关联都只认手选的那张单', async ({ page }) => {
  const s = await seed()
  const { token, suffix, staff, item, customer, phone: number } = s
  const front = await hire('前台')
  const otherNumber = `138${number.slice(3, 7)}${(Number(number[7]) + 1) % 10}${number.slice(-3)}`
  const other = await createCustomer(token, customer.name, { phone: otherNumber })
  const deal = await api<{ id: string, name: string }>(token, 'create_groupbuy_deal', {
    platform: 'meituan', name: `选单券${suffix}`, purchase_price: '59.00', item_id: item.id
  })
  const open = (customerId: string) => openSeedOrder<{ id: string, opened_at: string }>(s, { customerId })
  const first = await open(customer.id)
  const target = await open(customer.id)
  // 刚好跨整分时补一张，让同一位顾客总有两张看起来完全一样的单。
  const twin = first.opened_at.slice(0, 16) === target.opened_at.slice(0, 16) ? first : await open(customer.id)
  const later = await open(other.id)
  await loginAs(page, front, '/cashier')
  const panel = page.getByTestId('coupon-panel')
  const redeem = async (code: string) => {
    await scanEnter(page, code)
    const redeemed = page.waitForResponse(r => r.url().endsWith('/api/ops/redeem_coupon'))
    await panel.getByRole('button', { name: '核销', exact: true }).click()
    const row = await (await redeemed).json()
    expect(row.coupon_code).toBe(code)
    return row.id
  }
  const links: { order_id: string, redemption_id: string, deal_id: string }[] = []
  page.on('request', (request) => {
    if (request.url().endsWith('/api/ops/link_coupon_order')) links.push(request.postDataJSON())
  })
  const inlineID = await redeem(`now-${suffix}`)
  await pickDeal(page, deal.name)
  const select = panel.getByRole('combobox', { name: '关联挂单' })
  const submit = panel.getByRole('button', { name: '关联挂单', exact: true })
  await expect(submit).toBeDisabled()
  await select.click()
  const options = page.getByRole('option').filter({ hasText: customer.name })
  const chosen = options.filter({ hasText: target.id.slice(0, 8) })
  await expect(options.filter({ hasText: twin.id.slice(0, 8) })).toHaveCount(1)
  for (const text of [`尾号 ${number.slice(-4)}`, item.name, staff.name, '开单', '应收 ¥88']) await expect(chosen).toContainText(text)
  await expect(chosen).not.toContainText(number)
  await chosen.press('Enter')
  await expect(select).toContainText(`单号 ${target.id.slice(0, 8)}`)
  expect(links).toHaveLength(0)

  // 真实写入测试库，只拦住返回。等待时不能把选择换成别的单，收到结果后打开提交的单。
  const gate = await holdOp(page, 'link_coupon_order', { times: 1 })
  try {
    await submit.click()
    await expect(select).toBeDisabled()
    await expect(panel.getByTestId('coupon-deal')).toBeDisabled()
  } finally {
    gate.release()
  }
  await expect(page.locator(`[data-order-id="${target.id}"]`)).toHaveAttribute('aria-current', 'true')
  await expect(page.getByTestId('order-groupbuy')).toContainText(deal.name)
  const code = `later-${suffix}`
  const laterID = await redeem(code)
  await panel.getByRole('button', { name: '暂不开单' }).click()
  await backToOverview(page)
  const row = page.getByTestId('unlinked-coupons').locator('div').filter({ hasText: code }).last()
  await row.getByRole('button', { name: '关联挂单' }).click()
  const dialog = page.getByRole('dialog', { name: '关联团购券到挂单' })
  await pickDeal(page, deal.name, '关联团购商品')
  const deferredSelect = dialog.getByRole('combobox', { name: '关联到挂单' })
  const save = dialog.getByRole('button', { name: '关联', exact: true })
  await expect(save).toBeDisabled()
  await deferredSelect.click()
  const tail = `尾号 ${otherNumber.slice(-4)}`
  await options.filter({ hasText: tail }).click()
  await expect(deferredSelect).toContainText(tail)
  await expect(deferredSelect).not.toContainText(otherNumber)
  expect(links).toHaveLength(1)
  await save.click()
  await expect(dialog).not.toBeVisible()
  expect(links).toEqual([
    { order_id: target.id, redemption_id: inlineID, deal_id: deal.id },
    { order_id: later.id, redemption_id: laterID, deal_id: deal.id }
  ])
  const groupbuy = async (id: string) => (await api<{ groupbuy: { redemption_id: string }[] }>(token, 'get_order', { id })).groupbuy.map(row => row.redemption_id)
  expect(await groupbuy(twin.id)).toEqual([])
  expect(await groupbuy(target.id)).toEqual([inlineID])
  expect(await groupbuy(later.id)).toEqual([laterID])
})

test('暂不开单、直接换券和原挂单已结都不保留旧的关联选择', async ({ page }) => {
  const s = await seed()
  const { token, suffix, item, customer, phone: number } = s
  await api(token, 'create_groupbuy_deal', {
    platform: 'meituan', name: `重置券${suffix}`, purchase_price: '59.00', item_id: item.id
  })
  const order = await openSeedOrder(s)
  const linkRequests: string[] = []
  page.on('request', (r) => {
    if (r.url().endsWith('/api/ops/link_coupon_order')) linkRequests.push(r.url())
  })
  await loginCashier(page)
  const scan = await scanEnter(page, `reset-${suffix}-1`)
  await page.getByRole('button', { name: '核销', exact: true }).click()
  await pickDeal(page, `重置券${suffix}`)
  const orderSelect = page.getByRole('combobox', { name: '关联挂单' })
  await choose(page, page, '关联挂单', new RegExp(customer.name))
  await page.getByRole('button', { name: '暂不开单', exact: true }).click()
  await expect(scan).toBeFocused()
  await scanEnter(page, `reset-${suffix}-2`)
  await page.getByRole('button', { name: '核销', exact: true }).click()
  // 商品选上了，只差挂单：上一张券选的挂单没留下，「关联挂单」还点不了。
  await pickDeal(page, `重置券${suffix}`)
  const submit = page.getByTestId('coupon-panel').getByRole('button', { name: '关联挂单', exact: true })
  await expect(submit).toBeDisabled()
  // 不点「暂不开单」就直接扫码换券，也要重新选择。仅改输入框文字则保留原券。
  const pickOrder = async () => {
    await choose(page, page, '关联挂单', new RegExp(customer.name))
    await expect(submit).toBeEnabled()
  }
  await pickOrder()
  await scan.fill(`reset-${suffix}-3`)
  await expect(orderSelect).toContainText(customer.name)
  await scan.press('Enter')
  await page.getByRole('button', { name: '核销', exact: true }).click()
  await pickDeal(page, `重置券${suffix}`)
  await expect(orderSelect).toHaveText('选择挂单')
  await expect(submit).toBeDisabled()

  // 同事结掉原单，查人重读列表后不露出完整 ID，不自动换单，也不允许提交。
  await pickOrder()
  await checkoutOrder(token, order.id, cash('88.00'))
  const refreshed = page.waitForResponse(r => r.url().endsWith('/api/ops/list_open_orders'))
  await scanEnter(page, number)
  await refreshed
  await expect(orderSelect).toHaveText('选择挂单')
  await expect(submit).toBeDisabled()
  expect(linkRequests).toHaveLength(0)
})

test('券码扫描丢弃未完成的手机号搜索', async ({ page }) => {
  const { phone: phoneNumber, suffix } = await seed()
  await loginCashier(page)
  const requests = trackRequests(page)
  const blocked = deferred()
  const pending = deferred()
  let searchCalls = 0
  await page.route('**/api/ops/search_customers', async (route) => {
    searchCalls++
    const response = await route.fetch()
    pending.resolve()
    await blocked.promise
    await route.fulfill({ response })
  })
  const scan = await scanEnter(page, phoneNumber)
  await pending.promise
  const code = `scan-${suffix}`
  await scan.fill(code)
  await expect(scan).toHaveValue(code)
  await scan.press('Enter')
  await expect(page.getByTestId('coupon-panel')).toBeVisible()
  blocked.resolve()
  await requests.idle()
  await expect(page.getByTestId('customer-matches')).toHaveCount(0)
  await expect(page.getByTestId('picked-customer')).toHaveCount(0)
  // 券码也顺带按名字找一次人（找不到），手机号那次的迟到结果被丢掉。
  expect(searchCalls).toBe(2)
})

test('扫码框改了字，还没核销的旧券结果和找到的顾客跟着清掉；核销过的券留着接着处理', async ({ page }) => {
  const { token, suffix, item, customer } = await seed()
  await api(token, 'create_groupbuy_deal', {
    platform: 'meituan', name: `残留券${suffix}`, purchase_price: '59.00', item_id: item.id
  })
  // 同名的第二位：按名字找出两位，要点选。
  await createCustomer(token, customer.name, { phone: uniquePhone() })
  await loginCashier(page)
  const panel = page.getByTestId('coupon-panel')
  const scan = await scanEnter(page, `stale-${suffix}-1`)
  await expect(panel).toContainText(`券码 stale-${suffix}-1`)
  await expect(panel.getByRole('button', { name: '核销', exact: true })).toBeVisible()

  // 改成另一张券、还没按回车：上一张的验券结果和「核销」不能留着，免得点下去核掉旧券（外部审查报的问题）。
  await scan.fill(`stale-${suffix}-2`)
  await expect(panel).toHaveCount(0)
  await expect(page.getByTestId('scan-kind')).toHaveCount(0)
  await scan.press('Enter')
  await expect(panel).toContainText(`券码 stale-${suffix}-2`)

  // 换成名字：券面板清掉，回车只找人、不验券；同名两位不替店员选。
  await scan.fill(customer.name)
  await expect(panel).toHaveCount(0)
  await scan.press('Enter')
  await expect(page.getByTestId('scan-kind')).toHaveCount(0)
  await expect(page.getByTestId('customer-matches').getByRole('button')).toHaveCount(2)
  await expect(page.getByTestId('picked-customer')).toHaveCount(0)
  await expect(panel).toHaveCount(0)
  // 再改字：上一次找到的顾客也清掉。
  await scan.fill(`stale-${suffix}-3`)
  await expect(page.getByTestId('customer-matches')).toHaveCount(0)

  // 已经核销、还没开单的券：改字不清，等店员选立即开单或暂不开单。
  await scan.press('Enter')
  await panel.getByRole('button', { name: '核销', exact: true }).click()
  await expect(panel.getByRole('button', { name: '立即开单', exact: true })).toBeVisible()
  await scan.fill(`stale-${suffix}-4`)
  await expect(panel.getByRole('button', { name: '立即开单', exact: true })).toBeVisible()
  await expect(panel).toContainText(`券码 stale-${suffix}-3`)
})

test('同名顾客分开选单：空回车不另开，返回原单保留分开付，继续此单按 ID 走', async ({ page }) => {
  const s = await seed()
  const { token, customer, item, phone: number } = s
  const front = await hire('前台')
  const other = await seedServiceItem(token, '收银', { price: '268.00' })
  const secondNumber = uniquePhone()
  const second = await createCustomer(token, customer.name, { phone: secondNumber })
  const open = (customerId: string, service = item, stylist = s.staff) => openOrder<{ id: string, items: { id: string }[] }>(token, {
    customerId, itemId: service.id, staffId: stylist.id
  })
  const first = await open(customer.id)
  const old = await open(second.id)
  const writes: string[] = []
  page.on('request', (request) => {
    const op = request.url().split('/').pop()!
    if (['open_order', 'merge_orders', 'checkout_orders'].includes(op)) writes.push(op)
  })
  await loginAs(page, front, '/cashier')
  const row = (id: string) => page.locator(`[data-order-id="${id}"]`)
  await expect(row(first.id)).toContainText(`尾号 ${number.slice(-4)}`)
  await expect(row(old.id)).toContainText(`尾号 ${secondNumber.slice(-4)}`)
  await row(old.id).click()
  await page.getByRole('button', { name: '拆分支付' }).click()
  const amounts = page.getByLabel('金额', { exact: true })
  await amounts.first().fill('42.00')
  await amounts.last().fill('46.00')

  // 另一台刚开了第二张：点名时要重读，而不是用进入收银页时的快照。
  const dye = await open(customer.id, other.item, other.staff)
  const picked = page.getByTestId('picked-customer')
  const choice = (id: string) => picked.locator(`[data-resume-order="${id}"]`)
  const scan = await scanEnter(page, customer.name)
  const matches = page.getByTestId('customer-matches')
  await expect(matches.getByRole('button')).toHaveCount(2)
  await expect(page.getByTestId('checkout')).toBeHidden()
  await matches.getByRole('button', { name: new RegExp(number) }).click()
  await expect(picked).toContainText(`尾号 ${number.slice(-4)}`)
  await expect(picked.locator('[data-resume-order]')).toHaveCount(2)
  await expect(choice(first.id)).toContainText(item.name)
  await expect(choice(dye.id)).toContainText(other.item.name)
  await expect(choice(dye.id)).toContainText(other.staff.name)
  await expect(choice(dye.id)).toContainText('¥268')
  await expect(choice(dye.id)).toContainText(/\d\d:\d\d 开单/)
  await expect(choice(old.id)).toHaveCount(0)
  await expect(page.getByTestId('order-receipt')).toBeHidden()
  await scan.press('Enter')
  await expect(picked.locator('[data-resume-order]').first()).toBeFocused()
  await expect(page.getByRole('dialog', { name: '开单', exact: true })).toHaveCount(0)
  await picked.getByRole('button', { name: '新开订单' }).click()
  await expect(page.getByRole('dialog', { name: '开单' })).toContainText(number)
  await page.keyboard.press('Escape')
  await picked.getByRole('button', { name: `返回原单，尾号 ${secondNumber.slice(-4)}` }).click()
  await expect(page.getByTestId('checkout')).toBeVisible()
  await expect(amounts.first()).toHaveValue('42.00')
  await expect(amounts.last()).toHaveValue('46.00')

  await scanEnter(page, secondNumber)
  await choice(old.id).click()
  await expect(page.getByTestId('checkout')).toBeVisible()
  await expect(amounts.last()).toHaveValue('46.00')

  // 查人时同事改了原单：右边的试算、左边的挂单都得跟着改，不能一边 70 一边 88。
  await scanEnter(page, number)
  await expect(choice(dye.id)).toBeVisible()
  await api(token, 'reprice_order_item', { order_id: old.id, order_item_id: old.items[0]!.id, price: '70.00', reason: '老顾客' })
  await picked.getByRole('button', { name: /返回原单/ }).click()
  await expect(page.getByTestId('cash-expected')).toHaveText('70.00')
  await expect(row(old.id)).toContainText('¥70')

  await scanEnter(page, number)
  await choice(dye.id).click()
  await expect(row(dye.id)).toHaveAttribute('aria-current', 'true')
  await expect(page.getByTestId('cash-expected')).toHaveText('268.00')
  await expect(page.getByTestId('order-receipt').getByRole('heading')).toBeFocused()
  await expect(page.getByTestId('order-receipt')).toContainText(number)

  // 查人途中同事结了手上这单。返回第一次断网，不能放出旧小票；重试确认已结，不再收一次。
  await scanEnter(page, number)
  await expect(choice(dye.id)).toBeVisible()
  await checkoutOrder(token, dye.id, cash('268.00'))
  await abortOnce(page, 'get_order')
  await picked.getByRole('button', { name: /返回原单/ }).click()
  await expect(page.getByText('没能确认原单，请重试', { exact: true })).toBeVisible()
  await expect(page.getByTestId('checkout')).toBeHidden()
  await choice(dye.id).click()
  await expect(page.getByText('本单已结账', { exact: true })).toBeVisible()
  await expect(page.getByTestId('order-receipt')).toBeHidden()
  await expect(scan).toBeFocused()
  await expect(row(dye.id)).toHaveCount(0)
  await expect(page.getByTestId('receipt')).toHaveCount(0)
  expect(writes).toEqual([])
})

test('查人时挂单尚未读完或断网，空回车不弹开单；重试后发型师只能看本人权限内的资料', async ({ page }) => {
  const s = await seed()
  const { customer, item, staff, phone: number } = s
  const order = await openSeedOrder(s)
  await loginAs(page, staff, '/cashier')
  await expect(page.locator(`[data-order-id="${order.id}"]`)).toBeVisible()
  const gate = await holdOp(page, 'list_open_orders', { times: 1, abort: true })
  const picked = page.getByTestId('picked-customer')
  const scan = await scanEnter(page, number)
  await expect(picked).toContainText(customer.name)
  await scan.press('Enter')
  await expect(page.getByRole('dialog', { name: '开单', exact: true })).toHaveCount(0)
  await expect(picked.getByRole('button', { name: /开单/ })).toHaveCount(0)
  gate.release()
  await expect(picked.getByRole('alert')).toContainText('挂单加载失败')
  await scan.press('Enter')
  await expect(page.getByRole('dialog', { name: '开单', exact: true })).toHaveCount(0)
  await picked.getByRole('button', { name: '重试' }).click()
  const choice = picked.locator(`[data-resume-order="${order.id}"]`)
  await expect(choice).toContainText(item.name)
  await expect(picked).toContainText(`尾号 ${number.slice(-4)}`)
  await expect(picked).not.toContainText(number)
  await scan.fill('另一位')
  await expect(picked).toHaveCount(0)
  await scanEnter(page, number)
  await choice.click()
  await expect(page.getByTestId('order-receipt')).toContainText(`${number.slice(0, 3)}****${number.slice(-4)}`)
  await expect(page.getByTestId('checkout')).toHaveCount(0)
})

test('收银框按输入认人：名字、尾号、手机号只找顾客不验券；没建档的号当场建档开单；其余当券码验', async ({ page }) => {
  const { customer, phone: phoneNumber } = await seed()
  await loginCashier(page)
  let verifyCalls = 0
  page.on('request', (request) => {
    if (request.url().endsWith('/api/ops/verify_coupon')) verifyCalls++
  })
  const found = page.getByTestId('picked-customer').or(page.getByTestId('customer-matches'))

  // 名字、尾号、手机号都是认人（设计审查 P0-1）：不再当券码去验。
  await scanEnter(page, customer.name)
  await expect(page.getByTestId('picked-customer')).toContainText(customer.name)
  // 等这一次的搜索回来再看，免得靠上一步选中的顾客蒙混过关。
  const search = () => page.waitForResponse(r => r.url().endsWith('/api/ops/search_customers'))
  let searched = search()
  await scanEnter(page, phoneNumber.slice(-4))
  await searched
  await expect(found).toContainText(customer.name)
  searched = search()
  await scanEnter(page, phoneNumber)
  await searched
  await expect(page.getByTestId('picked-customer')).toContainText(customer.name)
  expect(verifyCalls).toBe(0)

  // 没建档的手机号：给「用这个号新建顾客」，不验券；建档并开单直接为这位开单。
  const newcomer = uniquePhone()
  await scanEnter(page, newcomer)
  const create = page.getByTestId('customer-new-phone')
  await expect(create).toBeVisible()
  expect(verifyCalls).toBe(0)
  await create.getByRole('button', { name: '用该号码新建顾客' }).click()
  const form = page.getByRole('dialog', { name: '新顾客' })
  await expect(form.getByLabel('手机号')).toHaveValue(newcomer)
  const newName = `新客${uniqueSuffix()}`.slice(0, 12)
  await form.getByLabel('称呼').fill(newName)
  await form.getByRole('button', { name: '建档并开单' }).click()
  await expect(page.getByRole('dialog', { name: '开单' }).getByTestId('open-order-customer')).toContainText(newName)
  await page.keyboard.press('Escape')

  // 别的（这里是 10 位数字）当券码验。
  await scanEnter(page, String(Date.now()).slice(-10))
  await expect(page.getByTestId('coupon-panel')).toBeVisible()
  expect(verifyCalls).toBe(1)
})

test('开单弹窗里识别顾客：搜不到当场建档，搜到就换上这位，开出来的单记在这位名下', async ({ page }) => {
  const { token, suffix, staff, item, customer } = await seed()
  await loginOwner(page, '/cashier?open=walkin')
  const dialog = page.getByRole('dialog', { name: '开单' })
  const who = dialog.getByTestId('open-order-customer')
  await expect(who).toContainText('未识别顾客')

  // 「来了一位」先问是谁：找顾客的输入框直接露着，光标就在里面。
  const finder = dialog.getByLabel('识别顾客')
  await expect(finder).toBeFocused()
  // 不认也能开单：没认出人时搜索框一直在，没有收起它的按钮。
  const collapse = dialog.getByRole('button', { name: '收起', exact: true })
  await expect(collapse).toHaveCount(0)
  const newcomer = uniquePhone()
  await finder.fill(newcomer)
  await finder.press('Enter')
  await dialog.getByTestId('customer-picker-create').click()
  const form = page.getByRole('dialog', { name: '新顾客' })
  await expect(form.getByLabel('手机号')).toHaveValue(newcomer)
  const newName = `弹窗客${suffix}`.slice(0, 12)
  await form.getByLabel('称呼').fill(newName)
  await form.getByRole('button', { name: '建档', exact: true }).click()
  await expect(form).toBeHidden()
  await expect(who).toContainText(newName)

  // 认错了换人：不想换可以收起，还能再打开；搜名字，点列出来的那位换上。
  await dialog.getByTestId('open-order-find-customer').click()
  await collapse.click()
  await expect(finder).toHaveCount(0)
  await expect(who).toContainText(newName)
  await dialog.getByTestId('open-order-find-customer').click()
  // 不按回车也会列出来，但不替人选，点了才换。
  await finder.fill(customer.name)
  const found = dialog.locator('[data-customer-results]').getByRole('button', { name: new RegExp(customer.name) })
  await expect(found).toBeVisible()
  await expect(who).toContainText(newName)
  await found.click()
  await expect(who).toContainText(customer.name)

  await chooseItem(page, item.name, staff.name)
  await dialog.getByRole('button', { name: '开单', exact: true }).click()
  await expect(dialog).toBeHidden()
  const open = await api<{ items: { customer_id: string | null, items: { item_id: string }[] }[] }>(token, 'list_open_orders', {})
  expect(open.items.some(o => o.customer_id === customer.id && o.items.some(i => i.item_id === item.id))).toBe(true)
})

test('前台开单派人：做这个岗位的人按轮牌顺序排在前面，名字后写此刻状态，其他人放在后面', async ({ page }) => {
  const { token, position, staff: other, item } = await seed()
  const fit = await hire('发型师')
  await api(token, 'update_staff', { staff_id: fit.id, name: fit.name, number: fit.name.slice('发型师'.length), position_id: position.id })
  const queue = await api<{ id: string }>(token, 'create_rotation_queue', { name: `派人牌${uniqueSuffix()}`.slice(0, 20) })
  await api(token, 'set_queue_members', { queue_id: queue.id, staff_ids: [fit.id] })
  await api(token, 'join_rotation', { queue_id: queue.id, staff_id: fit.id })

  await loginRole(page, '前台', '/cashier?open=walkin')
  const dialog = page.getByRole('dialog', { name: '开单' })
  await pickItem(dialog, item.name)
  await dialog.getByRole('combobox', { name: '项目1岗位1员工' }).click()
  const options = page.getByRole('option')
  await expect(options.first()).toContainText(fit.name)
  await expect(options.first().getByTestId('staff-status')).toHaveText('轮到')
  await expect(page.getByRole('listbox').getByText('其他人', { exact: true })).toBeVisible()
  await expect(staffOption(page, other.name)).toBeVisible()
  await staffOption(page, fit.name).click()
  await expect(dialog.getByRole('combobox', { name: '项目1岗位1员工' })).toContainText(fit.name)
})

test('发型师能开单加项，看不到结账和团购券，也没有 403 或错误提示', async ({ page }) => {
  const s = await seed()
  const order = await openSeedOrder(s)
  const paid = await openAndCheckout(s)
  const forbidden: string[] = []
  page.on('response', (response) => {
    if (response.url().includes('/api/ops/') && response.status() === 403) forbidden.push(response.url())
  })
  await loginAs(page, s.staff, '/cashier')
  await page.locator(`[data-order-id="${order.id}"]`).click()
  const itemRows = page.locator(`[data-order-item="${s.item.name}"]`)
  await expect(itemRows).toHaveCount(1)
  await expect(page.getByTestId('order-receipt')).toContainText('应收 ¥88.00，未结账')
  await expect(page.getByTestId('order-receipt')).not.toContainText('实收')
  await expect(page.getByText('结账', { exact: true })).toHaveCount(0)
  await expect(page.getByTestId('unlinked-coupons')).toBeHidden()
  await expect(page.getByTestId('coupon-panel')).toHaveCount(0)
  await backToOverview(page)
  await showSettled(page)
  const paidRow = page.locator(`[data-settled-order="${paid.id}"]`)
  await expect(paidRow).toBeVisible()
  await openRow(paidRow)
  await expect(paidRow.getByRole('button', { name: /^撤单/ })).toHaveCount(0)

  await page.locator(`[data-order-id="${order.id}"]`).click()
  await page.getByRole('button', { name: '加项目' }).click()
  const dialog = page.getByRole('dialog', { name: '加项目' })
  await dialog.getByRole('button', { name: '加项目' }).click()
  await page.getByRole('option', { name: new RegExp(s.item.name) }).click()
  await choose(page, dialog, '加项目岗位1员工', s.staff.name)
  await dialog.getByRole('button', { name: '添加', exact: true }).click()
  await expect(dialog).not.toBeVisible()
  await expect(itemRows).toHaveCount(2)

  expect(forbidden).toEqual([])
  await expect(page.locator('[data-slot="title"]')).toHaveCount(0)
})

test('发型师点开旧挂单时前台已结账：刷新列表，不再显示未结账', async ({ page }) => {
  const s = await seed()
  const closed = await openSeedOrder(s)
  const other = await openSeedOrder(s)
  await loginAs(page, s.staff, '/cashier')
  const row = page.locator(`[data-order-id="${closed.id}"]`)
  await expect(row).toBeVisible()
  await checkoutOrder(s.token, closed.id, cash('88.00'))
  await row.click()
  await expect(page.getByText('本单已结账', { exact: true })).toBeVisible()
  await expect(row).toHaveCount(0)
  await expect(page.getByTestId('order-receipt')).toBeHidden()
  await expect(page.getByTestId('receipt')).toHaveCount(0)
  await showSettled(page)
  await expect(page.locator(`[data-settled-order="${closed.id}"]`)).toBeVisible()
  await page.locator(`[data-order-id="${other.id}"]`).click()
  await expect(page.getByTestId('order-receipt')).toContainText('应收 ¥88.00，未结账')
})

test('发型师打开别人的单，看不到去掉和换员工', async ({ page }) => {
  const s = await seed()
  const other = await hire('发型师')
  const mine = await openSeedOrder(s)
  const theirs = await api<{ id: string }>(s.token, 'open_order', {
    gender: 'male', designated: false, items: [{ item_id: s.item.id, staff: [{ slot: 1, staff_id: other.id }] }]
  })
  const forbidden: string[] = []
  page.on('response', (response) => {
    if (response.url().includes('/api/ops/') && response.status() === 403) forbidden.push(response.url())
  })
  await loginAs(page, s.staff, '/cashier')
  const itemRow = page.locator(`[data-order-item="${s.item.name}"]`)

  await page.locator(`[data-order-id="${theirs.id}"]`).click()
  await expect(itemRow).toHaveCount(1)
  await expect(itemRow.getByRole('button', { name: '移除' })).toHaveCount(0)
  await expect(itemRow.getByRole('combobox')).toHaveCount(0)
  await expect(itemRow).toContainText(other.name)

  await page.locator(`[data-order-id="${mine.id}"]`).click()
  await expect(itemRow.getByRole('button', { name: '移除' })).toBeVisible()
  await expect(itemRow.getByRole('combobox')).toHaveCount(1)
  expect(forbidden).toEqual([])
})

test('同一顾客的两张同日挂单合并成一张', async ({ page }) => {
  const s = await seed()
  const first = await openSeedOrder(s)
  const second = await openSeedOrder(s)
  const other = await createCustomer(s.token, `合并别人${Date.now().toString(36)}`, { phone: uniquePhone() })
  const otherOrder = await openSeedOrder(s, { customerId: other.id })
  const today = await getBusinessDate(s.token)
  const backfill = await openSeedOrder(s, { paper_date: addDays(today, -1) })
  await loginCashier(page, first.id)
  const hint = page.getByTestId('merge-hint')
  await expect(hint).toContainText('另有 1 张同日挂单 ¥88，可合并结账')
  await hint.getByRole('button', { name: '合并到本单' }).click()
  await expect(page.locator(`[data-order-id="${second.id}"]`)).toHaveCount(0)
  await expect(hint).toHaveCount(0)
  await expect(page.locator(`[data-order-id="${first.id}"]`)).toContainText('¥176')
  await expect(page.locator(`[data-order-item="${s.item.name}"]`)).toHaveCount(2)
  await expect(page.locator(`[data-order-id="${otherOrder.id}"]`)).toHaveCount(1)
  await expect(page.locator(`[data-order-id="${backfill.id}"]`)).toHaveCount(1)
  // 每月 1 日的「昨天」是上月，不能留下补录挂单阻塞后续工资锁月用例。
  await checkoutOrder(s.token, backfill.id, cash('88.00'))
})

test('未识别顾客没有挂账；挂账结账后在顾客详情收还款', async ({ page }) => {
  const s = await seed()
  const walkin = await api<{ id: string }>(s.token, 'open_order', {
    gender: 'male', designated: false, items: [{ item_id: s.item.id, staff: [{ slot: 1, staff_id: s.staff.id }] }]
  })
  const order = await openSeedOrder(s)
  await stubPrint(page)
  await loginCashier(page, walkin.id)
  const method = page.getByTestId('sale-payments').getByRole('radiogroup', { name: '方式' })

  await expect(page.getByTestId('cash-expected')).toHaveText('88.00')
  // 收款方式平铺成一排，一点就选；一开始一个都没选，Tab 先落在第一个。
  await expect(method.getByRole('radio', { checked: true })).toHaveCount(0)
  await expect(method.getByRole('radio', { name: '挂账', exact: true })).toHaveCount(0)
  await method.getByRole('radio', { name: '现金', exact: true }).click()
  // 方向键在方式间移动并选中。
  await method.getByRole('radio', { name: '现金', exact: true }).focus()
  await page.keyboard.press('ArrowRight')
  await expect(method.getByRole('radio', { name: '银联', exact: true })).toHaveAttribute('aria-checked', 'true')
  await expect(method.getByRole('radio', { name: '银联', exact: true })).toBeFocused()

  await page.locator(`[data-order-id="${order.id}"]`).click()
  await expect(page.getByTestId('cash-expected')).toHaveText('88.00')
  await method.getByRole('radio', { name: '挂账', exact: true }).click()
  await expect(method.getByRole('radio', { name: '挂账', exact: true })).toHaveAttribute('aria-checked', 'true')
  await page.getByRole('button', { name: '挂账 ¥88.00', exact: true }).click()
  await expect(page.locator(`[data-order-id="${order.id}"]`)).toHaveCount(0)

  await page.goto(`/customers/${s.customer.id}`)
  const debts = page.getByTestId('debts')
  await expect(debts).toContainText('未还 ¥88.00')
  await debts.getByRole('button', { name: '收还款' }).click()
  const dialog = page.getByRole('dialog', { name: '收还款' })
  await dialog.getByLabel('还款金额').fill('50.00')
  const methods = dialog.getByRole('radiogroup', { name: '收款方式' })
  await expect(methods.getByRole('radio', { name: '现金', exact: true })).toHaveAttribute('aria-checked', 'true')
  await methods.getByRole('radio', { name: '微信', exact: true }).click()
  await dialog.getByRole('button', { name: '收款', exact: true }).click()
  await expect(dialog).toHaveCount(0)
  await expectTexts(debts, '未还 ¥38.00', '还 ¥50.00，微信')

  // 已还了一部分，原单仍应写结账时挂的 88，不拿未还余额替代，也不当成已收款。
  await page.goto('/orders')
  const row = page.locator(`[data-settled-order="${order.id}"]`)
  await openRow(row)
  await row.getByRole('button', { name: /^收款记录/ }).click()
  const collections = page.getByRole('dialog', { name: '收款记录' })
  await expect(collections).toContainText('结账金额 ¥88.00，结账时挂账 ¥88.00')
  await expect(collections).not.toContainText('实收')
  await expect(collections.getByTestId('empty-state')).toHaveText('本单无现金或银联收款记录')
})

test('收款平时只露付款方式，点「分开付」才填各自金额', async ({ page }) => {
  const s = await seed()
  const order = await openSeedOrder(s)
  await stubPrint(page)
  await loginCashier(page, order.id)
  await expect(page.getByTestId('cash-expected')).toHaveText('88.00')
  const pay = page.getByTestId('sale-payments')
  await expect(pay.getByLabel('金额')).toHaveCount(0)
  const rows = pay.getByTestId('payment-row')

  // 还没点方式就分开付：两笔都等前台选，不替他填现金；删到剩一行就回到没点过的样子。
  await pay.getByRole('button', { name: '拆分支付', exact: true }).click()
  await expect(rows).toHaveCount(2)
  await expect(rows.getByRole('combobox')).toHaveText(['选择方式', '选择方式'])
  // 一笔一行：左边方式、右边金额，不折行。
  const [method, amount] = await Promise.all([rows.nth(0).getByRole('combobox').boundingBox(), rows.nth(0).getByLabel('金额').boundingBox()])
  expect(Math.abs(method!.y - amount!.y)).toBeLessThan(4)
  expect(amount!.x).toBeGreaterThan(method!.x + method!.width)
  await expect(page.getByTestId('payment-status')).toHaveText('第 1 笔请选择收款方式')
  await rows.nth(1).getByRole('button', { name: '删除', exact: true }).click()
  await expect(page.getByTestId('checkout')).toHaveText('请选择收款方式')

  // 点了现金再点「分开付」：新行换一种方式，88 + 0 虽然合计相符，仍不能结账。
  let checkoutCalls = 0
  page.on('request', (request) => {
    if (request.url().endsWith('/api/ops/checkout_orders')) checkoutCalls++
  })
  await pay.getByRole('radio', { name: '现金', exact: true }).click()
  await pay.getByRole('button', { name: '拆分支付', exact: true }).click()
  await expect(rows).toHaveCount(2)
  await expect(rows.nth(1).getByLabel('金额')).toHaveValue('0.00')
  await expect(page.getByTestId('payment-status')).toHaveText('请填写第 2 笔金额，或删除该行')
  await expect(page.getByTestId('checkout')).toBeDisabled()
  expect(checkoutCalls).toBe(0)
  await expect(rows.nth(0).getByRole('combobox')).toHaveText('现金')
  await expect(rows.nth(1).getByRole('combobox')).not.toHaveText('现金')
  await rows.nth(1).getByRole('button', { name: '删除', exact: true }).click()
  await expect(pay.getByLabel('金额')).toHaveCount(0)

  await pay.getByRole('radio', { name: '微信', exact: true }).click()
  await expect(page.getByTestId('payment-status')).toHaveText('待结账')

  // 分开付后删到只剩一行：收回一排，按剩下的方式收全额。
  await pay.getByRole('button', { name: '拆分支付', exact: true }).click()
  await expect(rows).toHaveCount(2)
  await rows.nth(1).getByRole('button', { name: '删除', exact: true }).click()
  await expect(pay.getByLabel('金额')).toHaveCount(0)
  await expect(pay.getByRole('radio', { name: '微信', exact: true })).toHaveAttribute('aria-checked', 'true')
  await expect(page.getByTestId('payment-status')).toHaveText('待结账')

  await pay.getByRole('button', { name: '拆分支付', exact: true }).click()
  await expect(rows).toHaveCount(2)
  await expect(rows.nth(0).getByRole('combobox')).toHaveText('微信')
  await expect(rows.nth(0).getByLabel('金额')).toHaveValue('88.00')
  await rows.nth(0).getByLabel('金额').fill('50.00')
  await expect(page.getByTestId('payment-status')).toContainText('尚差 ¥38.00')
  await expect(page.getByTestId('checkout')).toBeDisabled()
  await rows.nth(1).getByLabel('金额').fill('38.00')
  await expect(page.getByTestId('payment-status')).toHaveText('金额已配齐，待结账')

  const checkout = page.waitForRequest(r => r.url().endsWith('/api/ops/checkout_orders'))
  await page.getByRole('button', { name: /^结账 ¥/ }).click()
  const body = (await checkout).postDataJSON() as { orders: { payments: { method: string, amount: string }[] }[] }
  expect(body.orders[0]!.payments).toEqual([{ method: 'wechat', amount: '50.00' }, { method: 'cash', amount: '38.00' }])
  await expect(page.locator(`[data-order-id="${order.id}"]`)).toHaveCount(0)
  await expect(page.getByTestId('receipt')).toBeVisible()
  expect(checkoutCalls).toBe(1)
})

test('今日已结的收款记录：现金登记退款要填原因', async ({ page }) => {
  const s = await seed()
  const order = await openAndCheckout(s)
  await loginCashier(page)
  await showSettled(page)
  const row = page.getByTestId('settled-orders').locator(`[data-settled-order="${order.id}"]`)

  await openRow(row)
  await row.getByRole('button', { name: /^收款记录/ }).click()
  const list = page.getByRole('dialog', { name: '收款记录' }).getByTestId('collections')
  await expectTexts(list, '现金', '¥88.00', '已收')
  await list.getByRole('button', { name: '登记退款 ¥88.00' }).click()
  const refund = page.getByRole('dialog', { name: '登记退款' })
  await expect(refund.getByRole('button', { name: '退款', exact: true })).toBeDisabled()
  await refund.getByLabel('退款原因').fill('银联退回')
  await refund.getByRole('button', { name: '退款', exact: true }).click()
  await expect(refund).toHaveCount(0)
  await expect(list).toContainText('已退款')
  await expect(list.getByRole('button', { name: /^登记退款/ })).toHaveCount(0)

  const saved = await api<{ items: { status: string }[] }>(s.token, 'list_collections', { order_id: order.id })
  expect(saved.items.map(c => c.status)).toEqual(['refunded'])
})

test('顾客档案从 ··· 登记历史欠款，登记后出现欠款并能收还款', async ({ page }) => {
  const { customer } = await seed()
  await loginOwner(page, `/customers/${customer.id}`)
  const debts = page.getByTestId('debts')
  await expect(page.getByTestId('customer-profile')).toBeVisible()
  await expect(debts).toHaveCount(0)
  await customerAction(page, '登记历史欠款')
  const dialog = page.getByRole('dialog', { name: '登记历史欠款' })
  await expect(dialog.getByRole('button', { name: '登记' })).toBeDisabled()
  await dialog.getByLabel('欠款金额').fill('120.00')
  await dialog.getByLabel('备注').fill('旧账本')
  await dialog.getByRole('button', { name: '登记' }).click()
  await expect(dialog).toHaveCount(0)
  await expectTexts(debts, '历史欠款', '未还 ¥120.00', '旧账本')
  await expect(debts.getByRole('button', { name: /^收还款/ })).toHaveCount(1)
})

test('今日已结里撤单；开了授权窗口要先输登录密码', async ({ page }) => {
  const s = await seed()
  const first = (await openAndCheckout(s)).id
  const second = (await openAndCheckout(s)).id
  const today = await getBusinessDate(s.token)
  await loginCashier(page)
  await showSettled(page)
  const settled = page.getByTestId('settled-orders')
  const dialog = page.getByRole('dialog', { name: /^确认撤销.*的订单？$/ })

  const firstRow = settled.locator(`[data-settled-order="${first}"]`)
  await openRow(firstRow)
  await firstRow.getByRole('button', { name: /^撤单/ }).click()
  await expect(dialog.getByRole('button', { name: '撤单', exact: true })).toBeDisabled()
  await expect(dialog.getByTestId('void-effects')).toContainText('收款作废现金 ¥88')
  await expect(dialog.getByTestId('void-effects')).toContainText(`业绩冲回${s.staff.name}，提成同步重算`)
  await dialog.getByLabel('撤单原因').fill('顾客投诉退单')
  await dialog.getByRole('button', { name: '撤单', exact: true }).click()
  await expect(dialog).toHaveCount(0)
  await expectTexts(firstRow, '已撤', '撤单原因：顾客投诉退单')
  await expect(firstRow.getByRole('button', { name: /^撤单/ })).toHaveCount(0)

  await api(s.token, 'change_setting', { key: 'void_window_minutes', value: 5, effective_from: today })
  try {
    const secondRow = settled.locator(`[data-settled-order="${second}"]`)
    await openRow(secondRow)
    await secondRow.getByRole('button', { name: /^撤单/ }).click()
    await dialog.getByLabel('撤单原因').fill('录错项目')
    await dialog.getByRole('button', { name: '撤单', exact: true }).click()
    const password = dialog.getByLabel('登录密码')
    await expect(password).toBeVisible()
    await expect(secondRow).not.toContainText('已撤')
    await expect(dialog.getByRole('button', { name: '撤单', exact: true })).toBeDisabled()
    await password.fill('wrong-password')
    await dialog.getByRole('button', { name: '撤单', exact: true }).click()
    await expect(page.getByText('密码不正确', { exact: true })).toBeVisible()
    await expect(dialog).toBeVisible()
    await expect(secondRow).not.toContainText('已撤')
    await password.fill(owner.password)
    await dialog.getByRole('button', { name: '撤单', exact: true }).click()
    await expect(dialog).toHaveCount(0)
    await expect(secondRow).toContainText('已撤')
  } finally {
    await api(s.token, 'change_setting', { key: 'void_window_minutes', value: 0, effective_from: today })
  }
})

test('今日已结里改做的人：业绩改记给新员工，单上留改人记录', async ({ page }) => {
  const s = await seed()
  const other = await hire('发型师')
  const order = await openAndCheckout(s)
  await loginCashier(page)
  await showSettled(page)
  const row = page.getByTestId('settled-orders').locator(`[data-settled-order="${order.id}"]`)
  const dialog = page.getByRole('dialog', { name: '更换服务人员' })

  await openRow(row)
  await row.getByRole('button', { name: /^更换服务人员/ }).click()
  const select = dialog.getByRole('combobox', { name: `${s.item.name} 岗位1员工` })
  await expect(select).toContainText(s.staff.name)
  await expect(dialog.getByRole('button', { name: '保存' })).toBeDisabled()
  await select.click()
  // 必填岗位不给「未填」。
  await expect(page.getByRole('option', { name: '未填' })).toHaveCount(0)
  await page.getByRole('option', { name: other.name, exact: true }).click()
  await dialog.getByRole('button', { name: '保存' }).click()
  await expect(dialog).toHaveCount(0)
  await expect(row).toContainText(`改人：${s.item.name} 岗位1 ${s.staff.name} → ${other.name}`)

  const saved = await api<{ items: { positions: { staff_id: string | null }[] }[], staff_changes: unknown[] }>(s.token, 'get_order', { id: order.id })
  expect(saved.items[0]!.positions[0]!.staff_id).toBe(other.id)
  expect(saved.staff_changes).toHaveLength(1)
})

// #625：结账提示条的「记配方」直接打开档案里这张单的录入处，记下后「上次」显示；再改一次也跟着变。
test('结账后点记配方，在顾客档案记下配方和反馈，改了再看', async ({ page }) => {
  const s = await seed()
  const order = await openSeedOrder<{ id: string, items: { id: string }[] }>(s)
  await loginCashier(page, order.id)
  await expect(page.getByTestId('cash-expected')).toHaveText('88.00')
  await payWith(page)
  await page.getByTestId('receipt-paper').getByRole('button', { name: '关闭', exact: true }).click()
  await page.getByRole('button', { name: '记录配方', exact: true }).click()
  await expect(page).toHaveURL(new RegExp(`/customers/${s.customer.id}$`))

  const form = page.locator(`[data-record-form="${order.items[0]!.id}"]`)
  await expect(form.getByLabel('配方')).toBeFocused()
  await form.getByLabel('配方').fill('7/1 + 6% 双氧 1:1 停 30 分')
  await form.getByLabel('效果').fill('自然棕，发尾稍亮')
  await form.getByRole('radio', { name: '满意', exact: true }).check()
  await form.getByRole('button', { name: '保存' }).click()
  const last = page.getByTestId('customer-last')
  await expect(form).toHaveCount(0)
  await expectTexts(last, '7/1 + 6% 双氧 1:1 停 30 分', '自然棕，发尾稍亮', '满意')

  await last.getByRole('button', { name: `编辑${s.item.name}的记录` }).click()
  await form.getByLabel('配方').fill('7/1 + 9% 双氧 1:1 停 25 分')
  await form.getByRole('radio', { name: '一般', exact: true }).check()
  await form.getByRole('button', { name: '保存' }).click()
  await expect(form).toHaveCount(0)
  await page.reload()
  await expectTexts(last, '7/1 + 9% 双氧 1:1 停 25 分', '一般')
  await expect(last).not.toContainText('满意')

  // 清空的项真的清空，没动的留着。
  await last.getByRole('button', { name: `编辑${s.item.name}的记录` }).click()
  await form.getByLabel('效果').fill('')
  await form.getByRole('radio', { name: '不评价', exact: true }).check()
  await form.getByRole('button', { name: '保存' }).click()
  await expect(form).toHaveCount(0)
  const history = await api<{ items: { record: { formula: string | null, result: string | null, feedback: string | null } }[] }>(s.token, 'list_service_history', { customer_id: s.customer.id })
  expect(history.items[0]!.record).toMatchObject({ formula: '7/1 + 9% 双氧 1:1 停 25 分', result: null, feedback: null })
})

// 设计审查 P1-6：后端算好的撞单写在进行中的那一行上，「会晚 N 分（15:00 某某）」；撞了几条只写最早那条，再报个数。
// 后端不让约已经过去的时段，跑测试的钟点又不固定，这里把撞上的两条塞进真的进行中列表，只测收银怎么写。
test('进行中的单撞上后面的预约时，那一行写会晚几分和约的是谁', async ({ page }) => {
  const s = await seed()
  const booked = await createCustomer(s.token, `约好的顾客${s.suffix}`, { phone: uniquePhone() })
  const order = await openSeedOrder(s)
  const held = await openSeedOrder(s)
  await page.route('**/api/ops/list_open_orders', async (route) => {
    const response = await route.fetch()
    const body = await response.json() as { items: { id: string, booking_conflicts: unknown[] }[] }
    const mine = body.items.find(item => item.id === order.id)
    if (mine) {
      const staff = { id: s.staff.id, name: s.staff.name }
      mine.booking_conflicts = [
        { appointment_id: crypto.randomUUID(), kind: 'block', staff, customer_id: null, starts_at: '2026-12-12T15:10:00+08:00', ends_at: '2026-12-12T15:40:00+08:00', occupied_until: '2026-12-12T15:15:00+08:00' },
        { appointment_id: crypto.randomUUID(), kind: 'appointment', staff, customer_id: booked.id, starts_at: '2026-12-12T15:00:00+08:00', ends_at: '2026-12-12T15:45:00+08:00', occupied_until: '2026-12-12T15:15:00+08:00' }
      ]
    }
    // 第二张单只撞上一段私约占位，写「私约」。
    const other = body.items.find(item => item.id === held.id)
    if (other) {
      other.booking_conflicts = [{ appointment_id: crypto.randomUUID(), kind: 'block', staff: { id: s.staff.id, name: s.staff.name }, customer_id: null, starts_at: '2026-12-12T16:00:00+08:00', ends_at: '2026-12-12T16:30:00+08:00', occupied_until: '2026-12-12T16:20:00+08:00' }]
    }
    await route.fulfill({ response, json: body })
  })

  await loginCashier(page)
  const rows = page.getByTestId('open-orders')
  await expect(rows.locator(`[data-order-id="${order.id}"]`).getByTestId('clash')).toHaveText(`将延迟 15 分钟（15:00 ${booked.name}，另有 1 条）`)
  await expect(rows.locator(`[data-order-id="${held.id}"]`).getByTestId('clash')).toHaveText('将延迟 20 分钟（16:00 私约）')
})

test('收银台没读到时「开单」置灰占着位置，不留空的「进行中」，重试后可用', async ({ page }) => {
  await loginOwner(page)
  await page.route('**/api/ops/list_items', route => route.fulfill({ status: 500, contentType: 'application/problem+json', body: JSON.stringify({ status: 500, detail: 'internal error' }) }))
  await page.goto('/cashier')
  const error = page.getByTestId('load-error').filter({ hasText: '收银台加载失败' })
  await expect(error).toBeVisible()
  const begin = page.getByRole('button', { name: '开单', exact: true })
  await expect(begin).toBeDisabled()
  await expect(page.getByRole('heading', { name: /^进行中/ })).toBeHidden()
  await page.unroute('**/api/ops/list_items')
  await error.getByRole('button', { name: '重试', exact: true }).click()
  await expect(begin).toBeEnabled()
  await expect(page.getByRole('heading', { name: /^进行中/ })).toBeVisible()
})

test('今日已结和收款记录断网时原地重试，挂账和现金分别列出，不重提结账或退款', async ({ page }) => {
  const s = await seed()
  const order = await openAndCheckout(s, [{ method: 'cash', amount: '50.00' }, { method: 'debt', amount: '38.00' }])
  await loginOwner(page)
  await abortOnce(page, 'list_orders')
  await page.goto('/cashier')
  await showSettled(page)
  const settled = page.getByTestId('settled-orders')
  await expect(settled.getByRole('alert')).toContainText('单据加载失败')
  await expect(settled.getByTestId('empty-state')).toHaveCount(0)
  await settled.getByRole('button', { name: '重试' }).click()
  const row = settled.locator(`[data-settled-order="${order.id}"]`)
  await openRow(row)

  const writes: string[] = []
  page.on('request', (request) => {
    const op = request.url().split('/').pop()!
    if (['checkout_orders', 'refund_collection', 'cancel_collection'].includes(op)) writes.push(op)
  })
  const reads: string[] = []
  await page.route('**/api/ops/list_collections', (route) => {
    reads.push(route.request().postDataJSON().order_id)
    // 首次打开、登记退款后的首次重读都断网；重试走真实接口。
    return reads.length === 1 || reads.length === 3 ? route.abort() : route.continue()
  })
  await row.getByRole('button', { name: /^收款记录/ }).click()
  const dialog = page.getByRole('dialog', { name: '收款记录' })
  const list = dialog.getByTestId('collections')
  await expect(dialog).toContainText('结账金额 ¥88.00，结账时挂账 ¥38.00')
  await expect(dialog).not.toContainText('实收')
  await expect(list.getByRole('alert')).toContainText('收款记录加载失败')
  await expect(list.getByTestId('empty-state')).toHaveCount(0)
  await list.getByRole('button', { name: '重试' }).click()
  await expectTexts(list, '现金', '已收')
  expect(writes).toEqual([])
  await list.getByRole('button', { name: '登记退款 ¥50.00' }).click()
  const refund = page.getByRole('dialog', { name: '登记退款' })
  await refund.getByLabel('退款原因').fill('现金已退')
  await refund.getByRole('button', { name: '退款', exact: true }).click()
  await expect(list.getByRole('alert')).toContainText('收款记录加载失败')
  await expect(list.getByRole('button', { name: /^登记退款/ })).toHaveCount(0)
  await list.getByRole('button', { name: '重试' }).click()
  await expect(list).toContainText('已退款')
  expect(reads).toEqual([order.id, order.id, order.id, order.id])
  expect(writes).toEqual(['refund_collection'])
})

test('今日已结里一次改多行做的人：两次选择合成一次整批保存', async ({ page }) => {
  const s = await seed()
  const other = await hire('发型师')
  const order = await openOrder<{ id: string, net: string }>(s.token, {
    customerId: s.customer.id,
    items: [
      { item_id: s.item.id, staff: [{ slot: 1, staff_id: s.staff.id }] },
      { item_id: s.item.id, staff: [{ slot: 1, staff_id: s.staff.id }] }
    ]
  })
  await checkoutOrder(s.token, order.id, cash(order.net))
  await loginCashier(page)
  await showSettled(page)
  const row = page.getByTestId('settled-orders').locator(`[data-settled-order="${order.id}"]`)
  const dialog = page.getByRole('dialog', { name: '更换服务人员' })

  await openRow(row)
  await row.getByRole('button', { name: /^更换服务人员/ }).click()
  const selects = dialog.getByRole('combobox', { name: `${s.item.name} 岗位1员工` })
  await expect(selects).toHaveCount(2)
  for (const index of [0, 1]) {
    await selects.nth(index).click()
    await page.getByRole('option', { name: other.name, exact: true }).click()
  }
  const writes: unknown[] = []
  page.on('request', (request) => {
    if (request.url().endsWith('/api/ops/set_paid_items_staff')) writes.push(request.postDataJSON())
  })
  await dialog.getByRole('button', { name: '保存', exact: true }).click()
  await expect(dialog).toHaveCount(0)
  await expect(row.getByText(`改人：${s.item.name} 岗位1 ${s.staff.name} → ${other.name}`, { exact: true })).toHaveCount(2)
  expect(writes).toHaveLength(1)
  expect((writes[0] as { items: unknown[] }).items).toHaveLength(2)

  const saved = await api<{ items: { positions: { staff_id: string | null }[] }[], staff_changes: unknown[] }>(s.token, 'get_order', { id: order.id })
  expect(saved.staff_changes).toHaveLength(2)
  for (const item of saved.items) expect(item.positions[0]!.staff_id).toBe(other.id)
})

test('有过敏记录的顾客：开单、收银当前单、今天页的单子都写明过敏内容', async ({ page }) => {
  const s = await seed()
  const note = `染膏过敏须先皮试${s.suffix}`
  await api(s.token, 'add_safety_label', { customer_id: s.customer.id, kind: 'allergy', source: 'customer_said', observed_on: await getBusinessDate(s.token), note })
  await loginCashier(page)
  await scanEnter(page, s.phone)
  await page.getByRole('button', { name: '为该顾客开单' }).click()
  const dialog = page.getByRole('dialog', { name: '开单' })
  await expect(dialog.getByTestId('safety-note')).toHaveText(`过敏：${note}`)

  const order = await openSeedOrder(s)
  await page.goto(`/cashier?order=${order.id}`)
  await expect(page.getByTestId('selected-order').getByTestId('safety-note')).toHaveText(`过敏：${note}`)
  // 今天页的单子只在名字下面写一遍，收款那块不重复。
  await page.goto(`/?order=${order.id}`)
  await expect(page.getByTestId('customer-stage').getByTestId('safety-note')).toHaveText(`过敏：${note}`)
})

test('第一次计价就失败：待收处写明原因和重试，不写金额；重试成功后可以结账', async ({ page }) => {
  const s = await seed()
  const order = await openSeedOrder(s)
  let fail = true
  await page.route('**/api/ops/preview_checkout', async (route) => {
    if (fail) await route.fulfill({ status: 500, contentType: 'application/problem+json', body: JSON.stringify({ status: 500, detail: 'internal error' }) })
    else await route.continue()
  })
  await loginCashier(page, order.id)
  const pay = page.getByTestId('order-pay')
  const failed = pay.getByTestId('preview-error')
  await expect(failed).toContainText('计价失败，暂不能结账')
  await expect(failed).toContainText('服务器出错，请稍后重试')
  await expect(page.getByText('internal error')).toHaveCount(0)
  await expect(pay.getByText('待收', { exact: true })).toHaveCount(0)
  await expect(page.getByTestId('checkout')).toHaveCount(0)

  fail = false
  await failed.getByRole('button', { name: '重试', exact: true }).click()
  await expect(page.getByTestId('cash-expected')).toHaveText('88.00')
  await expect(failed).toHaveCount(0)
  await payWith(page)
  await expect(page.getByTestId('receipt')).toBeVisible()
})

test('开单搜顾客：结果最多露四位多，其余在原处滚，项目不被挤走；没开成的原因写在开单按钮旁', async ({ page }) => {
  const s = await seed()
  const name = `同姓${s.suffix}`
  await Promise.all(Array.from({ length: 7 }, (_, i) => createCustomer(s.token, `${name}${i}`, { phone: uniquePhone() })))
  await loginOwner(page, '/cashier?open=walkin')
  const dialog = page.getByRole('dialog', { name: '开单', exact: true })
  const search = dialog.getByLabel('识别顾客')
  await search.fill(name)
  const list = dialog.locator('[data-customer-results]')
  await expect(list.getByRole('button')).toHaveCount(7)
  expect((await list.boundingBox())!.height).toBeLessThan(180)
  expect(await list.evaluate(el => el.scrollHeight > el.clientHeight)).toBe(true)
  // 键盘挑到最后一位，自己滚进来。
  for (let i = 0; i < 7; i++) await search.press('ArrowDown')
  await expect(list.getByRole('button').last()).toBeInViewport()

  await pickItem(dialog, s.item.name)
  await abortOnce(page, 'open_order')
  await dialog.getByRole('button', { name: '开单', exact: true }).click()
  const error = dialog.getByTestId('open-order-error')
  await expect(error).toHaveText('网络连接失败，请重试')
  await dialog.getByText('顾客指定', { exact: true }).click()
  await expect(error).toHaveCount(0)
  await dialog.getByRole('button', { name: '开单', exact: true }).click()
  await expect(dialog).toHaveCount(0)
})

test('现场收款旁边写另有多少不进钱箱', async ({ page }) => {
  await loginOwner(page)
  await page.route('**/api/ops/preview_day_close', async (route) => {
    const response = await route.fetch()
    const json = await response.json()
    await route.fulfill({ response, json: { ...json, on_site: json.on_site.map((line: { method: string }) => ({ ...line, amount: line.method === 'cash' ? '50.00' : '0.00' })), non_site: [{ method: 'groupbuy', label: '团购', amount: '74.70' }] } })
  })
  await page.route('**/api/ops/get_business_report', async (route) => {
    const response = await route.fetch()
    const json = await response.json()
    await route.fulfill({ response, json: { ...json, totals: { ...json.totals, on_site: [{ method: 'cash', label: '现金', amount: '50.00' }], non_site: [], service_revenue: '40.00', sales_revenue: '30.00', debt_repayment: '0.00', aftersale_refund: '0.00' } } })
  })
  await page.goto('/cashier')
  const money = page.getByTestId('cashier-money')
  await expect(money.getByRole('heading', { name: '今日现场收款' })).toBeVisible()
  await expect(money.locator('[data-figure="on_site"]')).toHaveText('¥50.00')
  await expect(money.getByTestId('off-site')).toHaveText('另有团购 ¥74.70')
  // 充值进、退卡出：和今天实收差在哪，写出来。
  await expect(money).toContainText('含办卡充值 ¥30、退卡 −¥20')
})
