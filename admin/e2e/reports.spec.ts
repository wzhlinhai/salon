import { expect, test, type Page } from '@playwright/test'
import { checkoutOrder, getBusinessDate, openOrder, seedCheckedOutOrder, seedCountCard, seedValueCard } from './fixtures/seed'
import { loginAs, loginOwner, loginRole, previousMonth } from './fixtures/ui'
import { api, apiLogin, openNav, owner } from './helpers'
import type { components } from '../app/utils/api'
import { yuanFixed } from '../app/utils/money'

// 经营页：一页看营业、项目、新客、卡、欠款和团购，每块先说结论，对账表收着。
async function seedCheckout() {
  const { token, suffix, staff: stylist, customer, item, order } = await seedCheckedOutOrder('报表', {
    price: '66.00', gender: 'male', method: 'wechat'
  })
  const today = await getBusinessDate(token)
  return { token, suffix, today, stylist, customerId: customer.id, itemId: item.id, itemName: item.name, orderId: order.id }
}

// 表格里的数换成分（金额）或整数（单数），合计逐列核对用。
// 表身的零写成一道长横（yuanCell）。
function amount(text: string) {
  if (text.trim() === '—') return 0
  return Math.round(Number(text.replace('−', '-').replace(/[¥,\s]/g, '')) * 100)
}

// 展开一张对账表。
async function openTable(page: Page, testid: string) {
  await page.getByTestId(`${testid}-toggle`).click()
  const table = page.getByTestId(testid)
  await expect(table).toBeVisible()
  return table
}

const totalCell = (page: Page, testid: string, col: string) => page.getByTestId(`${testid}-totals`).locator(`td[data-col="${col}"]`)

// 合计行逐列核对：每个带 data-col 的格等于表身同列之和。minCols 是这张表至少该有的列数，防止列没渲染出来时空过。
// skip 跳过不该相加的列（客数四位小数只显示一位，逐行相加有舍入差；占比和比率）。
async function expectTotalsAreSums(page: Page, testid: string, minCols: number, skip: string[] = []) {
  const table = page.getByTestId(testid)
  const cols = await page.getByTestId(`${testid}-totals`).locator('td[data-col]').evaluateAll(cells => cells.map(c => c.getAttribute('data-col')!))
  expect(cols.length).toBeGreaterThanOrEqual(minCols)
  for (const col of cols.filter(c => !skip.includes(c))) {
    const cells = await table.locator(`tbody td[data-col="${col}"]`).allTextContents()
    expect(amount(await totalCell(page, testid, col).textContent() ?? ''), col).toBe(cells.reduce((s, t) => s + amount(t), 0))
  }
}

// 每块的大数字就是合计行同一列的数（大数字整数不带小数）：结论和明细说的是同一件事。
async function expectFigureIsTotal(page: Page, section: string, figure: string, testid: string, col = figure) {
  const shown = await page.getByTestId(section).locator(`[data-figure="${figure}"]`).textContent()
  expect(amount(shown ?? ''), figure).toBe(amount(await totalCell(page, testid, col).textContent() ?? ''))
}

