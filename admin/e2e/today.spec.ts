import { expect, test } from '@playwright/test'
import { checkoutOrder, openOrder, seedShop } from './fixtures/seed'
import { loginOwner, stubPrint } from './fixtures/ui'
import { cash } from './helpers'

// 今天的色块、一位客人、这个月：三个铺满的画面。库里可能还有别的用例的客人，所以都按本用例的顾客名找。

test('今天：点一位客人铺满全屏，就地收款，收完回到今天、色块变成已结', async ({ page }) => {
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
  // 名字只写左边那个大的，收款那半边不再写一遍。
  await expect(stage.getByText(shop.customer.name, { exact: true })).toHaveCount(1)
  await expect(stage).toContainText(shop.staff.name)
  await stage.getByTestId('stage-receipt').getByRole('button', { name: /^结账 ¥/ }).click()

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
