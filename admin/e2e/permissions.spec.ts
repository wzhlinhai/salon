import { expect, test } from '@playwright/test'
import { loginOwner, loginRole } from './fixtures/ui'
import { navLabels } from './helpers'

// #26：员工登录后只看到权限内的页面；直接访问无权限的页面跳到无权限页。
const managementPages = ['/staff', '/options', '/roles', '/items', '/groupbuy-deals', '/card-types', '/commission', '/payroll', '/attendance', '/groupbuy-month', '/closing', '/aftersales']
const ownerPages = ['/cashier', ...managementPages]

test('老板看到全部页面', async ({ page }) => {
  await loginOwner(page)
  expect(await navLabels(page)).toEqual(['今天', '收银', '预约', '轮牌', '单据', '顾客', '报表', '日结', '售后', '团购对账', '考勤', '工资表', '项目与价格', '卡类型', '团购商品', '员工', '提成规则', '级别与岗位', '角色与权限', '门店设置', 'AI 记忆', 'AI 运行记录'])
  for (const path of ownerPages) {
    await page.goto(path)
    await expect(page).toHaveURL(path)
  }
})

test('发型师能进收银开单，直接访问管理页面被挡住', async ({ page }) => {
  await loginRole(page, '发型师')
  expect(await navLabels(page)).toEqual(['今天', '收银', '预约', '轮牌', '单据', '顾客', '报表', '门店设置', 'AI 记忆', 'AI 运行记录'])
  for (const path of managementPages) {
    await page.goto(path)
    await expect(page).toHaveURL('/forbidden')
  }
  await page.goto('/cashier')
  await expect(page).toHaveURL('/cashier')
})

test('助理没有开单权限，进不了收银', async ({ page }) => {
  await loginRole(page, '助理')
  expect(await navLabels(page)).toEqual(['今天', '轮牌', '顾客', '报表', '门店设置', 'AI 记忆', 'AI 运行记录'])
  await page.goto('/cashier')
  await expect(page).toHaveURL('/forbidden')
})

test('店长看到员工页面，看不到角色与权限', async ({ page }) => {
  await loginRole(page, '店长')
  expect(await navLabels(page)).toEqual(['今天', '收银', '预约', '轮牌', '单据', '顾客', '报表', '日结', '售后', '团购对账', '考勤', '工资表', '员工', '级别与岗位', '门店设置', 'AI 记忆', 'AI 运行记录'])
  await page.goto('/roles')
  await expect(page).toHaveURL('/forbidden')
})

test('未登录访问任何页面都跳到登录页', async ({ page }) => {
  await page.goto('/staff')
  await expect(page).toHaveURL('/login')
})