test('店长看营业：合计等于各行之和，能翻月、按月看，超范围有说明', async ({ page }) => {
  const { today } = await seedCheckout()
  const month = today.slice(0, 7)
  const manager = await loginRole(page, '店长')
  await openNav(page, '经营')
  await expect(page).toHaveURL('/reports')
  // 默认本月：刚结的账让实收不是零。
  const trigger = page.getByTestId('range-trigger')
  await expect(trigger).toHaveText('本月')
  await expect(page.getByTestId('report-revenue').locator('[data-figure="service_revenue"]')).toHaveText(/^¥[1-9]/)

  // 一天一行。别的用例同一天也在收款、退款，所以不猜金额，拿接口的数核对今天这行和合计行。
  const table = await openTable(page, 'business-table')
  const token = await apiLogin(manager.account, manager.password)
  const report = await api<{ rows: { period: string, on_site: { method: string, amount: string }[] }[], totals: { service_revenue: string } }>(token, 'get_business_report', { granularity: 'day', from: `${month}-01`, to: today })
  const wechat = report.rows.find(r => r.period === today)!.on_site.find(m => m.method === 'wechat')!.amount
  expect(amount(await table.locator(`tr[data-row="${today}"] td[data-col="wechat"]`).textContent() ?? '')).toBe(amount(wechat))
  await expectTotalsAreSums(page, 'business-table', 5, ['guest_total'])
  await expect(totalCell(page, 'business-table', 'wechat')).toBeVisible()
  expect(amount(await totalCell(page, 'business-table', 'service_revenue').textContent() ?? '')).toBe(amount(report.totals.service_revenue))
  await expectFigureIsTotal(page, 'report-revenue', 'service_revenue', 'business-table')

  // ‹ 翻到上个整月，› 翻回本月；本月再往后没有数，› 不能点。
  await expect(page.getByTestId('range-later')).toBeDisabled()
  await page.getByTestId('range-earlier').click()
  await expect(page).toHaveURL(new RegExp(`from=${previousMonth(month)}-01`))
  await page.getByTestId('range-later').click()
  await expect(trigger).toHaveText('本月')
  await expect(page.getByTestId('range-later')).toBeDisabled()

  // 近 12 个月：一月一行。
  const revenue = page.getByTestId('report-revenue')
  const strip = revenue.getByTestId('report-strip')
  await expect(strip).toContainText('本月实收')
  await revenue.getByRole('button', { name: '近 12 个月', exact: true }).click()
  await expect(table.locator(`tr[data-row="${month}"]`)).toBeVisible()
  // 只换图和明细表，顶上的数字条仍是本月。
  await expect(revenue.getByRole('heading', { name: '近 12 个月实收' })).toBeVisible()
  await expect(strip).toContainText('本月实收')
  await expect(table.locator('tbody tr')).toHaveCount(12)
  await expectTotalsAreSums(page, 'business-table', 5, ['guest_total'])

  // 超过 92 天：不查，旁边写为什么。
  await trigger.click()
  await page.getByLabel('开始日期').fill('2020-01-01')
  await expect(page.getByTestId('range-problem')).toHaveText('最多查询 92 天')
  await expect(page.getByRole('button', { name: '查看这段', exact: true })).toBeDisabled()
  await page.keyboard.press('Escape')
  await expect(page.getByTestId('range-popover')).toHaveCount(0)
})

test('营业：只退卡的日子显示负数，跨期抵消也不藏收款列', async ({ page }) => {
  await loginOwner(page)
  // 二月底现金开卡，三月先空一天再退卡。退卡只冲减收款方式，不算售后退款。
  const row = (period: string, amount = '0.00', sales = '0.00'): components['schemas']['BusinessReportRow'] => ({
    period, on_site: [{ method: 'cash', label: '现金', amount }], non_site: [],
    service_revenue: '0.00', sales_revenue: sales, card_principal: '0.00', card_bonus: '0.00',
    count_amount: '0.00', groupbuy_deduct: '0.00', new_debt: '0.00', debt_repayment: '0.00',
    aftersale_refund: '0.00', checkout_count: 0, void_count: 0, guest_total: '0.0000',
    guest_designated: '0.0000', guest_not_designated: '0.0000', guest_male: '0.0000', guest_female: '0.0000'
  })
  await page.route('**/api/ops/get_business_report', (route) => {
    const { granularity, from } = route.request().postDataJSON() as components['schemas']['BusinessReportInput']
    if (from !== '2025-02-28' && from !== '2025-02') return route.continue()
    const rows = granularity === 'day'
      ? [row('2025-02-28', '100.00', '100.00'), row('2025-03-01'), row('2025-03-02', '-100.00')]
      : [row('2025-02', '100.00', '100.00'), row('2025-03', '-100.00')]
    return route.fulfill({ json: { granularity, rows, totals: row('total', '0.00', '100.00') } })
  })

  await page.goto('/reports?from=2025-02-28&to=2025-03-02')
  const table = await openTable(page, 'business-table')
  const cashCell = (period: string) => table.locator(`tr[data-row="${period}"] td[data-col="cash"]`)
  await expect(cashCell('2025-02-28')).toHaveText('¥100.00')
  await expect(cashCell('2025-03-01')).toHaveText('—')
  await expect(cashCell('2025-03-02')).toHaveText('−¥100.00')
  await expect(totalCell(page, 'business-table', 'cash')).toHaveText('—')
  // 收款合计由哪几样组成写在收款方式下面：充值进、退卡出，正好抵平。
  await expect(page.getByTestId('money-sources')).toHaveText(/收款合计\s*¥0\.00\s*办卡充值\s*¥100\.00\s*退卡\s*−¥100\.00/)
})

