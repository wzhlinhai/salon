import { expect, test } from '@playwright/test'
import { createRoleUser, getBusinessDate, openOrder, ownerToken, seedShop } from './fixtures/seed'
import { loginAs, loginOwner } from './fixtures/ui'
import { api, showMonth, uniqueSuffix } from './helpers'
import { yuan, yuanFixed } from '../app/utils/money'

async function seed() {
  const { token, suffix, staff, item, customer } = await seedShop('对账', { price: '298.00', required: false, withPhone: false })
  const month = (await getBusinessDate(token)).slice(0, 7)
  const order = await openOrder(token, { customerId: customer.id, itemId: item.id, staffId: staff.id })
  const deal = await api<{ id: string }>(token, 'create_groupbuy_deal', {
    platform: 'meituan', name: `对账券${suffix}`, purchase_price: '99.00', item_id: item.id
  })
  const redeem = async (index: number) => {
    const key = `month-${suffix}-${index}`
    return api<{ id: string }>(token, 'redeem_coupon', { platform: 'meituan', coupon_code: key, key })
  }
  const linked = await redeem(1)
  await api(token, 'link_coupon_order', { redemption_id: linked.id, deal_id: deal.id, order_id: order.id })
  const unlinked = await redeem(2)
  await api(token, 'link_coupon_order', { redemption_id: unlinked.id, deal_id: deal.id, order_id: order.id })
  await api(token, 'unlink_coupon_order', { redemption_id: unlinked.id })
  await redeem(3)
  return { token, suffix, month }
}

test('团购对账显示核销分类并录入结算 @groupbuy-month', async ({ page }) => {
  const { token, month } = await seed()
  const expected = await api<{
    redeemed_count: number
    purchase_total: string
    linked_open: { count: number, purchase_total: string }
    unlinked: { count: number, purchase_total: string }
    unlinked_no_deal: number
  }>(token, 'get_groupbuy_month', { platform: 'meituan', month })
  await loginOwner(page, '/groupbuy-month')
  await expect(page).toHaveURL(/\/reports#groupbuy$/)
  await showMonth(page, month)
  await expect(page.getByTestId('purchase-total')).toHaveText(yuan(expected.purchase_total))
  await expect(page.getByTestId('linked-open')).toContainText(`${expected.linked_open.count} 张`)
  await expect(page.getByTestId('linked-open')).toContainText(yuanFixed(expected.linked_open.purchase_total))
  await expect(page.getByTestId('unlinked')).toContainText(`${expected.unlinked.count} 张`)
  await expect(page.getByTestId('unlinked')).toContainText(yuanFixed(expected.unlinked.purchase_total))
  await expect(page.getByTestId('unlinked-no-deal')).toContainText(`${expected.unlinked_no_deal} 张`)
  await page.getByRole('button', { name: '录入结算', exact: true }).click()
  const [y, m] = month.split('-').map(Number)
  const dialog = page.getByRole('dialog', { name: `录入 ${y}年${m}月美团结算额`, exact: true })
  await dialog.getByLabel('结算额').fill('150.00')
  await dialog.getByLabel('结算备注').fill('平台后台账单')
  await dialog.getByRole('button', { name: '保存', exact: true }).click()
  await expect(dialog).not.toBeVisible()
  await expect(page.getByTestId('settlement-amount')).toHaveText('¥150')
  await expect(page.getByTestId('difference')).toHaveText(yuanFixed(150 - Number(expected.purchase_total)))
  await page.getByRole('button', { name: /^录入记录 \d+ 条$/ }).click()
  await expect(page.getByTestId('settlement-history')).toContainText('¥150')
  await expect(page.getByTestId('settlement-history')).toContainText('平台后台账单')
})

test('没有日报权限的员工看不到结算录入', async ({ page }) => {
  const token = await ownerToken()
  const suffix = uniqueSuffix()
  const staff = await createRoleUser(token, `对账员${suffix}`, 'month', suffix, [{ permission: 'report.view' }])
  await loginAs(page, staff, '/groupbuy-month')
  await expect(page.getByRole('heading', { name: '团购对账', exact: true })).toBeVisible()
  await expect(page.getByTestId('report-groupbuy').getByRole('group', { name: '平台' })).toBeVisible()
  await expect(page.getByTestId('settlement-amount')).toBeVisible()
  await expect(page.getByRole('button', { name: '录入结算', exact: true })).toHaveCount(0)
})
