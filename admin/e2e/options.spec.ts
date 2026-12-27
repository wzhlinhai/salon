import { expect, test } from '@playwright/test'
import { createPosition, ownerToken } from './fixtures/seed'
import { abortOnce, holdOp, loginOwner, releaseStale } from './fixtures/ui'
import { uniqueSuffix } from './helpers'

test('岗位与级别页迟到的旧列表不覆盖第二次保存', async ({ page }) => {
  const token = await ownerToken()
  const suffix = uniqueSuffix()
  const position = await createPosition(token, `岗位种子${suffix}`)
  await loginOwner(page, '/settings/options')
  const positions = page.locator('form').filter({ has: page.getByPlaceholder('新岗位', { exact: true }) }).locator('..')
  // 长了先列几个：有「展开全部」就点开。
  const all = positions.getByTestId('show-all')
  await expect(positions.getByRole('textbox', { name: '岗位名称' }).first()).toBeVisible()
  if (await all.count()) await all.click()
  const seedRow = positions.locator('div.flex').filter({ has: page.locator(`input[value="${position.name}"]`) })
  await expect(seedRow.getByRole('textbox')).toHaveValue(position.name)
  const gate = await holdOp(page, 'list_positions', { once: true })
  const first = `第一次${suffix}`
  const second = `${first}第二次`

  async function save(name: string) {
    const form = page.locator('form').filter({ has: page.getByPlaceholder('新岗位', { exact: true }) })
    await form.getByRole('textbox').fill(name)
    await form.getByRole('button', { name: '添加', exact: true }).click()
    await expect(form.getByRole('textbox')).toHaveValue('')
  }

  await save(first)
  await gate.ready
  await save(second)
  const secondRow = positions.locator('div.flex').filter({ has: page.locator(`input[value="${second}"]`) })
  await expect(secondRow.getByRole('textbox')).toHaveValue(second)
  await releaseStale(page, 'list_positions', gate)
  await expect(secondRow.getByRole('textbox')).toHaveValue(second)
})

test('添加级别的旧响应不清空下一条输入', async ({ page }) => {
  await loginOwner(page, '/settings/options')
  const gate = await holdOp(page, 'create_level')
  const input = page.getByPlaceholder('新级别', { exact: true })
  const name = `添加竞态${Date.now()}`
  await input.fill(name)
  await input.press('Enter')
  await gate.ready
  await input.fill(`${name}下一条`)
  const response = page.waitForResponse(r => r.url().endsWith('/api/ops/create_level'))
  gate.release()
  await (await response).finished()
  await expect(page.locator(`input[value="${name}"]`)).toHaveValue(name)
  await expect(input).toHaveValue(`${name}下一条`)
})

test('添加级别断网后恢复并可重试', async ({ page }) => {
  await loginOwner(page, '/settings/options')
  const form = page.locator('form').filter({ has: page.getByPlaceholder('新级别', { exact: true }) })
  const name = `重试级别${Date.now()}`
  await form.getByRole('textbox').fill(name)
  await abortOnce(page, 'create_level')
  const button = form.getByRole('button', { name: '添加', exact: true })
  await button.click()
  await expect(page.getByText('网络连接失败，请重试', { exact: true })).toBeVisible()
  await expect(button).toBeEnabled()
  await button.click()
  await expect(form.getByRole('textbox')).toHaveValue('')
  await expect(page.locator(`input[value="${name}"]`)).toHaveValue(name)
})

test('级别列表失败显示错误提示', async ({ page }) => {
  await loginOwner(page)
  await page.route('**/api/ops/list_levels', route => route.abort())
  await page.goto('/settings/options')
  await expect(page.getByText('网络连接失败，请重试', { exact: true })).toBeVisible()
})