test('店长在员工页看一个人的业绩：和接口一致，撤单的冲回记负数', async ({ page }) => {
  const { token: ownerToken, today, stylist, itemName, orderId } = await seedCheckout()
  // 撤掉这一单：业绩写一笔冲回，明细里要显示成负数。
  // 撤单授权窗口默认不开（不用授权）；收银用例会临时开 5 分钟，那时得先输密码开窗口，没开就忽略。
  await api(ownerToken, 'open_void_window', { password: owner.password }).catch(() => undefined)
  await api(ownerToken, 'void_order', { order_id: orderId, reason: '报表用例撤单' })
  const manager = await loginRole(page, '店长', `/staff/${stylist.id}`)
  const token = await apiLogin(manager.account, manager.password)
  const report = await api<{ rows: { item_performance: string }[] }>(token, 'get_staff_report', { from: `${today.slice(0, 7)}-01`, to: today, staff_id: stylist.id })
  expect(report.rows).toHaveLength(1)
  const month = page.getByTestId('staff-month')
  await expect(month.getByTestId('staff-performance')).toHaveText(yuanFixed(report.rows[0]!.item_performance))
  const records = page.getByTestId('staff-recent').locator('li').filter({ hasText: itemName })
  await expect(records).toHaveCount(2)
  const reversal = records.filter({ hasText: '冲回' })
  await expect(reversal).toHaveCount(1)
  await expect(reversal).toContainText(/−¥\d/)
})

test('发型师只看得到自己的业绩，经营页和别人的都进不去', async ({ page }) => {
  const { stylist, itemName } = await seedCheckout()
  await loginAs(page, stylist)
  await page.goto('/staff')
  await expect(page).toHaveURL(`/staff/${stylist.id}`)
  await expect(page.getByTestId('staff-recent')).toContainText(itemName)
  await page.goto('/reports')
  await expect(page).toHaveURL('/forbidden')
  // 旧报表网址都并进了经营页，一样进不去。
  for (const path of ['/reports/business', '/reports/items', '/reports/cards', '/reports/debts']) {
    await page.goto(path)
    await expect(page).toHaveURL('/forbidden')
  }
})

test('店长看项目收入：今天做的项目在表里，合计等于各行之和', async ({ page }) => {
  const { itemName, itemId } = await seedCheckout()
  await loginRole(page, '店长', '/reports')
  const table = await openTable(page, 'item-table')
  const row = table.locator(`tr[data-row="${itemId}"]`)
  await expect(row).toContainText(itemName)
  await expect(row.locator('td[data-col="times"]')).toHaveText('1')
  await expect(row.locator('td[data-col="paid"]')).toHaveText('¥66.00')
  await expectTotalsAreSums(page, 'item-table', 3)
  await expectFigureIsTotal(page, 'report-items', 'times', 'item-table')
})

test('店长看卡内余额：今天开的卡记在它的卡类型下，合计等于各行之和', async ({ page }) => {
  const { token, suffix, customerId, stylist } = await seedCheckout()
  const typeName = `报表卡${suffix}`
  await seedValueCard(token, { name: typeName, customerId, staffId: stylist.id, principal: '300.00', bonus: '30.00' })
  await loginRole(page, '店长', '/reports')

  // 按余额从多到少先列 3 种，展开才全。
  const cards = page.getByTestId('report-cards')
  await expect(cards.getByTestId('card-rows')).toBeVisible()
  const toggle = cards.getByTestId('card-rows-toggle')
  if (await toggle.count()) await toggle.click()
  await expect(cards.locator(`[data-card-row="${typeName}"] [data-col="left"]`)).toHaveText('¥330.00')
  const table = await openTable(page, 'card-table')
  const row = table.locator('tbody tr').filter({ hasText: typeName })
  await expect(row.locator('td[data-col="open_count"]')).toHaveText('1')
  await expect(row.locator('td[data-col="open_principal"]')).toHaveText('¥300.00')
  await expect(row.locator('td[data-col="open_bonus"]')).toHaveText('¥30.00')
  await expect(row.locator('td[data-col="ending_balance"]')).toHaveText('¥330.00')
  await expectTotalsAreSums(page, 'card-table', 4)
})

