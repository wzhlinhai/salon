import { expect, test, type Page } from '@playwright/test'
import { checkoutOrder, createCustomer, openOrder, seedShop, seedValueCard } from './fixtures/seed'
import { expectTexts, loginAs, loginOwner, openRow } from './fixtures/ui'
import { cash, hire, owner } from './helpers'

type Order = { id: string, net: string, business_date: string, opened_at: string }

async function seed(payments: (order: Order, card: { id: string }) => object[]) {
  const { token, suffix, customer, item, staff } = await seedShop('售后')
  const { cardType: type, card } = await seedValueCard(token, { name: `售后卡${suffix}`, customerId: customer.id, staffId: staff.id })
  const order = await openOrder<Order>(token, { customerId: customer.id, itemId: item.id, staffId: staff.id })
  await checkoutOrder(token, order.id, payments(order, card))
  return { token, customer, item, card, type, order, staff }
}

// 售后在收银页：从已结账的单上发起，右边「售后待审批」里就地批准、拒绝。
const cardOf = (page: Page, customer: string) => page.getByTestId('aftersale-card').filter({ hasText: customer })

async function startAftersale(page: Page, orderId: string) {
  await expect(page.getByTestId('settled-orders')).toHaveAttribute('aria-busy', 'false')
  const toggle = page.getByTestId('settled-toggle')
  if (await toggle.count() && await toggle.getAttribute('aria-expanded') !== 'true') await toggle.click()
  const row = page.locator(`[data-settled-order="${orderId}"]`)
  await openRow(row)
  await row.getByRole('button', { name: /^售后 .+ ¥/ }).click()
}

for (const role of ['老板', '店长']) {
  test(`${role}按小票选售后原单：同名和未识别顾客的同价项目，换单前后都能核对`, async ({ page }) => {
    const { token, customer, item, order, staff } = await seed(o => cash(o.net))
    const colleague = await hire('发型师')
    const rows = [{ order, name: customer.name, staff }]
    for (const [name, worker, phone] of [
      [customer.name, colleague, `136${String(Date.now()).slice(-8)}`],
      ['未识别顾客', staff, undefined],
      ['未识别顾客', colleague, undefined]
    ] as const) {
      const c = phone
        ? await createCustomer(token, name, { phone })
        : await createCustomer(token)
      const other = await openOrder<Order>(token, { customerId: c.id, itemId: item.id, staffId: worker.id })
      await checkoutOrder(token, other.id, cash(other.net))
      rows.push({ order: other, name, staff: worker })
    }
    const user = role === '老板' ? owner : await hire('店长')
    await loginAs(page, user, '/aftersales')
    await startAftersale(page, order.id)
    const dialog = page.getByRole('dialog', { name: '新建售后单' })
    const strip = dialog.getByTestId('aftersale-order-strip')
    await strip.getByRole('button', { name: '更换原单' }).click()
    for (const row of rows) {
      await dialog.getByRole('combobox', { name: '原单' }).click()
      const receipt = `单号 ${row.order.id.slice(0, 8)}`
      const clock = new Date(row.order.opened_at).toLocaleTimeString('zh-CN', { timeZone: 'Asia/Shanghai', hour: '2-digit', minute: '2-digit', hourCycle: 'h23' })
      const pair = page.getByRole('option').filter({ hasText: `${row.name}，${item.name}` })
      await expect(pair).toHaveCount(2)
      const option = pair.filter({ hasText: receipt })
      await expect(option).toHaveAccessibleName(new RegExp(receipt))
      await expectTexts(option, row.staff.name, `${clock} 开单`)
      expect(await option.evaluate(el => el.scrollWidth <= el.clientWidth && el.getBoundingClientRect().right <= innerWidth)).toBe(true)
      const [lookup] = await Promise.all([
        page.waitForRequest(r => r.url().endsWith('/api/ops/get_order_refundable')),
        option.click()
      ])
      expect(lookup.postDataJSON().order_id).toBe(row.order.id)
      for (const text of [receipt, row.staff.name, `${clock} 开单`, '现金 ¥88']) await expect(strip).toContainText(text)
      expect(await strip.evaluate(el => el.scrollWidth <= el.clientWidth && el.getBoundingClientRect().right <= innerWidth)).toBe(true)
      await strip.getByRole('button', { name: '更换原单' }).click()
    }
    await dialog.getByRole('button', { name: '取消' }).click()
    await expect(dialog).toBeHidden()
  })
}

