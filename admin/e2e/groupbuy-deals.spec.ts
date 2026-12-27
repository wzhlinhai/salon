import { expect, test } from '@playwright/test'
import { createItem, createPosition, ownerToken } from './fixtures/seed'
import { choose, expectTexts, loginOwner } from './fixtures/ui'
import { api, uniqueSuffix } from './helpers'

test('新建和编辑团购商品，平台创建后不可修改', async ({ page }) => {
  const token = await ownerToken()
  const suffix = uniqueSuffix()
  const position = await createPosition(token, `团购岗位${suffix}`)
  const item = await createItem(token, { name: `团购项目${suffix}`, price: '298.00', positionId: position.id, required: false })
  const name = `团购券${suffix}`
  const renamed = `${name}改名`
  await loginOwner(page, '/settings/groupbuy-deals')
  await page.getByRole('button', { name: '新建团购商品', exact: true }).click()
  const createDialog = page.getByRole('dialog', { name: '新建团购商品', exact: true })
  await choose(page, createDialog, '平台', '抖音')
  await createDialog.getByLabel('商品名称').fill(name)
  await createDialog.getByLabel('平台购买价').fill('99.00')
  await choose(page, createDialog, '对应门店项目', new RegExp(item.name))
  await createDialog.getByRole('button', { name: '保存', exact: true }).click()
  await expect(createDialog).not.toBeVisible()
  const card = page.locator(`[data-deal="${name}"]`)
  await expectTexts(card, '¥99.00', item.name)

  await card.getByRole('button', { name, exact: true }).click()
  const editDialog = page.getByRole('dialog', { name: '编辑团购商品', exact: true })
  await expect(editDialog).toBeVisible()
  await expect(editDialog).toContainText('抖音')
  await expect(editDialog.getByRole('combobox', { name: '平台' })).toHaveCount(0)
  await editDialog.getByLabel('商品名称').fill(renamed)
  await editDialog.getByLabel('平台购买价').fill('120.00')
  await editDialog.getByRole('switch', { name: '启用' }).click()
  await editDialog.getByRole('button', { name: '保存', exact: true }).click()
  await expect(editDialog).not.toBeVisible()
  const updated = page.locator(`[data-deal="${renamed}"]`)
  await expectTexts(updated, '¥120.00', '停用')
  const deals = await api<{ items: { name: string, platform: string, purchase_price: string, active: boolean }[] }>(token, 'list_groupbuy_deals', {})
  const saved = deals.items.find(d => d.name === renamed)!
  expect(saved.platform).toBe('douyin')
  expect(saved.purchase_price).toBe('120.00')
  expect(saved.active).toBe(false)
})
