import { expect, test, type Page } from '@playwright/test'
import { checkoutOrder, createRoleUser, seedShop, seedValueCard } from './fixtures/seed'
import { abortOnce, loginAs, loginOwner } from './fixtures/ui'
import { api, cash, uniquePhone } from './helpers'

type Shop = Awaited<ReturnType<typeof seedShop>>
type Order = { id: string, customer_id: string, net: string }

function openWalkIn(s: Pick<Shop, 'token' | 'item' | 'staff'>) {
  return api<Order>(s.token, 'open_order', {
    gender: 'female', designated: false, items: [{ item_id: s.item.id, staff: [{ slot: 1, staff_id: s.staff.id }] }]
  })
}

async function settledWalkIn(s: Pick<Shop, 'token' | 'item' | 'staff'>) {
  const order = await openWalkIn(s)
  await checkoutOrder(s.token, order.id, cash('88.00'))
  return order
}

const dialogOf = (page: Page) => page.getByRole('dialog', { name: '补手机号', exact: true })
const orderCustomer = async (token: string, id: string) => (await api<Order>(token, 'get_order', { id })).customer_id

test('收银时给散客补新号码：填了称呼，当前单换成这位，按钮收起', async ({ page }) => {
  const s = await seedShop('补号')
  const order = await openWalkIn(s)
  await loginOwner(page, '/cashier')
  await page.locator(`[data-order-id="${order.id}"]`).click()
  const panel = page.getByTestId('selected-order')
  await expect(panel.getByRole('heading', { name: '未识别顾客' })).toBeVisible()
  await panel.getByTestId('order-identify').click()
  const dialog = dialogOf(page)
  const save = dialog.getByTestId('identify-save')
  await expect(save).toBeDisabled()
  await expect(dialog).toContainText('请输入 11 位手机号')
  const number = uniquePhone()
  await dialog.getByLabel('手机号', { exact: true }).fill(`${number.slice(0, 3)} ${number.slice(3, 7)} ${number.slice(7)}`)
  const name = `陈小姐${s.suffix}`
  await dialog.getByLabel('称呼').fill(name)
  await expect(save).toBeEnabled()
  await dialog.getByLabel('称呼').press('Enter')
  await expect(dialog).toBeHidden()
  await expect(panel.getByRole('button', { name, exact: true })).toBeVisible()
  await expect(panel).toContainText(number)
  await expect(panel.getByTestId('order-identify')).toHaveCount(0)
  await expect(page.locator(`[data-order-id="${order.id}"]`)).toContainText(name)
  expect(await orderCustomer(s.token, order.id)).toBe(order.customer_id)
})

test('号码是老顾客的：先核对姓名，归入后读出他的卡并按卡计价', async ({ page }) => {
  const s = await seedShop('归入')
  const number = s.phone!
  await seedValueCard(s.token, { name: `归入卡${s.suffix}`, customerId: s.customer.id, staffId: s.staff.id })
  const order = await openWalkIn(s)
  await loginOwner(page, '/cashier')
  await page.locator(`[data-order-id="${order.id}"]`).click()
  const panel = page.getByTestId('selected-order')
  await expect(panel.getByRole('combobox', { name: '计价卡' })).toContainText('不使用卡')
  await panel.getByTestId('order-identify').click()
  const dialog = dialogOf(page)
  await dialog.getByLabel('手机号', { exact: true }).fill(number)
  const found = dialog.getByTestId('identify-found')
  await expect(found).toContainText(s.customer.name)
  await expect(found).toContainText('归入后不可撤销')
  await expect(dialog.getByLabel('称呼')).toHaveCount(0)
  // 改了号码就不能还按刚才那位归。
  await dialog.getByLabel('手机号', { exact: true }).fill(number.slice(0, 10))
  await expect(found).toHaveCount(0)
  await expect(dialog.getByTestId('identify-save')).toBeDisabled()
  await dialog.getByLabel('手机号', { exact: true }).fill(number)
  await dialog.getByRole('button', { name: '归入该顾客', exact: true }).click()
  await expect(dialog).toBeHidden()
  await expect(panel.getByRole('button', { name: s.customer.name, exact: true })).toBeVisible()
  await expect(panel.getByRole('combobox', { name: '计价卡' })).not.toContainText('不使用卡')
  expect(await orderCustomer(s.token, order.id)).toBe(s.customer.id)
})

