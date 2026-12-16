import { expect, test } from '@playwright/test'
import { mkdirSync } from 'node:fs'
import { join } from 'node:path'
import { checkoutOrder, createCustomer, createItem, createPosition, createStaff, openOrder, ownerToken } from './fixtures/seed'
import { api, cash, login, owner, uniquePhone, uniqueSuffix } from './helpers'

const output = process.env.SCREENSHOTS_DIR
test.skip(!output, 'SCREENSHOTS_DIR not set')
// 按 2 倍像素截：店里的屏幕多是高分屏，1 倍截图放大看是糊的。
test.use({ deviceScaleFactor: 2 })

const sizes = [{ width: 1366, height: 900 }, { width: 1024, height: 768 }]

async function ensureStaff(token: string, roleName: string, name: string) {
  const roles = await api<{ roles: { id: string, name: string }[] }>(token, 'list_role_options', {})
  const role = roles.roles.find(row => row.name === roleName)
  if (!role) throw new Error(`no role ${roleName}`)
  const list = await api<{ staff: { id: string, name: string }[] }>(token, 'list_staff', {})
  const staff = list.staff.find(row => row.name === name) ?? await createStaff(token, name, `S${uniqueSuffix()}`, [role.id])
  const suffix = uniqueSuffix()
  const account = `shot-${suffix}`
  const password = `password-${suffix}`
  await api(token, 'set_staff_login', { staff_id: staff.id, login_account: account, password })
  return { id: staff.id, name, account, password }
}

async function ensurePosition(token: string) {
  const list = await api<{ items: { id: string, name: string }[] }>(token, 'list_positions', {})
  return list.items.find(row => row.name === '发型师') ?? createPosition(token, '发型师')
}

async function ensureItem(token: string, positionId: string, name: string, price: string) {
  const list = await api<{ items: { id: string, name: string }[] }>(token, 'list_items', {})
  return list.items.find(row => row.name === name) ?? createItem(token, { name, price, positionId })
}

async function ensureCustomer(token: string, name: string) {
  const search = await api<{ items: { id: string, name: string }[] }>(token, 'search_customers', {
    query: name,
    include_unidentified: false,
    limit: 20
  })
  return search.items.find(row => row.name === name) ?? createCustomer(token, name, { phone: uniquePhone() })
}

function openMultiOrder(token: string, customerId: string, stylistId: string, itemIDs: string[]) {
  return openOrder(token, {
    customerId,
    items: itemIDs.map(itemID => ({ item_id: itemID, staff: [{ slot: 1, staff_id: stylistId }] }))
  })
}

async function checkout(token: string, customerId: string, stylistId: string, itemIDs: string[]) {
  const order = await openMultiOrder(token, customerId, stylistId, itemIDs)
  await checkoutOrder(token, order.id, cash(order.net))
}

test('保存各角色和外壳的验收截图', async ({ page }) => {
  if (!output) return
  mkdirSync(output, { recursive: true })

  async function waitForSidebarIcons() {
    const toggle = page.getByTestId('sidebar-collapse')
    await expect(toggle).toBeVisible()
    if ((await toggle.getAttribute('aria-label')) === '展开侧栏') return
    const links = page.locator('[data-testid="sidebar-nav"] a')
    await expect(links.first().locator('svg')).toBeVisible()
    await expect.poll(() => links.evaluateAll(rows => rows.every(row => !!row.querySelector('svg')))).toBe(true)
  }

  async function shot(name: string) {
    for (const size of sizes) {
      await page.setViewportSize(size)
      await waitForSidebarIcons()
      await page.evaluate(() => new Promise<void>(resolve => requestAnimationFrame(() => requestAnimationFrame(() => resolve()))))
      await page.screenshot({ path: join(output!, `${name}-${size.width}x${size.height}.png`) })
    }
  }

  async function shotCashier(orderId: string, shotName: string) {
    await page.setViewportSize(sizes[0]!)
    await page.goto('/cashier')
    await page.locator(`[data-order-id="${orderId}"]`).click()
    await expect(page.getByTestId('selected-order')).toContainText('精剪 · 洗剪吹')
    await expect(page.getByTestId('selected-order')).toContainText('染发')
    await shot(shotName)
  }

  const token = await ownerToken()
  const manager = await ensureStaff(token, '店长', '周店长')
  const front = await ensureStaff(token, '前台', '小林')
  const stylist = await ensureStaff(token, '发型师', '阿杰')
  const position = await ensurePosition(token)
  const haircut = await ensureItem(token, position.id, '精剪 · 洗剪吹', '88.00')
  const dye = await ensureItem(token, position.id, '染发', '288.00')
  const chen = await ensureCustomer(token, '陈女士')
  const wang = await ensureCustomer(token, '王先生')

  await checkout(token, chen.id, stylist.id, [haircut.id])
  await checkout(token, wang.id, stylist.id, [dye.id])
  const open = await openMultiOrder(token, chen.id, stylist.id, [haircut.id, dye.id])

  await page.setViewportSize(sizes[0]!)
  await login(page, owner.account, owner.password)
  await expect(page.getByTestId('next-done')).toHaveText(/¥[1-9]/)
  await expect(page.getByTestId('personal-menu')).toContainText('王老板')
  await shot('home-owner')

  await page.setViewportSize(sizes[0]!)
  await page.getByTestId('sidebar-collapse').click()
  await expect(page.getByTestId('sidebar-collapse')).toHaveAttribute('aria-label', '展开侧栏')
  await shot('sidebar-collapsed')
  await page.setViewportSize(sizes[0]!)
  await page.getByTestId('sidebar-collapse').click()

  await page.setViewportSize(sizes[0]!)
  await page.keyboard.press('Control+k')
  await expect(page.getByRole('dialog', { name: '搜索' })).toBeVisible()
  await shot('ctrl-k')
  await page.keyboard.press('Escape')

  await page.setViewportSize(sizes[0]!)
  await page.getByTestId('personal-menu').click()
  await expect(page.getByRole('menuitem', { name: '修改密码' })).toBeVisible()
  await shot('personal-menu')
  await page.keyboard.press('Escape')

  await page.setViewportSize(sizes[0]!)
  await page.goto('/customers')
  await expect(page.getByRole('heading', { name: '顾客', exact: true })).toBeVisible()
  await shot('customers')

  for (const [role, name, shotName, ready, withCashier] of [
    [manager, '周店长', 'home-manager', 'next-done', null],
    [front, '小林', 'home-front', 'home-next', 'cashier-front'],
    [stylist, '阿杰', 'home-stylist', 'home-punch', 'cashier-stylist']
  ] as const) {
    await page.setViewportSize(sizes[0]!)
    await login(page, role.account, role.password)
    await expect(page.getByTestId(ready)).toBeVisible()
    await expect(page.getByTestId('personal-menu')).toContainText(name)
    await shot(shotName)
    if (withCashier) await shotCashier(open.id, withCashier)
  }
})
