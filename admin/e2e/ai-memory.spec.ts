import { expect, test } from '@playwright/test'
import { api, apiLogin, hire, login, owner } from './helpers'

// 骨架第 4 步：老板写门店 AI 的规矩，员工写自己 AI 的规矩；AI 自己记下的只能看和删。

test('老板写门店的规矩，「我的」是另一套，重新打开还在', async ({ page }) => {
  const rule = `团购券先找核销的人 ${Date.now()}`
  await login(page, owner.account, owner.password)
  await page.goto('/ai-memory')
  await expect(page.getByTestId('memory-scope-store')).toHaveAttribute('aria-pressed', 'true')
  const input = page.getByTestId('memory-instructions-input')
  const save = page.getByTestId('memory-instructions-save')
  await expect(save).toBeDisabled()
  await input.fill(rule)
  await save.click()
  await expect(page.getByText('已保存，AI 下次做事就按这个来', { exact: true })).toBeVisible()
  await expect(save).toBeDisabled()

  await page.getByTestId('memory-scope-me').click()
  await expect(input).not.toHaveValue(rule)

  await page.reload()
  await expect(input).toHaveValue(rule)

  // 清掉，别的用例看到的门店 AI 不带这条规矩。
  const token = await apiLogin(owner.account, owner.password)
  await api(token, 'set_ai_instructions', { scope: 'store', content: '' })
})

test('发型师只看到自己的一套；写了手机号保存不了', async ({ page }) => {
  const stylist = await hire('发型师')
  await login(page, stylist.account, stylist.password)
  await page.goto('/ai-memory')
  await expect(page.getByTestId('memory-scope-store')).toHaveCount(0)
  const input = page.getByTestId('memory-instructions-input')
  await input.fill('有事打 13812345678')
  await page.getByTestId('memory-instructions-save').click()
  await expect(page.getByText('记忆里不写手机号，存顾客编号', { exact: true })).toBeVisible()

  await input.fill('提醒合成一条，早上别发')
  await page.getByTestId('memory-instructions-save').click()
  await expect(page.getByText('已保存，AI 下次做事就按这个来', { exact: true })).toBeVisible()
  await page.reload()
  await expect(input).toHaveValue('提醒合成一条，早上别发')
})

test('AI 自己记下的展开能看，记错的删掉', async ({ page }) => {
  const files = [
    { path: 'index.md', bytes: 40, updated_at: new Date().toISOString() },
    { path: 'notes/coupon_rules.md', bytes: 30, updated_at: new Date().toISOString() },
    { path: 'progress/coupon-12ab.md', bytes: 30, updated_at: new Date().toISOString() },
    { path: 'reported.md', bytes: 20, updated_at: new Date().toISOString() }
  ]
  const deleted: string[] = []
  await page.route('**/api/ops/list_ai_memory', route => route.fulfill({ json: { files: files.filter(f => !deleted.includes(f.path)) } }))
  await page.route('**/api/ops/get_ai_memory_file', async (route) => {
    const { path } = route.request().postDataJSON() as { path: string }
    if (path === 'instructions.md') return route.fulfill({ json: { path, exists: false, content: '' } })
    return route.fulfill({ json: { path, exists: true, content: `${path} 的内容：店长说券先找核销的人` } })
  })
  await page.route('**/api/ops/delete_ai_memory_file', async (route) => {
    const { path } = route.request().postDataJSON() as { path: string }
    deleted.push(path)
    return route.fulfill({ json: { path } })
  })

  await login(page, owner.account, owner.password)
  await page.goto('/ai-memory')
  const list = page.getByTestId('memory-files')
  // index.md 是系统维护的目录，不列出来。
  await expect(list.locator('[data-memory-file]')).toHaveCount(3)
  await expect(list.locator('[data-memory-file="index.md"]')).toHaveCount(0)

  const note = list.locator('[data-memory-file="notes/coupon_rules.md"]')
  await note.getByText('笔记 · coupon rules').click()
  await expect(note.getByTestId('memory-file-content')).toContainText('店长说券先找核销的人')

  // 「已经告诉过的」只能看，不能删。
  const reported = list.locator('[data-memory-file="reported.md"]')
  await reported.getByText('已经告诉过的').click()
  await expect(reported.getByRole('button', { name: '删掉这条' })).toHaveCount(0)

  // 删一条时，输入框里没保存的字和别的已展开内容都留着。
  const input = page.getByTestId('memory-instructions-input')
  await input.fill('还没保存的规矩')
  await note.getByRole('button', { name: '删掉这条' }).click()
  await page.getByTestId('memory-delete-confirm').click()
  await expect(page.getByText('已删掉，AI 以后不会再按它来', { exact: true })).toBeVisible()
  expect(deleted).toEqual(['notes/coupon_rules.md'])
  await expect(list.locator('[data-memory-file]')).toHaveCount(2)
  await expect(input).toHaveValue('还没保存的规矩')
  await expect(reported.getByTestId('memory-file-content')).toContainText('店长说券先找核销的人')

  // 切到「我的」再切回来，门店那套没保存的字还在。
  await page.getByTestId('memory-scope-me').click()
  await expect(input).toHaveValue('')
  await page.getByTestId('memory-scope-store').click()
  await expect(input).toHaveValue('还没保存的规矩')
})
