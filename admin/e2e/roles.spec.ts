import { expect, test } from '@playwright/test'
import { abortOnce, holdOp, loginOwner, releaseStale } from './fixtures/ui'

test('角色页迟到的旧列表不覆盖第二次保存', async ({ page }) => {
  await loginOwner(page, '/settings/roles')
  await expect(page.getByText('拥有全部权限', { exact: true })).toBeVisible()
  const gate = await holdOp(page, 'list_roles', { once: true })
  const first = `第一次${Date.now()}`
  const second = `${first}第二次`

  async function save(name: string) {
    await page.getByRole('button', { name: '新建角色', exact: true }).click()
    const dialog = page.getByRole('form', { name: '新建角色', exact: true })
    await dialog.getByLabel('角色名称', { exact: true }).fill(name)
    await dialog.getByRole('button', { name: '保存', exact: true }).click()
    await expect(dialog).toHaveCount(0)
  }

  await save(first)
  await gate.ready
  await save(second)
  await expect(page.getByText(second, { exact: true })).toBeVisible()
  await releaseStale(page, 'list_roles', gate)
  await expect(page.getByText(second, { exact: true })).toBeVisible()
})

test('角色旧保存只刷新列表，不收起后来展开的另一个角色', async ({ page }) => {
  await loginOwner(page, '/settings/roles')
  await expect(page.getByText('拥有全部权限', { exact: true })).toBeVisible()
  const gate = await holdOp(page, 'create_role')
  await page.getByRole('button', { name: '新建角色', exact: true }).click()
  const dialog = page.getByRole('form', { name: '新建角色', exact: true })
  const name = `角色保存竞态${Date.now()}`
  await dialog.getByLabel('角色名称', { exact: true }).fill(name)
  await dialog.getByRole('button', { name: '保存', exact: true }).click()
  await gate.ready
  await dialog.getByRole('button', { name: '取消', exact: true }).click()
  await expect(dialog).toHaveCount(0)
  await page.getByRole('button', { name: '编辑角色前台', exact: true }).click()
  const editor = page.getByRole('form', { name: '编辑「前台」', exact: true })
  await expect(editor.getByLabel('角色名称', { exact: true })).toHaveValue('前台')
  gate.release()
  await expect(page.getByText(name, { exact: true })).toBeVisible()
  await expect(editor).toBeVisible()
  await expect(editor.getByLabel('角色名称', { exact: true })).toHaveValue('前台')
  await expect(page.getByText(/^已(新建|改好)角色/)).toHaveCount(0)
})

test('保存角色断网后恢复并可重试', async ({ page }) => {
  await loginOwner(page, '/settings/roles')
  await expect(page.getByText('拥有全部权限', { exact: true })).toBeVisible()
  await page.getByRole('button', { name: '新建角色', exact: true }).click()
  const dialog = page.getByRole('form', { name: '新建角色', exact: true })
  const name = `重试角色${Date.now()}`
  await dialog.getByLabel('角色名称', { exact: true }).fill(name)
  await abortOnce(page, 'create_role')
  const button = dialog.getByRole('button', { name: '保存', exact: true })
  await button.click()
  await expect(page.getByText('网络连接失败，请重试', { exact: true })).toBeVisible()
  await expect(button).toBeEnabled()
  await button.click()
  await expect(dialog).toHaveCount(0)
  await expect(page.getByText(name, { exact: true })).toBeVisible()
})

test('角色天数非法文本不发出保存请求', async ({ page }) => {
  await loginOwner(page, '/settings/roles')
  await expect(page.getByText('拥有全部权限', { exact: true })).toBeVisible()
  await page.getByRole('button', { name: '新建角色', exact: true }).click()
  const dialog = page.getByRole('form', { name: '新建角色', exact: true })
  await dialog.getByLabel('角色名称', { exact: true }).fill('非法天数')
  await dialog.getByRole('switch', { name: '改单', exact: true }).click()
  await dialog.getByLabel('改单的天数', { exact: true }).fill('-')
  const requests: string[] = []
  await page.route('**/api/ops/create_role', async (route) => {
    requests.push(route.request().url())
    await route.abort()
  })
  await dialog.getByRole('button', { name: '保存', exact: true }).click()
  await expect(page.getByText('天数须为非负整数或留空', { exact: true })).toBeVisible()
  expect(requests).toEqual([])
})

test('删除角色先弹确认，不删了就留着', async ({ page }) => {
  await loginOwner(page, '/settings/roles')
  await expect(page.getByText('拥有全部权限', { exact: true })).toBeVisible()
  await page.getByRole('button', { name: '新建角色', exact: true }).click()
  const editor = page.getByRole('form', { name: '新建角色', exact: true })
  const name = `待删角色${Date.now()}`
  await editor.getByLabel('角色名称', { exact: true }).fill(name)
  await editor.getByRole('button', { name: '保存', exact: true }).click()
  await expect(editor).toHaveCount(0)
  // 删除只在展开的编辑里，名单上不放。
  const column = page.locator(`[data-role="${name}"]`)
  await expect(column).toBeVisible()
  const opened = page.getByRole('form', { name: `编辑「${name}」`, exact: true })

  const ask = page.getByRole('dialog', { name: `删除角色「${name}」？`, exact: true })
  await column.getByRole('button', { name: `编辑角色${name}` }).click()
  await opened.getByRole('button', { name: '删除角色', exact: true }).click()
  await expect(ask).toContainText('删除后不可恢复')
  await ask.getByRole('button', { name: '取消', exact: true }).click()
  await expect(ask).toHaveCount(0)
  await expect(column).toBeVisible()

  await opened.getByRole('button', { name: '删除角色', exact: true }).click()
  await ask.getByRole('button', { name: '删除角色', exact: true }).click()
  await expect(ask).toHaveCount(0)
  await expect(opened).toHaveCount(0)
  await expect(column).toHaveCount(0)
})

test('点红线只看那几项，再点一次回到全部', async ({ page }) => {
  await loginOwner(page, '/settings/roles')
  const matrix = page.getByTestId('role-matrix')
  await page.getByTestId('matrix-toggle').click()
  await expect(matrix.getByText('开单（含加项、挂单）', { exact: true })).toBeVisible()
  const money = page.locator('[data-line="money"]')
  await money.click()
  await expect(page.locator('[data-filter="line"]')).toHaveAttribute('aria-pressed', 'true')
  await expect(matrix.getByText('改价、打折', { exact: true })).toBeVisible()
  await expect(matrix.getByText('开单（含加项、挂单）', { exact: true })).toHaveCount(0)
  await money.click()
  await expect(page.locator('[data-filter="line"]')).toHaveCount(0)
  await expect(matrix.getByText('开单（含加项、挂单）', { exact: true })).toBeVisible()
})

test('点格子展开那个角色，并停在那一项', async ({ page }) => {
  await loginOwner(page, '/settings/roles')
  await page.getByTestId('matrix-toggle').click()
  await page.getByRole('button', { name: '前台：改价、打折', exact: false }).click()
  const editor = page.getByRole('form', { name: '编辑「前台」', exact: true })
  await expect(editor.locator('[data-perm="order.reprice"]')).toBeInViewport()
})
