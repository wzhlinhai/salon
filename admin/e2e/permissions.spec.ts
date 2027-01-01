import { expect, test, type Page } from '@playwright/test'
import { loginOwner, loginRole } from './fixtures/ui'
import { navLabels } from './helpers'

// #26：员工登录后只看到权限内的页面；直接访问无权限的页面跳到无权限页。
const settingsPages = ['/settings/items', '/settings/options', '/settings/shifts', '/settings/roles']
const managementPages = ['/staff', '/reports', ...settingsPages]
const sections = (page: Page) => page.getByTestId('settings-sections').getByRole('link').allTextContents()

test('老板看到全部页面', async ({ page }) => {
  await loginOwner(page)
  expect(await navLabels(page)).toEqual(['今天', '预约', '收银', '顾客', '员工', '经营', '设置'])
  for (const path of ['/cashier', ...managementPages]) {
    await page.goto(path)
    await expect(page).toHaveURL(path)
  }
  await expect.poll(() => sections(page)).toEqual(['门店', '预约', '轮牌', '收银与售后', '项目与价格', '卡与储值', '团购', '岗位与级别', '班次', '业绩与提成', '角色与权限', 'AI 助理', 'AI 记忆', '门店流程', 'AI 成效', '修改记录'])
})

test('发型师能进收银开单，直接访问管理页面被挡住', async ({ page }) => {
  await loginRole(page, '发型师')
  expect(await navLabels(page)).toEqual(['今天', '预约', '收银', '顾客', '我的业绩', '设置'])
  for (const path of settingsPages) {
    await page.goto(path)
    await expect(page).toHaveURL('/forbidden')
  }
  await page.goto('/cashier')
  await expect(page).toHaveURL('/cashier')
})

test('助理没有开单权限，进不了收银', async ({ page }) => {
  await loginRole(page, '助理')
  expect(await navLabels(page)).toEqual(['今天', '顾客', '我的业绩', '设置'])
  await page.goto('/cashier')
  await expect(page).toHaveURL('/forbidden')
})

test('店长能管员工和班次，看不到角色与权限、项目与价格', async ({ page }) => {
  await loginRole(page, '店长')
  expect(await navLabels(page)).toEqual(['今天', '预约', '收银', '顾客', '员工', '经营', '设置'])
  await page.goto('/settings')
  await expect.poll(() => sections(page)).toEqual(['门店', '预约', '轮牌', '收银与售后', '卡与储值', '岗位与级别', '班次', '业绩与提成', 'AI 助理', 'AI 记忆', '门店流程', 'AI 成效', '修改记录'])
  await page.goto('/roles')
  await expect(page).toHaveURL('/forbidden')
})

test('未登录访问任何页面都跳到登录页', async ({ page }) => {
  await page.goto('/staff')
  await expect(page).toHaveURL('/login')
})