test('部分退款：从原单办起，批准后挪到已处理', async ({ page }) => {
  const { customer, item, order } = await seed(order => cash(order.net))
  await loginOwner(page, '/aftersales')
  await startAftersale(page, order.id)
  const dialog = page.getByRole('dialog', { name: '新建售后单' })
  // 原单收成一条灰底条，不出下拉。
  await expect(dialog.getByTestId('aftersale-order-strip')).toContainText(customer.name)
  await expect(dialog.getByRole('combobox', { name: '原单' })).toHaveCount(0)
  await expect(dialog.getByTestId('refund-status')).toHaveText('')
  await dialog.getByRole('radio', { name: '部分退款' }).click()
  await expect(dialog.getByTestId('refund-status')).toHaveText('可退 ¥88')
  await expect(dialog.getByTestId('refund-total')).toHaveText('退 ¥0')
  await dialog.getByLabel('原因').fill('烫后卷度不满意，退一部分')
  await dialog.getByLabel('退款金额').fill('30')
  await expect(dialog.getByTestId('refund-total')).toHaveText('退 ¥30')
  await dialog.getByTestId('aftersale-submit').click()
  await expect(dialog).toHaveCount(0)

  // 提交后在待审批里就地展开。
  const card = cardOf(page, customer.name)
  await expect(card).toHaveAttribute('data-status', 'pending')
  await expect(card).toContainText('退 ¥30')
  await expect(card.getByTestId('detail-refund-line')).toHaveText([/现金\s*¥30/])
  await expect(card.getByTestId('aftersale-detail')).toContainText(item.name)
  await card.getByTestId('aftersale-approve').click()
  await expect(card).toHaveCount(0)
  await page.getByTestId('aftersales-done').click()
  await expect(card).toHaveAttribute('data-status', 'approved')
  await openRow(card)
  await expect(card.getByTestId('aftersale-detail')).toContainText('原单业绩')
  await expect(card.getByTestId('aftersale-event')).toHaveCount(2)
})

test('全额退款先按原单填好卡本金和现金；拒绝写原因', async ({ page }) => {
  const { customer, order, type } = await seed((o, card) => [{ method: 'cash', amount: '38.00' }, { method: 'card', amount: '50.00', card_id: card.id }])
  // 从别处带着原单进来：网址 ?order= 直接选好那一单。
  await loginOwner(page, `/aftersales?order=${order.id}`)
  const dialog = page.getByRole('dialog', { name: '新建售后单' })
  await expect(dialog.getByTestId('aftersale-order-strip')).toContainText(customer.name)
  await dialog.getByRole('radio', { name: '全额退款' }).click()
  const lines = dialog.getByTestId('refund-line')
  await expect(lines).toHaveCount(2)
  await expect(lines.nth(0).getByRole('combobox', { name: '退款至卡' })).toContainText(type.name)
  await expect(lines.nth(0).getByLabel('退款金额')).toHaveValue('50.00')
  await expect(lines.nth(1).getByLabel('退款金额')).toHaveValue('38.00')
  await expect(dialog.getByTestId('refund-status')).toHaveText('可退 ¥88')
  await expect(dialog.getByTestId('refund-total')).toHaveText('退 ¥88')
  // 全额退款不等于可退金额时标红，提交按钮不可点。
  await lines.nth(1).getByLabel('退款金额').fill('37')
  await expect(dialog.getByTestId('refund-status')).toHaveClass(/text-ink-red/)
  await expect(dialog.getByTestId('refund-status')).toHaveText('可退 ¥88，全额退款尚差 ¥1')
  await expect(dialog.getByTestId('aftersale-submit')).toBeDisabled()
  await lines.nth(1).getByLabel('退款金额').fill('38')
  await dialog.getByLabel('原因').fill('顾客要求全退')
  await dialog.getByTestId('aftersale-submit').click()
  await expect(dialog).toHaveCount(0)

  const card = cardOf(page, customer.name)
  await expect(card.getByTestId('detail-refund-line')).toHaveText([/退回卡本金\s*¥50/, /现金\s*¥38/])
  await expect(card).toContainText('退 ¥88')
  await card.getByTestId('aftersale-reject').click()
  await card.getByTestId('reject-note').fill('已经重做过，不退')
  await card.getByTestId('reject-confirm').click()
  await expect(card).toHaveCount(0)
  await page.getByTestId('aftersales-done').click()
  await openRow(card)
  await expect(card).toHaveAttribute('data-status', 'rejected')
  await expect(card).toContainText('已经重做过，不退')
})

test('弹窗关掉再开仍带着原单；修补单不填退款，批准后进已处理', async ({ page }) => {
  const { customer, order } = await seed(order => cash(order.net))
  await loginOwner(page, '/cashier')
  const dialog = page.getByRole('dialog', { name: '新建售后单' })
  await startAftersale(page, order.id)
  await expect(dialog.getByTestId('aftersale-order-strip')).toContainText(customer.name)
  await dialog.getByRole('button', { name: '取消' }).click()
  await expect(dialog).toHaveCount(0)
  await startAftersale(page, order.id)
  await expect(dialog.getByTestId('aftersale-order-strip')).toContainText(customer.name)
  await expect(dialog.getByTestId('refund-line')).toHaveCount(0)
  await expect(dialog.getByTestId('aftersale-submit')).toBeDisabled()
  await dialog.getByLabel('原因').fill('发尾修一下')
  await dialog.getByTestId('aftersale-submit').click()
  await expect(dialog).toHaveCount(0)

  const card = cardOf(page, customer.name)
  await expect(card).toContainText('修补')
  await expect(card.getByTestId('aftersale-detail')).toBeVisible()
  await expect(card.getByTestId('deduct-performance')).toHaveCount(0)
  await card.getByTestId('aftersale-approve').click()
  await expect(card).toHaveCount(0)
  await page.getByTestId('aftersales-done').click()
  await expect(card).toHaveAttribute('data-status', 'approved')
})