test('号码没核对成不能保存，重试后可以', async ({ page }) => {
  const s = await seedShop('核对')
  const order = await openWalkIn(s)
  await loginOwner(page, '/cashier')
  await page.locator(`[data-order-id="${order.id}"]`).click()
  await page.getByTestId('order-identify').click()
  const dialog = dialogOf(page)
  await abortOnce(page, 'search_customers')
  await dialog.getByLabel('手机号', { exact: true }).fill(uniquePhone())
  await expect(dialog).toContainText('号码核对失败')
  await expect(dialog.getByTestId('identify-save')).toBeDisabled()
  await dialog.getByRole('button', { name: '重试' }).click()
  await expect(dialog.getByTestId('identify-save')).toBeEnabled()
})

test('顾客页按单列散客单，补了号码就从这里去掉、进到顾客里', async ({ page }) => {
  const s = await seedShop('散客单')
  await settledWalkIn(s)
  await loginOwner(page, '/customers')
  const tab = page.getByTestId('segment-unidentified')
  // 别的用例也在开散客单，这里不比具体数字。
  await expect(tab.getByTestId('segment-count')).toBeVisible()
  await tab.click()
  await expect(page).toHaveURL(/segment=unidentified/)
  await expect(page.getByLabel('搜索顾客', { exact: true })).toHaveCount(0)
  const row = page.getByTestId('unidentified-order').filter({ hasText: s.item.name })
  await expect(row).toHaveCount(1)
  await expect(row).toContainText('女客')
  await expect(row).toContainText(s.staff.name)
  await expect(row).toContainText('¥88.00')
  await row.getByRole('button', { name: /^补手机号/ }).click()
  const dialog = dialogOf(page)
  await expect(dialog).toContainText(`${s.item.name}，¥88`)
  const name = `留号客${s.suffix}`
  await dialog.getByLabel('手机号', { exact: true }).fill(uniquePhone())
  await dialog.getByLabel('称呼').fill(name)
  const recount = page.waitForResponse(r => r.url().endsWith('/api/ops/get_customer_segments'))
  await dialog.getByTestId('identify-save').click()
  await expect(dialog).toBeHidden()
  await expect(row).toHaveCount(0)
  await recount
  await page.getByTestId('segment-all').click()
  await page.getByLabel('搜索顾客', { exact: true }).fill(name)
  await expect(page.getByTestId('customer-row').filter({ hasText: name })).toHaveCount(1)
})

test('没有改顾客资料权限的人看得到散客单，没有补手机号', async ({ page }) => {
  const s = await seedShop('只看散客')
  await settledWalkIn(s)
  const viewer = await createRoleUser(s.token, '只看顾客', 'viewer', s.suffix, [{ permission: 'customer.view', scope: 'store' }])
  await loginAs(page, viewer, '/customers?segment=unidentified')
  const row = page.getByTestId('unidentified-order').filter({ hasText: s.item.name })
  await expect(row).toHaveCount(1)
  await expect(row.getByRole('button')).toHaveCount(0)
})

test('散客单没读到时原地重试', async ({ page }) => {
  await loginOwner(page)
  await abortOnce(page, 'list_unidentified_orders')
  await page.goto('/customers?segment=unidentified')
  await expect(page.getByText('散客单加载失败', { exact: true })).toBeVisible()
  await page.getByRole('button', { name: '重试' }).click()
  await expect(page.getByText('散客单加载失败', { exact: true })).toHaveCount(0)
})