test('店长看每日余额：每天期末等于期初加进出，本金和赠送分开看加起来等于合起来', async ({ page }) => {
  const { token, suffix, customerId, stylist, today } = await seedCheckout()
  await seedValueCard(token, { name: `储值报表卡${suffix}`, customerId, staffId: stylist.id, principal: '300.00', bonus: '30.00' })
  await loginRole(page, '店长', '/reports')
  const table = await openTable(page, 'stored-value-table')
  const col = async (row: ReturnType<Page['locator']>, key: string) => {
    const cell = row.locator(`td[data-col="${key}"]`)
    return await cell.count() ? amount(await cell.textContent() ?? '') : 0
  }
  const todayRow = table.locator(`tr[data-row="${today}"]`)
  expect(await col(todayRow, 'added')).toBeGreaterThanOrEqual(33000)

  // 每一天：期末 = 期初 + 充入 + 升级补差 − 耗卡 − 退卡 + 调整。
  const rows = table.locator('tbody tr')
  for (const row of await rows.all()) {
    const expected = await col(row, 'opening') + await col(row, 'added') + await col(row, 'upgrade') - await col(row, 'consumed') - await col(row, 'refunded') + await col(row, 'adjusted')
    expect(await col(row, 'closing'), await row.getAttribute('data-row') ?? '').toBe(expected)
  }

  // 合计行：充入、耗卡是各天之和，期初是最早那天的，期末是今天的，也是这一块的大数字。
  const totals = page.getByTestId('stored-value-table-totals')
  for (const key of ['added', 'consumed']) {
    const cells = await table.locator(`tbody td[data-col="${key}"]`).allTextContents()
    expect(await col(totals, key), key).toBe(cells.reduce((s, t) => s + amount(t), 0))
  }
  expect(await col(totals, 'opening')).toBe(await col(rows.last(), 'opening'))
  const all = await col(totals, 'closing')
  expect(all).toBe(await col(todayRow, 'closing'))
  await expectFigureIsTotal(page, 'report-cards', 'closing', 'stored-value-table')

  await page.getByTestId('stored-value-part-principal').click()
  await expect(page.getByTestId('stored-value-part-principal')).toHaveAttribute('aria-pressed', 'true')
  const principal = await col(totals, 'closing')
  await page.getByTestId('stored-value-part-bonus').click()
  await expect(page.getByTestId('stored-value-part-bonus')).toHaveAttribute('aria-pressed', 'true')
  const bonus = await col(totals, 'closing')
  expect(bonus).toBeGreaterThanOrEqual(3000)
  expect(principal + bonus).toBe(all)
})

test('店长看新客来源和顾客欠款：合计都等于各行之和，欠款点进去是那位顾客', async ({ page }) => {
  const { token, customerId, itemId, stylist } = await seedCheckout()
  // 再结一单挂账，就一定有没还清的欠款。
  const owed = await openOrder(token, { customerId, gender: 'male', itemId, staffId: stylist.id })
  await checkoutOrder(token, owed.id, [{ method: 'debt', amount: owed.net }])
  await loginRole(page, '店长', '/reports')
  const sources = await openTable(page, 'source-table')
  // 用例造的顾客都没填来源。
  await expect(sources.locator('tbody tr').filter({ hasText: '未填来源' }).locator('td[data-col="new"]')).not.toHaveText('—')
  await expectTotalsAreSums(page, 'source-table', 3, ['share', 'rate'])
  await expectFigureIsTotal(page, 'report-sources', 'new_customers', 'source-table', 'new')

  const debts = page.getByTestId('report-debts')
  await expect(debts.getByTestId('debt-list')).toBeVisible()
  const all = debts.getByTestId('show-all')
  if (await all.count()) await all.click()
  const row = debts.getByTestId('debt-row').and(page.locator(`[href="/customers/${customerId}"]`))
  await expect(row.locator('[data-col="outstanding"]')).toHaveText(yuanFixed(owed.net))
  await expect(row).toContainText('挂账')
  await openTable(page, 'debt-table')
  await expectTotalsAreSums(page, 'debt-table', 3)
  await expectFigureIsTotal(page, 'report-debts', 'outstanding', 'debt-table')
})

test('店长看快到期的卡：10 天后到期的次卡写剩几次、值多少', async ({ page }) => {
  const { token, suffix, customerId, stylist, itemId, itemName } = await seedCheckout()
  await seedCountCard(token, {
    name: `到期次卡${suffix}`, customerId, staffId: stylist.id, itemId,
    paidCount: 5, giftCount: 1, unitPrice: '20.00', amount: '100.00',
    cardTypeExtra: { validity_kind: 'days_after_open', validity_days: 10 }
  })
  await loginRole(page, '店长', '/reports')
  const section = page.getByTestId('report-expiring')
  await expect(section.getByRole('heading', { name: '已过期和快到期的卡' })).toBeVisible()
  const row = section.getByTestId('balance-row').and(page.locator(`[href="/customers/${customerId}"]`))

  async function showAll() {
    await expect(section.getByTestId('balance-row').first()).toBeVisible()
    const all = section.getByTestId('show-all')
    if (await all.count() && await all.getAttribute('aria-expanded') !== 'true') await all.click()
  }

  await showAll()
  // 购买 5 次 × ¥20 算价值，送的 1 次不算钱但算剩几次。
  await expect(row.locator('[data-col="remaining_value"]')).toHaveText('¥100.00')
  await expect(row).toContainText(`${itemName}剩 6 次`)
  await expect(row.locator('[data-col="expiry"]')).toContainText(/还有 \d+ 天/)
  await section.getByRole('button', { name: '全部', exact: true }).click()
  await expect(section.getByRole('heading', { name: '有余额的卡' })).toBeVisible()
  await showAll()
  await expect(row).toBeVisible()
})

