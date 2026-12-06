import { expect, test } from '@playwright/test'
import { hire, login, owner } from './helpers'

// #559：老板在设置里远程登录商家后台。e2e 环境的登录页是假商家后台（BROWSER_FAKE_MERCHANT=on scripts/dev.sh up 时起），
// 页面上短信验证码输入框在浏览器视口的 (100,150) 处、300x40；视口 1280 宽（见 backend/cmd/browser/server.js）。
test('老板远程登录美团商家后台：输验证码连上，断开后清空', async ({ page }) => {
  await login(page, owner.account, owner.password)
  await page.goto('/settings/platforms')
  const section = page.getByTestId('platform-connections')
  const row = section.locator('[data-platform=meituan]')
  await expect(row.getByTestId('platform-status')).toBeVisible()
  await expect(section.getByTestId('platform-disabled'), '浏览器服务没起：先 BROWSER_FAKE_MERCHANT=on scripts/dev.sh reset').toHaveCount(0)
  // 重试时上一次可能已经连上：先断开，从未连接开始。
  if (await row.getByRole('button', { name: '断开美团' }).count()) {
    await row.getByRole('button', { name: '断开美团' }).click()
    await page.getByRole('dialog', { name: '断开美团' }).getByRole('button', { name: '断开', exact: true }).click()
  }
  await expect(row.getByTestId('platform-status')).toHaveText('未连接')

  await row.getByRole('button', { name: '连接美团' }).click()
  const dialog = page.getByRole('dialog', { name: '连接美团' })
  const shot = dialog.getByTestId('platform-shot')
  await expect(shot).toBeVisible({ timeout: 30_000 })

  // 在截图上点验证码输入框：按显示宽度换算浏览器坐标。
  const box = (await shot.boundingBox())!
  const scale = box.width / 1280
  await shot.click({ position: { x: 250 * scale, y: 170 * scale } })
  await dialog.getByLabel('输入到登录页').fill('246810')
  await dialog.getByRole('button', { name: '输入', exact: true }).click()
  await expect(dialog.getByLabel('输入到登录页')).toHaveValue('')
  await dialog.getByRole('button', { name: '回车' }).click()
  await expect(dialog.getByTestId('platform-login-error')).toHaveCount(0)

  await dialog.getByRole('button', { name: '完成连接' }).click()
  await expect(dialog).toBeHidden()
  await expect(row.getByTestId('platform-status')).toHaveText('已连接')

  await row.getByRole('button', { name: '断开美团' }).click()
  const confirm = page.getByRole('dialog', { name: '断开美团' })
  await confirm.getByRole('button', { name: '不断开' }).click()
  await expect(row.getByTestId('platform-status')).toHaveText('已连接')
  await row.getByRole('button', { name: '断开美团' }).click()
  await confirm.getByRole('button', { name: '断开', exact: true }).click()
  await expect(row.getByTestId('platform-status')).toHaveText('未连接')
  await expect(row.getByRole('button', { name: '断开美团' })).toHaveCount(0)
})

test('店长默认看不到商家后台连接', async ({ page }) => {
  const manager = await hire('店长')
  await login(page, manager.account, manager.password)
  await page.goto('/settings/store')
  await expect(page.getByTestId('settings-section-store')).toBeVisible()
  await expect(page.getByTestId('settings-section-platforms')).toHaveCount(0)
  // 直接打开网址也进不去，回到门店分页。
  await page.goto('/settings/platforms')
  await expect(page).toHaveURL('/settings')
  await expect(page.getByTestId('platform-connections')).toHaveCount(0)
})