test('过期的卡收成一行，点开才列出来，还没到期的排在前面', async ({ page }) => {
  const { token, suffix, customerId, stylist, itemId } = await seedCheckout()
  await seedCountCard(token, {
    name: `到期次卡${suffix}`, customerId, staffId: stylist.id, itemId,
    paidCount: 5, giftCount: 0, unitPrice: '20.00', amount: '100.00',
    cardTypeExtra: { validity_kind: 'days_after_open', validity_days: 10 }
  })
  await page.route('**/api/ops/get_card_balance_report', async (route) => {
    const response = await route.fetch()
    const report = await response.json()
    const row = report.rows[0]
    report.rows = [{ ...row, card_id: 'gone', days_left: -400, remaining_value: '80.00' }, { ...row, card_id: 'soon', days_left: 6 }]
    await route.fulfill({ response, json: report })
  })
  await loginRole(page, '店长', '/reports')
  const section = page.getByTestId('report-expiring')
  await expect(section.locator('[data-col="expiry"]')).toHaveText(['还有 6 天'])
  const toggle = section.getByTestId('show-expired')
  await expect(toggle).toHaveText('已过期 1 张，剩余价值 ¥80')
  await toggle.click()
  await expect(section.locator('[data-col="expiry"]')).toHaveText(['还有 6 天', '已过期 400 天'])
})

test('只剩已过期的卡时大字直接写明，下面不再重复张数和金额', async ({ page }) => {
  const { token, suffix, customerId, stylist, itemId } = await seedCheckout()
  await seedCountCard(token, {
    name: `到期次卡${suffix}`, customerId, staffId: stylist.id, itemId,
    paidCount: 5, giftCount: 0, unitPrice: '20.00', amount: '100.00',
    cardTypeExtra: { validity_kind: 'days_after_open', validity_days: 10 }
  })
  await page.route('**/api/ops/get_card_balance_report', async (route) => {
    const response = await route.fetch()
    const report = await response.json()
    report.rows = [{ ...report.rows[0], card_id: 'gone', days_left: -400, remaining_value: '80.00' }]
    report.totals = { ...report.totals, cards: 1, remaining_value: '80.00' }
    report.truncated = false
    await route.fulfill({ response, json: report })
  })
  await loginRole(page, '店长', '/reports')
  const section = page.getByTestId('report-expiring')
  await expect(section).toContainText('1 张已过期')
  await expect(section).toContainText('30 天内没有新到期的')
  await section.getByRole('button', { name: '查看已过期的卡' }).click()
  await expect(section.locator('[data-col="expiry"]')).toHaveText(['已过期 400 天'])
})

test('营业数据读不出来时原地写明，点「重试」重新读，别的块照常', async ({ page }) => {
  let fail = true
  await page.route('**/api/ops/get_business_report', route => fail ? route.abort() : route.continue())
  await loginOwner(page, '/reports')
  const error = page.getByTestId('load-error')
  await expect(error).toContainText('营业数据加载失败')
  await expect(page.getByTestId('report-items').locator('[data-figure="times"]')).toBeVisible()
  fail = false
  await error.getByRole('button', { name: '重试', exact: true }).click()
  await expect(error).toHaveCount(0)
  await expect(page.getByTestId('report-revenue').locator('[data-figure="service_revenue"]')).toBeVisible()
})

test('项目收入：占比不足百分之一写「不到 1%」，次数过千加逗号', async ({ page }) => {
  const { itemId } = await seedCheckout()
  await page.route('**/api/ops/get_item_report', async (route) => {
    const response = await route.fetch()
    const report = await response.json()
    const row = report.rows.find((r: { item_id: string }) => r.item_id === itemId)
    const big = { ...row, item_kind: 'service', paid: '99999.00', times: 1097 }
    const small = { ...row, item_id: '00000000-0000-4000-8000-000000000001', item_kind: 'goods', item_name: '小样', paid: '1.00', times: 1 }
    await route.fulfill({ response, json: { rows: [big, small], totals: { ...row, paid: '100000.00', times: 1098 } } })
  })
  await loginOwner(page, '/reports')
  const section = page.getByTestId('report-items')
  await expect(section.locator('[data-figure="times"]')).toHaveText('1,098')
  await expect(section.getByTestId('report-mix').getByRole('listitem')).toHaveText([/100%/, /不到 1%/])
})
